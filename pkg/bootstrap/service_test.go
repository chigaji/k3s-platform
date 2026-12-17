package bootstrap

import (
	"context"
	"errors"
	"testing"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

func TestInitVaultDisplaysOnceAndDestroysMaterial(t *testing.T) {
	material := &InitMaterial{
		Shares:    []*secret.Value{secret.New([]byte("share-one"))},
		RootToken: secret.New([]byte("root-token")),
	}
	vault := &fakeVault{health: vaultapi.Health{}, material: material}
	presenter := &fakePresenter{}
	service := newTestService(t, vault, &fakeStore{}, &fakeMachine{}, &fakeMachine{}, presenter)

	metadata, err := service.InitVault(context.Background(), VaultInitOptions{KeyShares: 1, KeyThreshold: 1})
	if err != nil {
		t.Fatalf("InitVault(): %v", err)
	}
	if metadata.KeyShares != 1 || presenter.prepareCalls != 1 || presenter.displayCalls != 1 || vault.initCalls != 1 {
		t.Fatalf("unexpected calls/metadata: %#v presenter=%#v init=%d", metadata, presenter, vault.initCalls)
	}
	if !material.Shares[0].Destroyed() || !material.RootToken.Destroyed() {
		t.Fatal("initialization material was not destroyed after display")
	}
}

func TestInitVaultAlreadyInitializedDoesNotPrepareDisplay(t *testing.T) {
	vault := &fakeVault{health: vaultapi.Health{Initialized: true, ClusterID: "cluster"}}
	presenter := &fakePresenter{}
	service := newTestService(t, vault, &fakeStore{}, &fakeMachine{}, &fakeMachine{}, presenter)

	if _, err := service.InitVault(context.Background(), VaultInitOptions{KeyShares: 5, KeyThreshold: 3}); err != nil {
		t.Fatalf("InitVault(): %v", err)
	}
	if presenter.prepareCalls != 0 || presenter.displayCalls != 0 || vault.initCalls != 0 {
		t.Fatal("already initialized Vault attempted sensitive display or init")
	}
}

func TestBootstrapGiteaPersistsThenReusesCredential(t *testing.T) {
	vault := &fakeVault{health: vaultapi.Health{Initialized: true}}
	store := &fakeStore{}
	gitea := &fakeMachine{minted: &MachineCredential{Username: "platform-cli-bot", Secret: secret.New([]byte("gitea-token")), VaultFields: map[string]*secret.Value{"readToken": secret.New([]byte("read-token")), "writeToken": secret.New([]byte("write-token"))}}}
	service := newTestService(t, vault, store, gitea, &fakeMachine{}, &fakePresenter{})

	if _, err := service.BootstrapGitea(context.Background()); err != nil {
		t.Fatalf("first BootstrapGitea(): %v", err)
	}
	if gitea.mintCalls != 1 || store.writeCalls != 1 || gitea.validateCalls != 1 {
		t.Fatalf("first calls: mint=%d write=%d validate=%d", gitea.mintCalls, store.writeCalls, gitea.validateCalls)
	}
	if _, err := service.BootstrapGitea(context.Background()); err != nil {
		t.Fatalf("second BootstrapGitea(): %v", err)
	}
	if gitea.mintCalls != 1 || store.writeCalls != 1 || gitea.validateCalls != 2 {
		t.Fatalf("second run did not reuse: mint=%d write=%d validate=%d", gitea.mintCalls, store.writeCalls, gitea.validateCalls)
	}
}

func TestBootstrapMachineRefusesInvalidStoredCredential(t *testing.T) {
	vault := &fakeVault{health: vaultapi.Health{Initialized: true}}
	store := &fakeStore{values: map[string]map[string][]byte{
		giteaCredentialRef.Path: {"username": []byte("platform-cli-bot"), "token": []byte("bad")},
	}}
	gitea := &fakeMachine{validateErr: errors.New("unauthorized")}
	service := newTestService(t, vault, store, gitea, &fakeMachine{}, &fakePresenter{})

	_, err := service.BootstrapGitea(context.Background())
	if err == nil || gitea.mintCalls != 0 {
		t.Fatalf("BootstrapGitea() error=%v mintCalls=%d, want explicit rotation error", err, gitea.mintCalls)
	}
}

func TestSubmitUnsealShareRequiresOperatorActionAndDestroysShare(t *testing.T) {
	vault := &fakeVault{health: vaultapi.Health{Initialized: true, Sealed: true}, unseal: VaultSealStatus{Sealed: true, Progress: 1, Threshold: 3}}
	service := newTestService(t, vault, &fakeStore{}, &fakeMachine{}, &fakeMachine{}, &fakePresenter{})
	share := secret.New([]byte("share"))

	status, err := service.SubmitUnsealShare(context.Background(), share)
	if err != nil {
		t.Fatalf("SubmitUnsealShare(): %v", err)
	}
	if status.Progress != 1 || vault.unsealCalls != 1 || !share.Destroyed() {
		t.Fatalf("status=%#v calls=%d destroyed=%v", status, vault.unsealCalls, share.Destroyed())
	}
}

func TestIsBootstrappedStopsCleanlyWhenSealed(t *testing.T) {
	vault := &fakeVault{health: vaultapi.Health{Initialized: true, Sealed: true}}
	service := newTestService(t, vault, &fakeStore{}, &fakeMachine{}, &fakeMachine{}, &fakePresenter{})

	status, err := service.IsBootstrapped(context.Background())
	if err != nil {
		t.Fatalf("IsBootstrapped(): %v", err)
	}
	if !status.VaultInitialized || !status.VaultSealed || status.Complete {
		t.Fatalf("status = %#v", status)
	}
}

func newTestService(t *testing.T, vault VaultOperator, store ControlPlaneStore, gitea, harbor MachineBootstrapClient, presenter MaterialPresenter) *Service {
	t.Helper()
	service, err := NewService(Dependencies{
		Vault: vault, Store: store, Gitea: gitea, Harbor: harbor,
		Credentials: fakeCredentials{}, Presenter: presenter,
	})
	if err != nil {
		t.Fatalf("NewService(): %v", err)
	}
	return service
}

type fakeVault struct {
	health      vaultapi.Health
	material    *InitMaterial
	unseal      VaultSealStatus
	initCalls   int
	unsealCalls int
}

func (f *fakeVault) Health(context.Context) (vaultapi.Health, error) { return f.health, nil }
func (f *fakeVault) Init(_ context.Context, opts VaultInitOptions) (*InitMaterial, VaultInitMetadata, error) {
	f.initCalls++
	return f.material, VaultInitMetadata{KeyShares: opts.KeyShares, KeyThreshold: opts.KeyThreshold}, nil
}
func (f *fakeVault) Unseal(context.Context, *secret.Value) (VaultSealStatus, error) {
	f.unsealCalls++
	return f.unseal, nil
}

type fakePresenter struct{ prepareCalls, displayCalls int }

func (f *fakePresenter) Prepare(context.Context, VaultInitOptions) error {
	f.prepareCalls++
	return nil
}
func (f *fakePresenter) Display(context.Context, *InitMaterial, VaultInitMetadata) error {
	f.displayCalls++
	return nil
}

type fakeCredentials struct{}

func (fakeCredentials) GiteaAdminToken(context.Context) (*secret.Value, error) {
	return secret.New([]byte("gitea-admin")), nil
}
func (fakeCredentials) HarborAdminPassword(context.Context) (*secret.Value, error) {
	return secret.New([]byte("harbor-admin")), nil
}
func (fakeCredentials) VaultRootToken(context.Context) (*secret.Value, error) {
	return secret.New([]byte("vault-root")), nil
}

type fakeStore struct {
	values         map[string]map[string][]byte
	configureCalls int
	writeCalls     int
}

func (f *fakeStore) Configure(context.Context, *secret.Value) error { f.configureCalls++; return nil }
func (f *fakeStore) Read(_ context.Context, _ *secret.Value, ref vaultapi.SecretRef) (map[string]*secret.Value, bool, error) {
	stored, exists := f.values[ref.Path]
	if !exists {
		return nil, false, nil
	}
	result := make(map[string]*secret.Value, len(stored))
	for key, value := range stored {
		result[key] = secret.New(value)
	}
	return result, true, nil
}
func (f *fakeStore) Write(_ context.Context, _ *secret.Value, ref vaultapi.SecretRef, values map[string]*secret.Value) error {
	f.writeCalls++
	if f.values == nil {
		f.values = make(map[string]map[string][]byte)
	}
	f.values[ref.Path] = make(map[string][]byte, len(values))
	for key, value := range values {
		f.values[ref.Path][key] = value.Copy()
	}
	return nil
}

type fakeMachine struct {
	minted        *MachineCredential
	validateErr   error
	mintCalls     int
	rotateCalls   int
	validateCalls int
}

func (f *fakeMachine) MintOrRecover(context.Context, *secret.Value) (*MachineCredential, error) {
	f.mintCalls++
	return cloneMachineCredential(f.minted), nil
}
func (f *fakeMachine) Validate(context.Context, string, *secret.Value) error {
	f.validateCalls++
	return f.validateErr
}
func (f *fakeMachine) Rotate(context.Context, *secret.Value) (*MachineCredential, error) {
	f.rotateCalls++
	return cloneMachineCredential(f.minted), nil
}

func cloneMachineCredential(value *MachineCredential) *MachineCredential {
	if value == nil {
		return &MachineCredential{Username: "machine", Secret: secret.New([]byte("secret"))}
	}
	copy := &MachineCredential{Username: value.Username, Secret: secret.New(value.Secret.Copy()), ID: value.ID, Scopes: append([]string(nil), value.Scopes...)}
	if value.VaultFields != nil {
		copy.VaultFields = make(map[string]*secret.Value, len(value.VaultFields))
		for key, field := range value.VaultFields {
			copy.VaultFields[key] = secret.New(field.Copy())
		}
	}
	return copy
}
