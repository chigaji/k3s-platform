package platformobjects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/chigaji/platform-cli/pkg/giteaapi"
	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
)

type captureApplier struct{}

func (*captureApplier) Inspect(context.Context, []k8sclient.ManagedObject) (k8sclient.ObjectInspection, error) {
	return k8sclient.ObjectInspection{Complete: true, Exists: true}, nil
}
func (*captureApplier) Apply(context.Context, []k8sclient.ManagedObject) error  { return nil }
func (*captureApplier) Delete(context.Context, []k8sclient.ManagedObject) error { return nil }

type webhookGitea struct{ giteaapi.Client }

func (*webhookGitea) InspectWebhook(context.Context, giteaapi.WebhookSpec) (giteaapi.Inspection, error) {
	return giteaapi.Inspection{Complete: true, Exists: true}, nil
}
func (*webhookGitea) EnsureWebhook(_ context.Context, s giteaapi.WebhookSpec) (giteaapi.Resource, error) {
	return giteaapi.Resource{Name: s.TargetURL, ID: 7}, nil
}
func (*webhookGitea) DeleteWebhook(context.Context, giteaapi.WebhookSpec) error { return nil }

func fixture() (onboarding.ServiceSpec, *onboarding.OnboardingState) {
	svc := onboarding.ServiceSpec{SchemaVersion: 1, Identity: onboarding.ServiceIdentity{Team: "payments", Service: "ledger"}, Repositories: onboarding.RepositorySettings{AppName: "app-ledger", ManifestsName: "manifests-ledger", DefaultBranch: "main"}, Registry: onboarding.RegistrySettings{Project: "payments-ledger", Host: "harbor.example.com"}, Deployment: onboarding.DeploymentSettings{Namespace: "payments-ledger", ManifestPath: "overlays/prod", Revision: "main", Automated: true, Prune: true, SelfHeal: true}, Secrets: onboarding.SecretSettings{DataPath: "kv/data/teams/payments/services/ledger/*", MetadataPath: "kv/metadata/teams/payments/services/ledger/*", PolicyName: "svc-payments-ledger-eso", RoleName: "svc-payments-ledger-eso", SecretStore: "vault", ServiceAccount: "external-secrets"}, TemplateVersion: "v1"}
	state := &onboarding.OnboardingState{ClusterUID: "cluster-123", Generation: 2, SpecDigest: "sha256:test"}
	return svc, state
}
func pinned(name string, char byte) string {
	return "registry.example.com/platform/" + name + "@sha256:" + repeat(char, 64)
}
func repeat(char byte, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = char
	}
	return string(b)
}
func digestObjects(t *testing.T, objects []k8sclient.ManagedObject) string {
	t.Helper()
	values := make([]map[string]any, len(objects))
	for i := range objects {
		values[i] = objects[i].Object.Object
	}
	b, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestTektonObjectsGolden(t *testing.T) {
	svc, state := fixture()
	c, err := NewTektonClient(Config{Applier: &captureApplier{}, GiteaURL: "https://gitea.example.com", VaultAddress: "https://vault.vault.svc:8200", WebhookHost: "hooks.example.com", WebhookTLSSecret: "hooks-tls", Images: Images{Git: pinned("git", '1'), Buildkit: pinned("buildkit", '2'), Trivy: pinned("trivy", '3'), Cosign: pinned("cosign", '4'), Interceptor: pinned("interceptor", '5')}}, &webhookGitea{})
	if err != nil {
		t.Fatal(err)
	}
	objects := c.objects(svc, state)
	if got, want := len(objects), 29; got != want {
		t.Fatalf("object count=%d want=%d", got, want)
	}
	for _, item := range objects {
		switch item.Object.GetKind() {
		case "Role":
			if _, found := item.Object.Object["spec"]; found {
				t.Fatalf("Role %q must not contain spec", item.Object.GetName())
			}
			if _, found := item.Object.Object["rules"]; !found {
				t.Fatalf("Role %q must contain top-level rules", item.Object.GetName())
			}
		case "RoleBinding":
			if _, found := item.Object.Object["spec"]; found {
				t.Fatalf("RoleBinding %q must not contain spec", item.Object.GetName())
			}
			if _, found := item.Object.Object["roleRef"]; !found {
				t.Fatalf("RoleBinding %q must contain top-level roleRef", item.Object.GetName())
			}
			if _, found := item.Object.Object["subjects"]; !found {
				t.Fatalf("RoleBinding %q must contain top-level subjects", item.Object.GetName())
			}
		}
	}
	if objects[0].Object.GetName() != svc.Deployment.Namespace || objects[0].Object.GetAnnotations()["operator.tekton.dev/prune.keep"] != "10" {
		t.Fatalf("managed namespace identity/retention is incomplete: %#v", objects[0].Object.Object)
	}
	if got, want := digestObjects(t, objects), "53cbcaaa4aaefac38a5e35ff3e89dbf497b83a880707ed55c99a9cb406ad1a3b"; got != want {
		t.Fatalf("Tekton golden digest=%s", got)
	}
	var pipeline map[string]any
	var triggerTemplate map[string]any
	var harborPull map[string]any
	for _, item := range objects {
		if item.Object.GetKind() == "Pipeline" {
			pipeline = item.Object.Object
		}
		if item.Object.GetKind() == "TriggerTemplate" {
			triggerTemplate = item.Object.Object
		}
		if item.Object.GetKind() == "ExternalSecret" && item.Object.GetName() == "ledger-harbor-pull" {
			harborPull = item.Object.Object
		}
	}
	if pipeline == nil {
		t.Fatal("Pipeline not generated")
	}
	b, _ := json.Marshal(pipeline)
	text := string(b)
	for _, required := range []string{"sign-and-attest", "runAfter\":[\"scan\"]", `"name":"promote"`, "runAfter\":[\"sign-and-attest\"]", "git ls-remote", "Skipping promotion", "manifests-ledger.git", `"name":"manifest-path","value":"overlays/prod"`, "push origin", "https://slsa.dev/provenance/v1", "$(context.pipelineRun.uid)", "$(context.pipelineRun.name)", "cosign-signing", "/workspace/source/.cosign-docker", `"command":["/ko-app/cosign"]`, `"name":"image-digest"`, `"runAsUser":1000`, `"runAsUser":65532`, `"computeResources"`, "--oci-worker-no-process-sandbox", `"procMount":"Unmasked"`} {
		if !contains(text, required) {
			t.Errorf("Pipeline missing %q", required)
		}
	}
	if contains(text, `"DOCKER_CONFIG","value":"/workspace/source/.docker"`) {
		t.Fatal("Cosign must not reuse the rootful BuildKit Docker config directory")
	}
	triggerJSON, _ := json.Marshal(triggerTemplate)
	if contains(string(triggerJSON), `"type":"string"`) {
		t.Fatal("TriggerTemplate params must not use the Pipeline param type field")
	}
	if !contains(string(triggerJSON), `"fsGroup":1000`) {
		t.Fatal("TriggerTemplate PipelineRun must make its workspace writable by the non-root task user")
	}
	pullJSON, _ := json.Marshal(harborPull)
	if contains(string(pullJSON), `printf \\\"`) {
		t.Fatal("ExternalSecret template must not escape quotes inside the template action")
	}
	if contains(text, ":latest") {
		t.Error("Pipeline must not contain a latest tag")
	}
}

func TestTektonLocalRegistryFlagsRequireExplicitDevelopmentMode(t *testing.T) {
	svc, state := fixture()
	svc.Registry.Host = "192.168.0.7:30032"
	c, err := NewTektonClient(Config{
		Applier: &captureApplier{}, GiteaURL: "http://192.168.0.7:30030", VaultAddress: "http://192.168.0.7:30040",
		WebhookHost: "hooks.test", WebhookTLSSecret: "hooks-tls", AllowInsecureRegistry: true,
		Images: Images{Git: pinned("git", '1'), Buildkit: pinned("buildkit", '2'), Trivy: pinned("trivy", '3'), Cosign: pinned("cosign", '4'), Interceptor: pinned("interceptor", '5')},
	}, &webhookGitea{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c.pipeline(svc, state, "pipeline").Object.Object)
	text := string(b)
	for _, required := range []string{"registry.insecure=true", "trivy image --insecure", `"args":["sign","--allow-insecure-registry"`, `"args":["attest","--allow-insecure-registry"`, `"privileged":true`} {
		if !contains(text, required) {
			t.Errorf("development Pipeline missing %q", required)
		}
	}
	if contains(text, "--oci-worker-no-process-sandbox") {
		t.Error("local privileged BuildKit must not enable the rootless no-process-sandbox flag")
	}
}

func TestArgoCDObjectsGolden(t *testing.T) {
	svc, state := fixture()
	c, err := NewArgoCDClient(Config{Applier: &captureApplier{}, GiteaURL: "https://gitea.example.com", ArgoCDNamespace: "argocd"})
	if err != nil {
		t.Fatal(err)
	}
	objects := c.objects(svc, state)
	if got := objects[0].Object.GetLabels()["platform.chigaji.dev/service"]; got != "team" {
		t.Fatalf("shared AppProject service label=%q want=team", got)
	}
	if got, want := digestObjects(t, objects), "61d750bb755b0c2d067d5c5c72dd7991cd58c70d94761f705bb4e8401134861c"; got != want {
		t.Fatalf("Argo CD golden digest=%s", got)
	}
	applicationJSON, _ := json.Marshal(objects[1].Object.Object)
	if contains(string(applicationJSON), "CreateNamespace=true") {
		t.Fatal("Argo CD must not create the platform-managed namespace")
	}
	b, _ := json.Marshal(objects[1].Object.Object)
	text := string(b)
	for _, required := range []string{"overlays/prod", "ApplyOutOfSyncOnly=true", "allowEmpty\":false", "https://kubernetes.default.svc"} {
		if !contains(text, required) {
			t.Errorf("Application missing %q", required)
		}
	}
}

func TestSigningPolicyGolden(t *testing.T) {
	publicKey := "-----BEGIN PUBLIC KEY-----\nTEST\n-----END PUBLIC KEY-----"
	c, err := NewSigningPolicyClient(SigningPolicyConfig{Applier: &captureApplier{}, ClusterUID: "cluster-123", HarborHost: "harbor.example.com", PublicKey: publicKey})
	if err != nil {
		t.Fatal(err)
	}
	o := c.Object()
	if got := o.Object.GetLabels()["platform.chigaji.dev/team"]; got != "platform" {
		t.Fatalf("team label = %q, want a valid platform label", got)
	}
	if got, want := digestObjects(t, []k8sclient.ManagedObject{o}), "c88ae22569a2d03c308b9fccadbfeff66d85a087d739efec2dc65c61ca4e6fdd"; got != want {
		t.Fatalf("policy golden digest=%s", got)
	}
	b, _ := json.Marshal(o.Object)
	text := string(b)
	for _, required := range []string{"Audit", "mutateDigest\":false", "verifyDigest\":true", "https://slsa.dev/provenance/v1", "platform-cli/tekton", "harbor.example.com/*", "require-container-resources", "require-platform-registry-and-digest"} {
		if !contains(text, required) {
			t.Errorf("policy missing %q", required)
		}
	}
}

func TestSigningPolicyEnforceMutatesDigest(t *testing.T) {
	publicKey := "-----BEGIN PUBLIC KEY-----\nTEST\n-----END PUBLIC KEY-----"
	c, err := NewSigningPolicyClient(SigningPolicyConfig{Applier: &captureApplier{}, ClusterUID: "cluster-123", HarborHost: "harbor.example.com", PublicKey: publicKey, Mode: PolicyEnforce})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c.Object().Object)
	if !contains(string(b), "mutateDigest\":true") {
		t.Fatal("Enforce policy must mutate images to their resolved digest")
	}
}

func contains(value, part string) bool {
	for i := 0; i+len(part) <= len(value); i++ {
		if value[i:i+len(part)] == part {
			return true
		}
	}
	return false
}
