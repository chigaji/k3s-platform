package components

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"
)

type CommandOptions struct {
	Kubernetes        k8sclient.Options
	Namespace         string
	Config            string
	DryRun            bool
	Timeout           time.Duration
	Values            []string
	Set               []string
	FailurePolicy     FailurePolicy
	Concurrency       int
	AllowSmallCluster bool
}

type CommandRunner interface {
	Install(context.Context, string, CommandOptions) (InstallReport, error)
}

type Runner struct{ kubernetes k8sclient.Factory }

func NewRunner(kubernetes k8sclient.Factory) (*Runner, error) {
	if kubernetes == nil {
		return nil, fmt.Errorf("component runner requires a Kubernetes factory")
	}
	return &Runner{kubernetes: kubernetes}, nil
}

func (r *Runner) Install(ctx context.Context, target string, opts CommandOptions) (InstallReport, error) {
	clients, err := r.kubernetes.Build(ctx, opts.Kubernetes)
	if err != nil {
		return InstallReport{}, err
	}
	cluster, err := r.kubernetes.Preflight(ctx, clients)
	if err != nil {
		return InstallReport{}, err
	}
	names, err := targetNames(target)
	if err != nil {
		return InstallReport{}, err
	}
	if requiresPersistentStorage(names) && cluster.DefaultStorage == "" {
		return InstallReport{}, fmt.Errorf("a default StorageClass is required for stateful platform components")
	}
	if containsName(names, Vault) && cluster.SchedulableNodes < 3 && !opts.AllowSmallCluster {
		return InstallReport{}, fmt.Errorf("Vault Raft HA requires at least three schedulable nodes; use --allow-small-cluster only for an explicitly non-production cluster")
	}
	if opts.Namespace == "" {
		opts.Namespace = "platform-system"
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 15 * time.Minute
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 3
	}
	if opts.FailurePolicy == "" {
		opts.FailurePolicy = ContinueIndependent
	}
	if opts.FailurePolicy != ContinueIndependent && opts.FailurePolicy != FailFast {
		return InstallReport{}, fmt.Errorf("unsupported failure policy %q", opts.FailurePolicy)
	}
	values, sets, distributions, err := loadConfiguration(opts.Config, opts.Values, opts.Set)
	if err != nil {
		return InstallReport{}, err
	}
	if err := validateBootstrapSecrets(ctx, clients.Typed, names, values, sets, distributions); err != nil {
		return InstallReport{}, err
	}
	manifest, err := NewKubernetesManifestEngine(clients)
	if err != nil {
		return InstallReport{}, err
	}
	registry, err := newRegistry(distributions, NewSDKHelmEngine(opts.Kubernetes), manifest)
	if err != nil {
		return InstallReport{}, err
	}
	var store StatusStore
	if !opts.DryRun {
		if err := ensureNamespace(ctx, clients.Typed, opts.Namespace); err != nil {
			return InstallReport{}, err
		}
		store, err = NewConfigMapStatusStore(clients.Typed, opts.Namespace)
		if err != nil {
			return InstallReport{}, err
		}
	}
	scheduler, err := NewScheduler(registry, store, opts.Concurrency)
	if err != nil {
		return InstallReport{}, err
	}
	return scheduler.Run(ctx, cluster.UID, names, InstallOptions{DryRun: opts.DryRun, Wait: true, Atomic: true,
		Timeout: opts.Timeout, FailurePolicy: opts.FailurePolicy, Values: values, Set: sets})
}

func validateBootstrapSecrets(ctx context.Context, client kubernetes.Interface, names []Name, sources []ValuesSource, set map[string]string, distributions []Distribution) error {
	for _, name := range []Name{Gitea, Harbor} {
		if !containsName(names, name) {
			continue
		}
		var dist Distribution
		for _, candidate := range distributions {
			if candidate.Name == name {
				dist = candidate
				break
			}
		}
		values, err := buildValues(dist, sources, set)
		if err != nil {
			return err
		}
		if err := validateFoundationValues(name, values); err != nil {
			return err
		}
		secretName := ""
		keys := []string{}
		if name == Gitea {
			secretName, _ = nestedString(values, "gitea", "admin", "existingSecret")
			keys = []string{"username", "password"}
		} else {
			secretName, _ = nestedString(values, "existingSecretAdminPassword")
			key, found := nestedString(values, "existingSecretAdminPasswordKey")
			if !found || key == "" {
				key = "HARBOR_ADMIN_PASSWORD"
			}
			keys = []string{key}
		}
		secret, err := client.CoreV1().Secrets(dist.Namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("required %s bootstrap Secret %s/%s is unavailable; create it before installation", name, dist.Namespace, secretName)
		}
		for _, key := range keys {
			if len(secret.Data[key]) == 0 {
				return fmt.Errorf("required %s bootstrap Secret %s/%s is missing key %s", name, dist.Namespace, secretName, key)
			}
		}
	}
	return nil
}

func nestedString(values map[string]any, path ...string) (string, bool) {
	var value any = values
	for _, key := range path {
		current, ok := value.(map[string]any)
		if !ok {
			return "", false
		}
		value = current[key]
	}
	text, ok := value.(string)
	return text, ok
}

func (r *Runner) InstallFoundations(ctx context.Context, kubernetes k8sclient.Options, namespace, config string, dryRun, allowSmallCluster bool, timeout time.Duration, values, set []string) (bool, error) {
	report, err := r.Install(ctx, "foundations", CommandOptions{Kubernetes: kubernetes, Namespace: namespace,
		Config: config, DryRun: dryRun, AllowSmallCluster: allowSmallCluster, Timeout: timeout, Values: values, Set: set, FailurePolicy: ContinueIndependent, Concurrency: 2})
	return report.Complete, err
}

func containsName(names []Name, target Name) bool {
	for _, name := range names {
		if name == target {
			return true
		}
	}
	return false
}

func requiresPersistentStorage(names []Name) bool {
	return containsName(names, Gitea) || containsName(names, Harbor) || containsName(names, Vault)
}

func (r *Runner) FoundationsReady(ctx context.Context, kubernetes k8sclient.Options) (bool, error) {
	clients, err := r.kubernetes.Build(ctx, kubernetes)
	if err != nil {
		return false, err
	}
	if _, err := r.kubernetes.Preflight(ctx, clients); err != nil {
		return false, err
	}
	manifest, err := NewKubernetesManifestEngine(clients)
	if err != nil {
		return false, err
	}
	registry, err := NewRegistry(NewSDKHelmEngine(kubernetes), manifest)
	if err != nil {
		return false, err
	}
	for _, name := range []Name{Gitea, Harbor, Vault} {
		installer, _ := registry.Get(name)
		status, statusErr := installer.Status(ctx)
		if statusErr != nil {
			return false, statusErr
		}
		if !status.Ready {
			return false, nil
		}
	}
	return true, nil
}

type siteConfiguration struct {
	Values         map[string]string `json:"values"`
	Set            map[string]string `json:"set"`
	Repositories   map[string]string `json:"repositories"`
	TektonManifest string            `json:"tektonManifest"`
	Onboarding     map[string]any    `json:"onboarding"`
}

func loadConfiguration(path string, cliValues, cliSet []string) ([]ValuesSource, map[string]string, []Distribution, error) {
	var config siteConfiguration
	baseDir := ""
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read site config %q: %w", path, err)
		}
		if err := yaml.UnmarshalStrict(raw, &config); err != nil {
			return nil, nil, nil, fmt.Errorf("decode site config %q: %w", path, err)
		}
		baseDir = filepath.Dir(path)
	}
	values := make([]string, 0, len(config.Values)+len(cliValues)+1)
	for name, valuePath := range config.Values {
		if baseDir != "" && !filepath.IsAbs(valuePath) {
			valuePath = filepath.Join(baseDir, valuePath)
		}
		values = append(values, name+"="+valuePath)
	}
	if config.TektonManifest != "" {
		manifestPath := config.TektonManifest
		if baseDir != "" && !filepath.IsAbs(manifestPath) && !strings.HasPrefix(manifestPath, "https://") {
			manifestPath = filepath.Join(baseDir, manifestPath)
		}
		values = append(values, string(Tekton)+"="+manifestPath)
	}
	values = append(values, cliValues...)
	sets := make([]string, 0, len(config.Set)+len(cliSet))
	for key, value := range config.Set {
		sets = append(sets, key+"="+value)
	}
	sets = append(sets, cliSet...)
	sources, setValues, err := parseOverrides(values, sets)
	if err != nil {
		return nil, nil, nil, err
	}
	distributions := append([]Distribution(nil), PinnedDistributions...)
	for name, repository := range config.Repositories {
		parsed, err := url.Parse(repository)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			return nil, nil, nil, fmt.Errorf("repository override for %s must be an HTTPS URL", name)
		}
		found := false
		for index := range distributions {
			if distributions[index].Name == Name(name) && distributions[index].Kind == "helm" {
				distributions[index].Repository = strings.TrimSuffix(repository, "/")
				found = true
			}
		}
		if !found {
			return nil, nil, nil, fmt.Errorf("repository override names unknown Helm component %q", name)
		}
	}
	return sources, setValues, distributions, nil
}

func targetNames(target string) ([]Name, error) {
	switch target {
	case "", "all":
		return []Name{Gitea, Harbor, Vault, ArgoCD, Tekton, ExternalSecret, Kyverno, ArgoRollouts}, nil
	case "foundations":
		return []Name{Gitea, Harbor, Vault}, nil
	default:
		name := Name(target)
		if _, ok := distribution(name); !ok {
			return nil, fmt.Errorf("unknown component %q", target)
		}
		return []Name{name}, nil
	}
}

func parseOverrides(values, sets []string) ([]ValuesSource, map[string]string, error) {
	sources := make([]ValuesSource, 0, len(values))
	for _, value := range values {
		name, path, ok := strings.Cut(value, "=")
		if !ok || path == "" {
			return nil, nil, fmt.Errorf("invalid values override %q", value)
		}
		if _, found := distribution(Name(name)); !found {
			return nil, nil, fmt.Errorf("values override names unknown component %q", name)
		}
		sources = append(sources, ValuesSource{Name: name, Path: path})
	}
	setValues := make(map[string]string, len(sets))
	for _, value := range sets {
		key, assigned, ok := strings.Cut(value, "=")
		if !ok || assigned == "" {
			return nil, nil, fmt.Errorf("invalid set override %q", value)
		}
		component, _, ok := strings.Cut(key, ".")
		if !ok {
			return nil, nil, fmt.Errorf("set override %q must start with component.", value)
		}
		if _, found := distribution(Name(component)); !found {
			return nil, nil, fmt.Errorf("set override names unknown component %q", component)
		}
		setValues[key] = assigned
	}
	return sources, setValues, nil
}

func ensureNamespace(ctx context.Context, client kubernetes.Interface, namespace string) error {
	_, err := client.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "platform-cli"}}}, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("ensure platform namespace %s: %w", namespace, err)
	}
	return nil
}
