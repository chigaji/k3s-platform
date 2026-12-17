package components

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	embedded "github.com/chigaji/platform-cli/configs/values"
	"github.com/chigaji/platform-cli/pkg/k8sclient"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestPinnedCatalogIsCompleteAndImmutable(t *testing.T) {
	want := map[Name]bool{Gitea: true, Harbor: true, Vault: true, ArgoCD: true, Tekton: true,
		ExternalSecret: true, Kyverno: true, ArgoRollouts: true}
	seen := map[Name]bool{}
	for _, dist := range PinnedDistributions {
		if seen[dist.Name] {
			t.Fatalf("duplicate distribution %s", dist.Name)
		}
		seen[dist.Name] = true
		if len(dist.Digest) != 64 || strings.Trim(dist.Digest, "0123456789abcdef") != "" {
			t.Errorf("%s has invalid SHA-256 digest %q", dist.Name, dist.Digest)
		}
		if dist.Version == "" || strings.Contains(dist.Version, "latest") {
			t.Errorf("%s is not version pinned", dist.Name)
		}
		if dist.Kind == "helm" && len(dist.Images) == 0 {
			t.Errorf("%s has no workload image digests", dist.Name)
		}
		for image, digest := range dist.Images {
			if strings.Contains(image, "latest") || len(digest) != 64 {
				t.Errorf("%s has invalid image pin %s@%s", dist.Name, image, digest)
			}
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("missing distribution %s", name)
		}
	}
}

func TestDigestPostRendererPinsOriginalAndMirroredImages(t *testing.T) {
	pins := map[string]string{"quay.io/example/controller:v1.2.3": strings.Repeat("a", 64)}
	input := bytes.NewBufferString("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: test\nspec:\n  template:\n    spec:\n      containers:\n      - name: controller\n        image: mirror.internal/example/controller:v1.2.3\n")
	output, err := (digestPostRenderer{pins: pins}).Run(input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "mirror.internal/example/controller@sha256:"+strings.Repeat("a", 64)) {
		t.Fatalf("image was not pinned: %s", output.String())
	}
	_, err = (digestPostRenderer{pins: pins}).Run(bytes.NewBufferString("kind: Pod\nmetadata:\n  name: bad\nspec:\n  containers:\n  - name: bad\n    image: example/unknown:v1\n"))
	if err == nil || !strings.Contains(err.Error(), "unpinned image") {
		t.Fatalf("unknown image was accepted: %v", err)
	}
}

func TestRenderedUpstreamChartsContainOnlyApprovedImages(t *testing.T) {
	directory := os.Getenv("PLATFORM_CLI_RENDERED_DIR")
	if directory == "" {
		t.Skip("set PLATFORM_CLI_RENDERED_DIR to validate downloaded upstream chart renders")
	}
	for _, dist := range PinnedDistributions {
		if dist.Kind != "helm" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(directory, string(dist.Name)+".yaml"))
		if err != nil {
			t.Fatalf("read %s render: %v", dist.Name, err)
		}
		if _, err := (digestPostRenderer{pins: dist.Images}).Run(bytes.NewBuffer(raw)); err != nil {
			t.Errorf("%s render: %v", dist.Name, err)
		}
	}
}

func TestPinnedTektonManifestParsesAndPinsImages(t *testing.T) {
	path := os.Getenv("PLATFORM_CLI_TEKTON_MANIFEST")
	if path == "" {
		t.Skip("set PLATFORM_CLI_TEKTON_MANIFEST to validate the downloaded upstream manifest")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dist, _ := distribution(Tekton)
	actual := fmt.Sprintf("%x", sha256.Sum256(raw))
	if actual != dist.Digest {
		t.Fatalf("Tekton manifest digest = %s, want %s", actual, dist.Digest)
	}
	objects, err := decodeObjects(raw)
	if err != nil || len(objects) == 0 {
		t.Fatalf("decodeObjects() count=%d err=%v", len(objects), err)
	}
	for _, object := range objects {
		if err := rewriteImageFields(object.Object, nil); err != nil {
			t.Fatalf("%s/%s: %v", object.GetKind(), object.GetName(), err)
		}
	}
}

func TestTektonManifestLoadIgnoresOtherComponentValues(t *testing.T) {
	manifest := []byte("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: tekton-operator\n")
	dist, _ := distribution(Tekton)
	dist.Digest = fmt.Sprintf("%x", sha256.Sum256(manifest))
	dir := t.TempDir()
	wrong := filepath.Join(dir, "gitea.yaml")
	right := filepath.Join(dir, "tekton.yaml")
	if err := os.WriteFile(wrong, []byte("not the manifest"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(right, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	engine := &KubernetesManifestEngine{}
	got, err := engine.load(context.Background(), dist, InstallOptions{Values: []ValuesSource{
		{Name: string(Gitea), Path: wrong},
		{Name: string(Tekton), Path: right},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(manifest) {
		t.Fatalf("loaded %q, want Tekton manifest", got)
	}
}

func TestTektonProfile(t *testing.T) {
	if got, err := tektonProfile(map[string]string{"tekton.profile": "lite"}); err != nil || got != "lite" {
		t.Fatalf("tektonProfile() = %q, %v", got, err)
	}
	if _, err := tektonProfile(map[string]string{"tekton.profile": "huge"}); err == nil {
		t.Fatal("tektonProfile() accepted unsupported profile")
	}
}

func TestTektonPrunerKeep(t *testing.T) {
	if got, err := tektonPrunerKeep(map[string]string{"tekton.pruner.keep": "17"}); err != nil || got != 17 {
		t.Fatalf("tektonPrunerKeep() = %d, %v", got, err)
	}
	for _, value := range []string{"0", "-1", "many"} {
		if _, err := tektonPrunerKeep(map[string]string{"tekton.pruner.keep": value}); err == nil {
			t.Fatalf("tektonPrunerKeep() accepted %q", value)
		}
	}
}

func TestEmbeddedValuesContainNoLiteralCredential(t *testing.T) {
	entries, err := embedded.Files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		raw, err := embedded.Files.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(string(raw))
		for _, prohibited := range []string{"harbor12345", "changeme", "password:", "token:"} {
			if strings.Contains(lower, prohibited) {
				t.Errorf("%s contains prohibited credential material %q", entry.Name(), prohibited)
			}
		}
	}
}

func TestValuesPrecedenceAndSetAllowList(t *testing.T) {
	dist, _ := distribution(ArgoCD)
	path := filepath.Join(t.TempDir(), "argocd.yaml")
	if err := os.WriteFile(path, []byte("controller:\n  replicas: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values, err := buildValues(dist, []ValuesSource{{Name: "argocd", Path: path}}, map[string]string{"argocd.controller.replicas": "3"})
	if err != nil {
		t.Fatal(err)
	}
	controller := values["controller"].(map[string]any)
	if controller["replicas"] != "3" {
		t.Fatalf("set override did not win: %#v", controller["replicas"])
	}
	_, err = buildValues(dist, nil, map[string]string{"argocd.admin.password": "leak"})
	if err == nil || !strings.Contains(err.Error(), "allow-list") {
		t.Fatalf("sensitive set key was not rejected: %v", err)
	}
	path = filepath.Join(t.TempDir(), "secret.yaml")
	if err := os.WriteFile(path, []byte("server:\n  adminPassword: exposed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = buildValues(dist, []ValuesSource{{Name: "argocd", Path: path}}, nil)
	if err == nil || !strings.Contains(err.Error(), "secret material") {
		t.Fatalf("secret-bearing values file was accepted: %v", err)
	}
}

func TestFoundationValuesRequireExistingAdminSecrets(t *testing.T) {
	if err := validateFoundationValues(Gitea, map[string]any{}); err == nil {
		t.Fatal("Gitea insecure defaults were accepted")
	}
	if err := validateFoundationValues(Harbor, map[string]any{}); err == nil {
		t.Fatal("Harbor insecure defaults were accepted")
	}
	if err := validateFoundationValues(Gitea, map[string]any{"gitea": map[string]any{"admin": map[string]any{"existingSecret": "gitea-bootstrap"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestSiteConfigurationResolvesPathsAndPreservesPins(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "site.yaml")
	raw := []byte("values:\n  argocd: overrides.yaml\nset:\n  argocd.controller.replicas: \"2\"\nrepositories:\n  argocd: https://charts.internal.example/argo\ntektonManifest: tekton-release.yaml\n")
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sources, set, distributions, err := loadConfiguration(configPath, nil, []string{"argocd.controller.replicas=3"})
	if err != nil {
		t.Fatal(err)
	}
	if set["argocd.controller.replicas"] != "3" {
		t.Fatalf("CLI set did not override config: %#v", set)
	}
	if len(sources) != 2 || !strings.HasPrefix(sources[0].Path, directory) || !strings.HasPrefix(sources[1].Path, directory) {
		t.Fatalf("relative paths were not resolved: %#v", sources)
	}
	for _, dist := range distributions {
		if dist.Name == ArgoCD {
			if dist.Repository != "https://charts.internal.example/argo" || len(dist.Digest) != 64 {
				t.Fatalf("repository override weakened pin: %#v", dist)
			}
		}
	}
}

type fakeInstaller struct {
	name        Name
	deps        []Name
	err         error
	statusReady bool
	mu          *sync.Mutex
	ran         *[]Name
}

func (f *fakeInstaller) Name() Name           { return f.name }
func (f *fakeInstaller) Dependencies() []Name { return f.deps }
func (f *fakeInstaller) Status(context.Context) (Status, error) {
	return Status{Name: f.name, Ready: f.statusReady}, nil
}
func (f *fakeInstaller) Uninstall(context.Context, UninstallOptions) error { return nil }
func (f *fakeInstaller) Install(_ context.Context, _ InstallOptions) (InstallResult, error) {
	f.mu.Lock()
	*f.ran = append(*f.ran, f.name)
	f.mu.Unlock()
	if f.err != nil {
		return InstallResult{}, f.err
	}
	return InstallResult{Name: f.name, Ready: true, Version: "test", ObservedAt: time.Now()}, nil
}

type fakeRegistry map[Name]ComponentInstaller

func (f fakeRegistry) Get(name Name) (ComponentInstaller, bool) { item, ok := f[name]; return item, ok }
func (f fakeRegistry) All() []ComponentInstaller {
	var out []ComponentInstaller
	for _, item := range f {
		out = append(out, item)
	}
	return out
}

type memoryStore struct {
	mu     sync.Mutex
	states []ComponentReport
}

func (m *memoryStore) Save(_ context.Context, _ string, state ComponentReport) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.states = append(m.states, state)
	return nil
}

func TestSchedulerContinuesIndependentAndBlocksDependants(t *testing.T) {
	var mu sync.Mutex
	var ran []Name
	registry := fakeRegistry{
		Vault:          &fakeInstaller{name: Vault, err: errors.New("secret response that must not escape"), mu: &mu, ran: &ran},
		ExternalSecret: &fakeInstaller{name: ExternalSecret, deps: []Name{Vault}, mu: &mu, ran: &ran},
		ArgoCD:         &fakeInstaller{name: ArgoCD, mu: &mu, ran: &ran},
	}
	store := &memoryStore{}
	scheduler, err := NewScheduler(registry, store, 2)
	if err != nil {
		t.Fatal(err)
	}
	report, err := scheduler.Run(context.Background(), "cluster", []Name{Vault, ExternalSecret, ArgoCD}, InstallOptions{FailurePolicy: ContinueIndependent})
	if err == nil || strings.Contains(err.Error(), "secret response") {
		t.Fatalf("expected sanitized aggregate error, got %v", err)
	}
	states := map[Name]Phase{}
	for _, item := range report.Components {
		states[item.Name] = item.Phase
	}
	if states[Vault] != PhaseFailed || states[ExternalSecret] != PhaseBlocked || states[ArgoCD] != PhaseReady {
		t.Fatalf("unexpected phases: %#v", states)
	}
}

func TestSingleComponentCannotBypassDependencyGate(t *testing.T) {
	var mu sync.Mutex
	var ran []Name
	registry := fakeRegistry{
		Vault:          &fakeInstaller{name: Vault, statusReady: false, mu: &mu, ran: &ran},
		ExternalSecret: &fakeInstaller{name: ExternalSecret, deps: []Name{Vault}, mu: &mu, ran: &ran},
	}
	scheduler, _ := NewScheduler(registry, nil, 1)
	report, err := scheduler.Run(context.Background(), "cluster", []Name{ExternalSecret}, InstallOptions{})
	if err == nil || len(report.Components) != 1 || report.Components[0].Phase != PhaseBlocked || len(ran) != 0 {
		t.Fatalf("dependency gate failed: report=%#v err=%v ran=%v", report, err, ran)
	}
}

func TestConfigMapStatusStorePreservesClusterIdentity(t *testing.T) {
	client := fake.NewSimpleClientset()
	store, err := NewConfigMapStatusStore(client, "platform-system")
	if err != nil {
		t.Fatal(err)
	}
	state := ComponentReport{Name: Vault, Phase: PhaseReady, UpdatedAt: time.Now()}
	if err := store.Save(context.Background(), "cluster-a", state); err != nil {
		t.Fatal(err)
	}
	item, err := client.CoreV1().ConfigMaps("platform-system").Get(context.Background(), installStatusName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if item.Data["clusterUID"] != "cluster-a" || item.Data["vault.json"] == "" {
		t.Fatalf("unexpected state: %#v", item.Data)
	}
	if err := store.Save(context.Background(), "cluster-b", state); err == nil {
		t.Fatal("cross-cluster overwrite was accepted")
	}
}

type preflightFactory struct{ info k8sclient.ClusterInfo }

func (f preflightFactory) Build(context.Context, k8sclient.Options) (*k8sclient.Clients, error) {
	return &k8sclient.Clients{}, nil
}
func (f preflightFactory) Preflight(context.Context, *k8sclient.Clients) (k8sclient.ClusterInfo, error) {
	return f.info, nil
}

func TestRunnerRejectsUnsafeStatefulClusterBeforeMutation(t *testing.T) {
	runner, _ := NewRunner(preflightFactory{info: k8sclient.ClusterInfo{UID: "cluster", SchedulableNodes: 1}})
	_, err := runner.Install(context.Background(), "gitea", CommandOptions{DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "StorageClass") {
		t.Fatalf("missing storage was accepted: %v", err)
	}
	runner, _ = NewRunner(preflightFactory{info: k8sclient.ClusterInfo{UID: "cluster", DefaultStorage: "local-path", SchedulableNodes: 1}})
	_, err = runner.Install(context.Background(), "vault", CommandOptions{DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "three schedulable nodes") {
		t.Fatalf("undersized production Vault was accepted: %v", err)
	}
}

func TestBootstrapSecretPreflightChecksKeysWithoutReadingValuesFiles(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "gitea-admin", Namespace: "gitea"},
		Data: map[string][]byte{"username": []byte("admin"), "password": []byte("opaque")}})
	sources := []ValuesSource{{Name: "gitea", Values: map[string]any{"gitea": map[string]any{"admin": map[string]any{"existingSecret": "gitea-admin"}}}}}
	if err := validateBootstrapSecrets(context.Background(), client, []Name{Gitea}, sources, nil, PinnedDistributions); err != nil {
		t.Fatal(err)
	}
	client = fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "gitea-admin", Namespace: "gitea"}, Data: map[string][]byte{"username": []byte("admin")}})
	if err := validateBootstrapSecrets(context.Background(), client, []Name{Gitea}, sources, nil, PinnedDistributions); err == nil || !strings.Contains(err.Error(), "missing key password") {
		t.Fatalf("incomplete bootstrap Secret accepted: %v", err)
	}
}
