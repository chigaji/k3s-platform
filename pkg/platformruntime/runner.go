// Package platformruntime composes the production clients for one short-lived
// onboarding or policy command invocation.
package platformruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/chigaji/platform-cli/internal/httpclient"
	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/components"
	"github.com/chigaji/platform-cli/pkg/giteaapi"
	"github.com/chigaji/platform-cli/pkg/harborapi"
	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
	"github.com/chigaji/platform-cli/pkg/platformobjects"
	rolloutapi "github.com/chigaji/platform-cli/pkg/rollout"
	"github.com/chigaji/platform-cli/pkg/state"
	platformstatus "github.com/chigaji/platform-cli/pkg/status"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type CommandOptions struct {
	Kubernetes                       k8sclient.Options
	Namespace, Config, Team, Service string
	Members                          []string
	DryRun, Resume, Adopt            bool
	Timeout                          time.Duration
}
type PolicyOptions struct {
	Kubernetes k8sclient.Options
	Config     string
	DryRun     bool
	Mode       platformobjects.PolicyMode
}
type PolicyResult struct {
	Name    string `json:"name" yaml:"name"`
	Mode    string `json:"mode" yaml:"mode"`
	Changed bool   `json:"changed" yaml:"changed"`
	Ready   bool   `json:"ready" yaml:"ready"`
	DryRun  bool   `json:"dryRun" yaml:"dryRun"`
}
type StatusOptions struct {
	Kubernetes                       k8sclient.Options
	Namespace, Config, Team, Service string
}
type RolloutOptions struct {
	Kubernetes               k8sclient.Options
	Namespace, Team, Service string
	Action                   rolloutapi.Action
	DryRun                   bool
}
type SecretPathOptions struct {
	Kubernetes                       k8sclient.Options
	Namespace, Config, Team, Service string
	Path                             string
	DryRun                           bool
}
type SecretPathResult struct {
	Team    string `json:"team" yaml:"team"`
	Service string `json:"service" yaml:"service"`
	Path    string `json:"path" yaml:"path"`
	Policy  string `json:"policy" yaml:"policy"`
	Changed bool   `json:"changed" yaml:"changed"`
	DryRun  bool   `json:"dryRun" yaml:"dryRun"`
}
type CommandRunner interface {
	Onboard(context.Context, CommandOptions) (*onboarding.OnboardingState, error)
	InstallPolicies(context.Context, PolicyOptions) (PolicyResult, error)
	Status(context.Context, StatusOptions) (platformstatus.PlatformStatus, error)
	Rollout(context.Context, RolloutOptions) (rolloutapi.Result, error)
	AddSecretPath(context.Context, SecretPathOptions) (SecretPathResult, error)
}

type Runner struct{ kubernetes k8sclient.Factory }

func NewRunner(factory k8sclient.Factory) (*Runner, error) {
	if factory == nil {
		return nil, fmt.Errorf("platform runtime requires a Kubernetes factory")
	}
	return &Runner{kubernetes: factory}, nil
}

type envVaultToken struct {
	address string
	http    *http.Client
	mu      sync.Mutex
	token   string
	expires time.Time
}

func (p *envVaultToken) Token(ctx context.Context) (*secret.Value, error) {
	value := os.Getenv("VAULT_TOKEN")
	if value != "" {
		return secret.New([]byte(value)), nil
	}
	roleID, secretID := os.Getenv("VAULT_ROLE_ID"), os.Getenv("VAULT_SECRET_ID")
	if roleID == "" || secretID == "" {
		return nil, fmt.Errorf("set VAULT_TOKEN or both VAULT_ROLE_ID and VAULT_SECRET_ID for the platform operator")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.token != "" && time.Now().Add(time.Minute).Before(p.expires) {
		return secret.New([]byte(p.token)), nil
	}
	payload, err := json.Marshal(map[string]string{"role_id": roleID, "secret_id": secretID})
	if err != nil {
		return nil, fmt.Errorf("encode Vault AppRole login")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(p.address, "/")+"/v1/auth/approle/login", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("construct Vault AppRole login")
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("login to Vault with AppRole (API request failed; response details suppressed)")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("login to Vault with AppRole (API request failed; response details suppressed)")
	}
	var result struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int64  `json:"lease_duration"`
		} `json:"auth"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || result.Auth.ClientToken == "" {
		return nil, fmt.Errorf("Vault AppRole login returned no client token")
	}
	p.token = result.Auth.ClientToken
	lease := time.Duration(result.Auth.LeaseDuration) * time.Second
	if lease <= 0 {
		lease = 15 * time.Minute
	}
	p.expires = time.Now().Add(lease)
	return secret.New([]byte(p.token)), nil
}

type vaultToken struct{ vault vaultapi.Client }

func (p vaultToken) Token(ctx context.Context) (*secret.Value, error) {
	return p.vault.ReadGeneratedCredential(ctx, vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/control-plane/gitea"}, "token")
}

type vaultHarborCredential struct{ vault vaultapi.Client }

func (p vaultHarborCredential) Credential(ctx context.Context) (harborapi.Credential, error) {
	ref := vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/control-plane/harbor"}
	u, err := p.vault.ReadGeneratedCredential(ctx, ref, "username")
	if err != nil || u == nil {
		return harborapi.Credential{}, fmt.Errorf("read Harbor machine username")
	}
	defer u.Destroy()
	pw, err := p.vault.ReadGeneratedCredential(ctx, ref, "secret")
	if err != nil || pw == nil {
		return harborapi.Credential{}, fmt.Errorf("read Harbor machine credential")
	}
	raw := u.Copy()
	username := string(raw)
	wipe(raw)
	return harborapi.Credential{Username: username, Secret: pw}, nil
}

type runtimeHarborCredential struct{ vault vaultapi.Client }

func (p runtimeHarborCredential) Credential(ctx context.Context) (harborapi.Credential, error) {
	if password := os.Getenv("PLATFORM_CLI_HARBOR_ADMIN_PASSWORD"); password != "" {
		username := os.Getenv("PLATFORM_CLI_HARBOR_ADMIN_USERNAME")
		if username == "" {
			username = "admin"
		}
		return harborapi.Credential{Username: username, Secret: secret.New([]byte(password))}, nil
	}
	return (vaultHarborCredential{vault: p.vault}).Credential(ctx)
}

func (r *Runner) clients(ctx context.Context, opts k8sclient.Options, c runtimeConfig) (*k8sclient.Clients, k8sclient.ClusterInfo, vaultapi.Client, giteaapi.Client, harborapi.Client, error) {
	clients, err := r.kubernetes.Build(ctx, opts)
	if err != nil {
		return nil, k8sclient.ClusterInfo{}, nil, nil, nil, err
	}
	cluster, err := r.kubernetes.Preflight(ctx, clients)
	if err != nil {
		return nil, k8sclient.ClusterInfo{}, nil, nil, nil, err
	}
	vaultHTTP, err := httpclient.New(c.VaultAddress, c.VaultCACert, opts.Timeout, c.AllowInsecureHTTP)
	if err != nil {
		return nil, k8sclient.ClusterInfo{}, nil, nil, nil, err
	}
	tokenProvider := &envVaultToken{address: c.VaultAddress, http: vaultHTTP}
	vault, err := vaultapi.New(vaultapi.Config{Address: c.VaultAddress, CACert: c.VaultCACert, Timeout: opts.Timeout, AllowInsecureHTTP: c.AllowInsecureHTTP, HTTPClient: vaultHTTP, TokenProvider: tokenProvider})
	if err != nil {
		return nil, k8sclient.ClusterInfo{}, nil, nil, nil, err
	}
	gitea, err := giteaapi.New(giteaapi.Config{URL: c.GiteaURL, CACert: c.GiteaCACert, Timeout: opts.Timeout, AllowInsecureHTTP: c.AllowInsecureHTTP, TokenProvider: vaultToken{vault}, SecretReader: vault})
	if err != nil {
		return nil, k8sclient.ClusterInfo{}, nil, nil, nil, err
	}
	harbor, err := harborapi.New(harborapi.Config{URL: c.HarborURL, CACert: c.HarborCACert, Timeout: opts.Timeout, AllowInsecureHTTP: c.AllowInsecureHTTP, CredentialProvider: runtimeHarborCredential{vault: vault}})
	if err != nil {
		return nil, k8sclient.ClusterInfo{}, nil, nil, nil, err
	}
	return clients, cluster, vault, gitea, harbor, nil
}

func (r *Runner) Onboard(ctx context.Context, opts CommandOptions) (*onboarding.OnboardingState, error) {
	c, err := loadConfig(opts.Config)
	if err != nil {
		return nil, err
	}
	clients, cluster, vault, gitea, harbor, err := r.clients(ctx, opts.Kubernetes, c)
	if err != nil {
		return nil, err
	}
	applier, err := k8sclient.NewSSAApplier(clients.Dynamic, "platform-cli-onboarding")
	if err != nil {
		return nil, err
	}
	objectsConfig := platformobjects.Config{Applier: applier, GiteaURL: c.GiteaWorkloadURL, VaultAddress: c.VaultWorkloadAddress, WorkloadCABundle: c.workloadCABundle, WebhookHost: c.WebhookHost, WebhookTLSSecret: c.WebhookTLSSecret, WebhookTLSIssuer: c.WebhookTLSIssuer, WebhookTLSIssuerKind: c.WebhookTLSIssuerKind, IngressClassName: c.IngressClassName, IngressProvider: c.IngressProvider, IngressNamespace: c.IngressNamespace, TraefikNamespace: c.TraefikNamespace, ArgoCDNamespace: c.ArgoCDNamespace, PipelineRunRetention: c.PipelineRunRetention, PromotionRetries: c.PromotionRetries, AllowInsecureRegistry: c.AllowInsecureHTTP, Images: c.Images}
	tekton, err := platformobjects.NewTektonClient(objectsConfig, gitea)
	if err != nil {
		return nil, err
	}
	argo, err := platformobjects.NewArgoCDClient(objectsConfig)
	if err != nil {
		return nil, err
	}
	harborStep, err := onboarding.NewHarborStep(harbor, onboarding.HarborStepConfig{StorageLimit: c.HarborStorageBytes, RetentionDays: c.HarborRetentionDays})
	if err != nil {
		return nil, err
	}
	vaultStep, err := onboarding.NewVaultStep(vault, harbor, onboarding.VaultStepConfig{TokenTTL: c.tokenTTL, TokenMaxTTL: c.tokenMaxTTL, ArgoCDNamespace: c.ArgoCDNamespace})
	if err != nil {
		return nil, err
	}
	store := state.New(clients.Typed, opts.Namespace)
	engine, err := onboarding.NewEngine(onboarding.EngineConfig{ClusterUID: cluster.UID, Store: store, Index: store, Leases: store, Gate: guardrailGate{clients: clients}, Steps: []onboarding.OnboardingStep{onboarding.NewGiteaStep(gitea), harborStep, vaultStep, onboarding.NewTektonStep(tekton), onboarding.NewArgoCDStep(argo)}, LeaseDuration: 30 * time.Second})
	if err != nil {
		return nil, err
	}
	if opts.Resume {
		return engine.Resume(ctx, onboarding.ServiceIdentity{Team: opts.Team, Service: opts.Service}, onboarding.OnboardOptions{DryRun: opts.DryRun, Adopt: opts.Adopt, Resume: true})
	}
	svc := serviceSpec(opts, c.registryHost())
	return engine.Onboard(ctx, svc, onboarding.OnboardOptions{DryRun: opts.DryRun, Adopt: opts.Adopt})
}

func serviceSpec(opts CommandOptions, registryHost string) onboarding.ServiceSpec {
	name := opts.Service
	team := opts.Team
	return onboarding.ServiceSpec{SchemaVersion: onboarding.CurrentSchemaVersion, Identity: onboarding.ServiceIdentity{Team: team, Service: name}, Members: opts.Members, Repositories: onboarding.RepositorySettings{AppName: "app-" + name, ManifestsName: "manifests-" + name, DefaultBranch: "main"}, Registry: onboarding.RegistrySettings{Project: team + "-" + name, Host: registryHost}, Deployment: onboarding.DeploymentSettings{Namespace: team + "-" + name, ManifestPath: "overlays/prod", Revision: "main", Automated: true, Prune: true, SelfHeal: true}, Secrets: onboarding.SecretSettings{DataPath: "kv/data/teams/" + team + "/services/" + name + "/*", MetadataPath: "kv/metadata/teams/" + team + "/services/" + name + "/*", PolicyName: "svc-" + team + "-" + name + "-eso", RoleName: "svc-" + team + "-" + name + "-eso", SecretStore: "vault", ServiceAccount: "external-secrets"}, TemplateVersion: "v1"}
}

type guardrailGate struct{ clients *k8sclient.Clients }

func (g guardrailGate) CheckOnboarding(ctx context.Context) error {
	policy, err := g.clients.Dynamic.Resource(platformobjects.ClusterPolicyGVR()).Get(ctx, "platform-require-signed-images", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("required signing policy is not installed")
	}
	if policy.Object["spec"] == nil {
		return fmt.Errorf("required signing policy has no specification")
	}
	deployments, err := g.clients.Typed.AppsV1().Deployments("kyverno").List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("check Kyverno readiness")
	}
	for _, deployment := range deployments.Items {
		if deployment.Status.AvailableReplicas > 0 && deploymentReady(&deployment) {
			return nil
		}
	}
	return fmt.Errorf("Kyverno has no available admission deployment")
}
func deploymentReady(d *appsv1.Deployment) bool {
	for _, condition := range d.Status.Conditions {
		if condition.Type == appsv1.DeploymentAvailable && condition.Status == "True" {
			return true
		}
	}
	return false
}

func (r *Runner) InstallPolicies(ctx context.Context, opts PolicyOptions) (PolicyResult, error) {
	c, err := loadConfig(opts.Config)
	if err != nil {
		return PolicyResult{}, err
	}
	clients, cluster, vault, _, _, err := r.clients(ctx, opts.Kubernetes, c)
	if err != nil {
		return PolicyResult{}, err
	}
	key, err := vault.ReadGeneratedCredential(ctx, vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/control-plane/signing"}, "publicKey")
	if err != nil || key == nil {
		return PolicyResult{}, fmt.Errorf("read signing public key from Vault")
	}
	defer key.Destroy()
	raw := key.Copy()
	publicKey := string(raw)
	wipe(raw)
	applier, err := k8sclient.NewSSAApplier(clients.Dynamic, "platform-cli-policies")
	if err != nil {
		return PolicyResult{}, err
	}
	policy, err := platformobjects.NewSigningPolicyClient(platformobjects.SigningPolicyConfig{Applier: applier, ClusterUID: cluster.UID, HarborHost: c.registryHost(), PublicKey: publicKey, Mode: opts.Mode})
	if err != nil {
		return PolicyResult{}, err
	}
	inspection, err := policy.Inspect(ctx)
	if err != nil {
		return PolicyResult{}, err
	}
	mode := opts.Mode
	if mode == "" {
		mode = platformobjects.PolicyAudit
	}
	result := PolicyResult{Name: "platform-require-signed-images", Mode: string(mode), Ready: inspection.Complete, DryRun: opts.DryRun}
	if opts.DryRun || inspection.Complete {
		return result, nil
	}
	if inspection.Conflict {
		return result, fmt.Errorf("existing signing policy has different ownership")
	}
	if err := policy.Apply(ctx); err != nil {
		return result, err
	}
	result.Changed = true
	inspection, err = policy.Inspect(ctx)
	result.Ready = inspection.Complete
	return result, err
}
func wipe(value []byte) {
	for i := range value {
		value[i] = 0
	}
}

func (r *Runner) Status(ctx context.Context, opts StatusOptions) (platformstatus.PlatformStatus, error) {
	c, err := loadConfig(opts.Config)
	if err != nil {
		return platformstatus.PlatformStatus{}, err
	}
	clients, err := r.kubernetes.Build(ctx, opts.Kubernetes)
	if err != nil {
		return platformstatus.PlatformStatus{}, err
	}
	cluster, err := r.kubernetes.Preflight(ctx, clients)
	if err != nil {
		return platformstatus.PlatformStatus{}, err
	}
	manifest, err := components.NewKubernetesManifestEngine(clients)
	if err != nil {
		return platformstatus.PlatformStatus{}, err
	}
	registry, err := components.NewRegistry(components.NewSDKHelmEngine(opts.Kubernetes), manifest)
	if err != nil {
		return platformstatus.PlatformStatus{}, err
	}
	report := platformstatus.PlatformStatus{ClusterUID: cluster.UID, ObservedAt: time.Now().UTC()}
	for _, installer := range registry.All() {
		item, statusErr := installer.Status(ctx)
		if statusErr != nil {
			item = components.Status{Name: installer.Name(), Reason: "status unavailable", ObservedAt: time.Now().UTC()}
		}
		report.Components = append(report.Components, item)
	}
	policy := components.Status{Name: components.Policies, ObservedAt: time.Now().UTC()}
	if _, getErr := clients.Dynamic.Resource(platformobjects.ClusterPolicyGVR()).Get(ctx, "platform-require-signed-images", metav1.GetOptions{}); getErr == nil {
		policy.Installed, policy.Ready = true, true
	} else {
		policy.Reason = "signing policy is not installed"
	}
	report.Components = append(report.Components, policy)
	store := state.New(clients.Typed, opts.Namespace)
	var states []*onboarding.OnboardingState
	if opts.Service != "" {
		loaded, loadErr := store.LoadState(ctx, onboarding.ServiceIdentity{Team: opts.Team, Service: opts.Service})
		if loadErr != nil {
			return report, loadErr
		}
		states = []*onboarding.OnboardingState{loaded}
	} else {
		states, err = store.ListStates(ctx)
		if err != nil {
			return report, err
		}
	}
	reader, err := platformstatus.NewKubernetesReader(clients, c.ArgoCDNamespace)
	if err != nil {
		return report, err
	}
	for _, current := range states {
		if opts.Team != "" && current.Identity.Team != opts.Team {
			continue
		}
		report.Services = append(report.Services, reader.Service(ctx, current))
	}
	return report, nil
}

func (r *Runner) Rollout(ctx context.Context, opts RolloutOptions) (rolloutapi.Result, error) {
	clients, err := r.kubernetes.Build(ctx, opts.Kubernetes)
	if err != nil {
		return rolloutapi.Result{}, err
	}
	if _, err := r.kubernetes.Preflight(ctx, clients); err != nil {
		return rolloutapi.Result{}, err
	}
	store := state.New(clients.Typed, opts.Namespace)
	current, err := store.LoadState(ctx, onboarding.ServiceIdentity{Team: opts.Team, Service: opts.Service})
	if err != nil {
		return rolloutapi.Result{}, err
	}
	client, err := rolloutapi.New(clients.Dynamic)
	if err != nil {
		return rolloutapi.Result{}, err
	}
	return client.Execute(ctx, current, opts.Action, opts.DryRun)
}

var pathSegment = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`)

func validateRelativePath(path string) error {
	if path == "" || len(path) > 128 || strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") || strings.Contains(path, "//") || strings.Contains(path, "..") {
		return fmt.Errorf("secret path must contain lowercase DNS-style segments and no traversal")
	}
	for _, segment := range strings.Split(path, "/") {
		if len(segment) > 63 || !pathSegment.MatchString(segment) {
			return fmt.Errorf("secret path must contain lowercase DNS-style segments and no traversal")
		}
	}
	return nil
}

func (r *Runner) AddSecretPath(ctx context.Context, opts SecretPathOptions) (SecretPathResult, error) {
	path := strings.TrimSpace(opts.Path)
	if err := validateRelativePath(path); err != nil {
		return SecretPathResult{}, err
	}
	c, err := loadConfig(opts.Config)
	if err != nil {
		return SecretPathResult{}, err
	}
	clients, _, vault, _, _, err := r.clients(ctx, opts.Kubernetes, c)
	if err != nil {
		return SecretPathResult{}, err
	}
	store := state.New(clients.Typed, opts.Namespace)
	current, err := store.LoadState(ctx, onboarding.ServiceIdentity{Team: opts.Team, Service: opts.Service})
	if err != nil {
		return SecretPathResult{}, err
	}
	if current.Phase != onboarding.PhaseComplete {
		return SecretPathResult{}, fmt.Errorf("service onboarding must be complete before adding secret paths")
	}
	access := vaultapi.ServiceAccessSpec{Team: current.Identity.Team, Service: current.Identity.Service, DataPath: current.Spec.Secrets.DataPath, MetadataPath: current.Spec.Secrets.MetadataPath, Policy: vaultapi.PolicySpec{Name: current.Spec.Secrets.PolicyName, Rules: fmt.Sprintf("path %q { capabilities = [\"read\"] }\npath %q { capabilities = [\"read\", \"list\"] }", current.Spec.Secrets.DataPath, current.Spec.Secrets.MetadataPath)}, Role: vaultapi.KubernetesRoleSpec{Name: current.Spec.Secrets.RoleName, ServiceAccountNames: []string{current.Spec.Secrets.ServiceAccount}, Namespaces: []string{current.Spec.Deployment.Namespace}, Audience: "vault", Policies: []string{current.Spec.Secrets.PolicyName}, TokenTTL: c.tokenTTL, TokenMaxTTL: c.tokenMaxTTL}}
	inspection, err := vault.InspectServiceAccess(ctx, access)
	if err != nil {
		return SecretPathResult{}, err
	}
	if inspection.Conflict || !inspection.Complete {
		return SecretPathResult{}, fmt.Errorf("service Vault policy and role must be complete before adding a path")
	}
	logical := "teams/" + opts.Team + "/services/" + opts.Service + "/" + path
	result := SecretPathResult{Team: opts.Team, Service: opts.Service, Path: "kv/" + logical, Policy: current.Spec.Secrets.PolicyName, DryRun: opts.DryRun}
	if opts.DryRun {
		return result, nil
	}
	reconciled, err := vault.EnsurePathMetadata(ctx, "kv", logical, map[string]string{"managed-by": "platform-cli", "team": opts.Team, "service": opts.Service, "relative-path": path})
	if err != nil {
		return SecretPathResult{}, err
	}
	result.Changed = reconciled.Created || reconciled.Updated
	return result, nil
}
