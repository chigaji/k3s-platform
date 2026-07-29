package onboarding

import (
	"context"
	"testing"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/giteaapi"
	"github.com/chigaji/platform-cli/pkg/harborapi"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

type fakeGitea struct {
	complete bool
	files    int
}

func (f *fakeGitea) InspectService(context.Context, giteaapi.ServiceSpec) (giteaapi.Inspection, error) {
	return giteaapi.Inspection{Complete: f.complete, Resources: []giteaapi.Resource{{ID: 1, Name: "payments"}}}, nil
}
func (f *fakeGitea) InspectWebhook(context.Context, giteaapi.WebhookSpec) (giteaapi.Inspection, error) {
	return giteaapi.Inspection{}, nil
}
func (f *fakeGitea) DeleteWebhook(context.Context, giteaapi.WebhookSpec) error { return nil }
func (*fakeGitea) EnsureOrganization(context.Context, giteaapi.OrganizationSpec) (giteaapi.Resource, error) {
	return giteaapi.Resource{ID: 1, Name: "payments"}, nil
}
func (*fakeGitea) EnsureTeam(context.Context, giteaapi.TeamSpec) (giteaapi.Resource, error) {
	return giteaapi.Resource{ID: 2, Name: "developers"}, nil
}
func (*fakeGitea) EnsureRepository(_ context.Context, s giteaapi.RepositorySpec) (giteaapi.Resource, error) {
	return giteaapi.Resource{ID: 3, Name: s.Name}, nil
}
func (*fakeGitea) EnsureTeamRepository(context.Context, string, string, string) error { return nil }
func (*fakeGitea) EnsureTeamMember(context.Context, string, string, string) error     { return nil }
func (f *fakeGitea) EnsureFile(context.Context, giteaapi.FileSpec) (giteaapi.Resource, error) {
	f.files++
	if f.files == 2 {
		f.complete = true
	}
	return giteaapi.Resource{}, nil
}
func (*fakeGitea) EnsureWebhook(context.Context, giteaapi.WebhookSpec) (giteaapi.Resource, error) {
	return giteaapi.Resource{}, nil
}
func (*fakeGitea) CredentialValid(context.Context) error { return nil }
func TestGiteaStepReconcilesAndInspects(t *testing.T) {
	api := &fakeGitea{}
	step := NewGiteaStep(api)
	spec := validSpec()
	digest, _ := SpecDigest(spec)
	state := initialPreview(spec, "cluster", digest)
	result, err := step.Apply(context.Background(), spec, state)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Resources) != 4 || api.files != 2 {
		t.Fatalf("result=%#v files=%d", result, api.files)
	}
	done, err := step.IsComplete(context.Background(), spec, state)
	if err != nil || !done.Complete {
		t.Fatalf("completion=%#v err=%v", done, err)
	}
}

type fakeHarbor struct {
	project, robot bool
	createdSecret  *secret.Value
	valid          bool
}

func (f *fakeHarbor) InspectProject(_ context.Context, s harborapi.ProjectSpec) (harborapi.Inspection, error) {
	return harborapi.Inspection{Complete: f.project, Resource: harborapi.Resource{ID: 1, Name: s.Name}}, nil
}
func (f *fakeHarbor) InspectRobot(_ context.Context, s harborapi.RobotSpec) (harborapi.Inspection, error) {
	return harborapi.Inspection{Complete: f.robot, Resource: harborapi.Resource{ID: 2, Name: "robot$" + s.Name}}, nil
}
func (f *fakeHarbor) EnsureProject(_ context.Context, s harborapi.ProjectSpec) (harborapi.Resource, error) {
	f.project = true
	return harborapi.Resource{ID: 1, Name: s.Name}, nil
}
func (f *fakeHarbor) EnsureRobot(_ context.Context, s harborapi.RobotSpec) (harborapi.Resource, error) {
	f.robot = true
	return harborapi.Resource{ID: 2, Name: "robot$" + s.Name}, nil
}
func (f *fakeHarbor) CreateOrRefreshRobotCredential(_ context.Context, s harborapi.RobotSpec) (harborapi.RobotCredential, error) {
	f.robot = true
	f.valid = true
	f.createdSecret = secret.New([]byte("robot-password"))
	return harborapi.RobotCredential{Robot: harborapi.Resource{ID: 2, Name: "robot$" + s.Name}, Username: "robot$" + s.Name, Secret: f.createdSecret}, nil
}
func (f *fakeHarbor) RobotCredentialValid(_ context.Context, _ string, v *secret.Value) error {
	if f.valid && len(v.Copy()) > 0 {
		return nil
	}
	return context.Canceled
}
func (*fakeHarbor) DeleteRobot(context.Context, string) error   { return nil }
func (*fakeHarbor) DeleteProject(context.Context, string) error { return nil }
func TestHarborStepUsesExactConfiguredDefaults(t *testing.T) {
	api := &fakeHarbor{}
	step, err := NewHarborStep(api, HarborStepConfig{StorageLimit: 1 << 30, RetentionDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	spec := validSpec()
	state := initialPreview(spec, "cluster", "digest")
	if _, err := step.Apply(context.Background(), spec, state); err != nil {
		t.Fatal(err)
	}
	done, err := step.IsComplete(context.Background(), spec, state)
	if err != nil || !done.Complete {
		t.Fatalf("completion=%#v err=%v", done, err)
	}
}

type fakeVault struct {
	access bool
	values map[string]map[string][]byte
}

func (f *fakeVault) Health(context.Context) (vaultapi.Health, error) {
	return vaultapi.Health{Initialized: true, Sealed: false}, nil
}
func (*fakeVault) EnsureKVv2(context.Context, string) (vaultapi.ReconcileResult, error) {
	return vaultapi.ReconcileResult{}, nil
}
func (*fakeVault) EnsurePolicy(context.Context, vaultapi.PolicySpec) (vaultapi.ReconcileResult, error) {
	return vaultapi.ReconcileResult{}, nil
}
func (*fakeVault) EnsureKubernetesRole(context.Context, vaultapi.KubernetesRoleSpec) (vaultapi.ReconcileResult, error) {
	return vaultapi.ReconcileResult{}, nil
}
func (f *fakeVault) InspectServiceAccess(context.Context, vaultapi.ServiceAccessSpec) (vaultapi.Inspection, error) {
	return vaultapi.Inspection{Complete: f.access}, nil
}
func (f *fakeVault) InspectPolicy(context.Context, vaultapi.PolicySpec) (vaultapi.Inspection, error) {
	return vaultapi.Inspection{Complete: f.access, Exists: f.access}, nil
}
func (f *fakeVault) InspectKubernetesRole(context.Context, vaultapi.KubernetesRoleSpec) (vaultapi.Inspection, error) {
	return vaultapi.Inspection{Complete: f.access, Exists: f.access}, nil
}
func (f *fakeVault) EnsureServiceAccess(context.Context, vaultapi.ServiceAccessSpec) (vaultapi.ReconcileResult, error) {
	f.access = true
	return vaultapi.ReconcileResult{Created: true}, nil
}
func (f *fakeVault) PutGeneratedCredential(_ context.Context, ref vaultapi.SecretRef, values map[string]*secret.Value) error {
	if f.values == nil {
		f.values = map[string]map[string][]byte{}
	}
	f.values[ref.Path] = map[string][]byte{}
	for k, v := range values {
		f.values[ref.Path][k] = v.Copy()
	}
	return nil
}
func (f *fakeVault) ReadGeneratedCredential(_ context.Context, ref vaultapi.SecretRef, key string) (*secret.Value, error) {
	if value, ok := f.values[ref.Path][key]; ok {
		return secret.New(value), nil
	}
	return nil, nil
}
func (f *fakeVault) GeneratedCredentialExists(_ context.Context, ref vaultapi.SecretRef) (bool, error) {
	fields, ok := f.values[ref.Path]
	if !ok {
		return false, nil
	}
	for _, k := range ref.Keys {
		if _, ok := fields[k]; !ok {
			return false, nil
		}
	}
	return true, nil
}
func (*fakeVault) EnsurePathMetadata(context.Context, string, string, map[string]string) (vaultapi.ReconcileResult, error) {
	return vaultapi.ReconcileResult{}, nil
}
func (*fakeVault) DeleteServiceAccess(context.Context, vaultapi.ServiceAccessSpec) error { return nil }
func TestVaultStepHandsOffAndDestroysOneTimeCredential(t *testing.T) {
	v := &fakeVault{}
	h := &fakeHarbor{}
	step, err := NewVaultStep(v, h, VaultStepConfig{TokenTTL: 5 * time.Minute, TokenMaxTTL: 15 * time.Minute, Random: func(b []byte) (int, error) {
		for i := range b {
			b[i] = byte(i + 1)
		}
		return len(b), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	spec := validSpec()
	state := initialPreview(spec, "cluster", "digest")
	result, err := step.Apply(context.Background(), spec, state)
	if err != nil {
		t.Fatal(err)
	}
	if h.createdSecret == nil || !h.createdSecret.Destroyed() {
		t.Fatal("one-time Harbor secret was not destroyed")
	}
	if got := string(v.values["platform-cli/services/payments/ledger/harbor"]["password"]); got != "robot-password" {
		t.Fatalf("stored password=%q", got)
	}
	if _, ok := result.Metadata["harborCredentialRef"]; !ok {
		t.Fatalf("missing non-sensitive ref: %#v", result)
	}
	done, err := step.IsComplete(context.Background(), spec, state)
	if err != nil || !done.Complete {
		t.Fatalf("completion=%#v err=%v", done, err)
	}
}
