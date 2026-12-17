package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/internal/signing"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

var (
	ErrVaultSealed        = errors.New("Vault is sealed")
	ErrVaultUninitialized = errors.New("Vault is not initialized")
)

var (
	giteaCredentialRef   = vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/control-plane/gitea", Keys: []string{"username", "token"}}
	harborCredentialRef  = vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/control-plane/harbor", Keys: []string{"username", "secret"}}
	signingCredentialRef = vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/control-plane/signing", Keys: []string{"privateKey", "password", "publicKey"}}
)

// InitMaterial is the sensitive result of Vault initialization. It is confined
// to this package's initialization path and must be destroyed after display.
type InitMaterial struct {
	Shares       []*secret.Value
	RootToken    *secret.Value
	UsesRecovery bool
}

// Destroy best-effort erases every owned sensitive value.
func (m *InitMaterial) Destroy() {
	for _, share := range m.Shares {
		if share != nil {
			share.Destroy()
		}
	}
	if m.RootToken != nil {
		m.RootToken.Destroy()
	}
}

// MaterialPresenter guards and performs the one-time terminal display. Prepare
// must verify the TTY and collect the explicit operator acknowledgement before
// VaultOperator.Init is allowed to run.
type MaterialPresenter interface {
	Prepare(ctx context.Context, opts VaultInitOptions) error
	Display(ctx context.Context, material *InitMaterial, metadata VaultInitMetadata) error
}

// VaultOperator owns Vault's initialization/seal APIs.
type VaultOperator interface {
	Health(ctx context.Context) (vaultapi.Health, error)
	Init(ctx context.Context, opts VaultInitOptions) (*InitMaterial, VaultInitMetadata, error)
	Unseal(ctx context.Context, share *secret.Value) (VaultSealStatus, error)
}

// ControlPlaneStore configures Vault and stores only generated platform
// credentials. It must reject application-data paths.
type ControlPlaneStore interface {
	Configure(ctx context.Context, rootToken *secret.Value) error
	Read(ctx context.Context, rootToken *secret.Value, ref vaultapi.SecretRef) (map[string]*secret.Value, bool, error)
	Write(ctx context.Context, rootToken *secret.Value, ref vaultapi.SecretRef, values map[string]*secret.Value) error
}

// MachineCredential is a one-time Gitea PAT or Harbor robot secret.
type MachineCredential struct {
	Username    string
	Secret      *secret.Value
	VaultFields map[string]*secret.Value
	ID          string
	Scopes      []string
	ExpiresAt   time.Time
}

// Destroy erases the credential secret.
func (c *MachineCredential) Destroy() {
	if c.Secret != nil {
		c.Secret.Destroy()
	}
	destroyValues(c.VaultFields)
}

// MachineBootstrapClient mints, recovers, validates, and rotates exactly one
// deterministic machine identity in an external system.
type MachineBootstrapClient interface {
	MintOrRecover(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error)
	Validate(ctx context.Context, username string, credential *secret.Value) error
	Rotate(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error)
}

// Service implements the one-time bootstrap state machine.
type Service struct {
	vault       VaultOperator
	store       ControlPlaneStore
	gitea       MachineBootstrapClient
	harbor      MachineBootstrapClient
	credentials CredentialSource
	presenter   MaterialPresenter
	now         func() time.Time
	rootMu      sync.Mutex
	rootToken   *secret.Value
}

// Destroy releases sensitive values cached only for one command invocation.
func (s *Service) Destroy() {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	if s.rootToken != nil {
		s.rootToken.Destroy()
		s.rootToken = nil
	}
}

// Dependencies are explicit to keep bootstrap tests free of live systems.
type Dependencies struct {
	Vault       VaultOperator
	Store       ControlPlaneStore
	Gitea       MachineBootstrapClient
	Harbor      MachineBootstrapClient
	Credentials CredentialSource
	Presenter   MaterialPresenter
	Now         func() time.Time
}

// NewService validates and constructs a Bootstrapper.
func NewService(deps Dependencies) (*Service, error) {
	if deps.Vault == nil || deps.Store == nil || deps.Gitea == nil || deps.Harbor == nil || deps.Credentials == nil || deps.Presenter == nil {
		return nil, fmt.Errorf("bootstrap dependencies must not be nil")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Service{
		vault: deps.Vault, store: deps.Store, gitea: deps.Gitea, harbor: deps.Harbor,
		credentials: deps.Credentials, presenter: deps.Presenter, now: deps.Now,
	}, nil
}

// InitVault initializes Vault once and displays its sensitive result exactly
// once through the prepared presenter. Already initialized Vault is a no-op.
func (s *Service) InitVault(ctx context.Context, opts VaultInitOptions) (VaultInitMetadata, error) {
	health, err := s.vault.Health(ctx)
	if err != nil {
		return VaultInitMetadata{}, fmt.Errorf("check Vault initialization: %w", err)
	}
	if health.Initialized {
		return metadataFromHealth(health, opts), nil
	}
	if err := validateInitOptions(opts); err != nil {
		return VaultInitMetadata{}, err
	}
	if err := s.presenter.Prepare(ctx, opts); err != nil {
		return VaultInitMetadata{}, fmt.Errorf("prepare one-time Vault material display: %w", err)
	}
	material, metadata, err := s.vault.Init(ctx, opts)
	if err != nil {
		return VaultInitMetadata{}, fmt.Errorf("initialize Vault: %w", err)
	}
	if material == nil || material.RootToken == nil || len(material.Shares) == 0 {
		return VaultInitMetadata{}, fmt.Errorf("Vault initialization returned incomplete recovery material")
	}
	defer material.Destroy()
	if err := s.presenter.Display(ctx, material, metadata); err != nil {
		return VaultInitMetadata{}, fmt.Errorf("display one-time Vault material: %w", err)
	}
	return metadata, nil
}

// SubmitUnsealShare submits one share without retaining it.
func (s *Service) SubmitUnsealShare(ctx context.Context, share *secret.Value) (VaultSealStatus, error) {
	if share == nil {
		return VaultSealStatus{}, fmt.Errorf("unseal share must not be empty")
	}
	shareCopy := share.Copy()
	empty := len(shareCopy) == 0
	erase(shareCopy)
	if empty {
		return VaultSealStatus{}, fmt.Errorf("unseal share must not be empty")
	}
	defer share.Destroy()
	health, err := s.vault.Health(ctx)
	if err != nil {
		return VaultSealStatus{}, fmt.Errorf("check Vault seal status: %w", err)
	}
	if !health.Initialized {
		return VaultSealStatus{}, ErrVaultUninitialized
	}
	if !health.Sealed {
		return VaultSealStatus{Sealed: false}, nil
	}
	status, err := s.vault.Unseal(ctx, share)
	if err != nil {
		return VaultSealStatus{}, fmt.Errorf("submit Vault unseal share: %w", err)
	}
	return status, nil
}

func (s *Service) BootstrapGitea(ctx context.Context) (vaultapi.SecretRef, error) {
	return s.bootstrapMachine(ctx, giteaCredentialRef, s.gitea, s.credentials.GiteaAdminToken, false)
}

func (s *Service) BootstrapHarbor(ctx context.Context) (vaultapi.SecretRef, error) {
	return s.bootstrapMachine(ctx, harborCredentialRef, s.harbor, s.credentials.HarborAdminPassword, false)
}
func (s *Service) BootstrapSigning(ctx context.Context) (vaultapi.SecretRef, error) {
	root, err := s.readyRootToken(ctx)
	if err != nil {
		return vaultapi.SecretRef{}, err
	}
	defer root.Destroy()
	values, exists, err := s.store.Read(ctx, root, signingCredentialRef)
	if err != nil {
		return vaultapi.SecretRef{}, fmt.Errorf("read signing material: %w", err)
	}
	if exists {
		defer destroyValues(values)
		if signingFieldsValid(values) {
			return signingCredentialRef, nil
		}
		return vaultapi.SecretRef{}, fmt.Errorf("stored signing material is incomplete; repair it through the explicit bootstrap procedure")
	}
	material, err := signing.Generate()
	if err != nil {
		return vaultapi.SecretRef{}, err
	}
	defer material.Destroy()
	public := secret.New(material.PublicKey)
	defer public.Destroy()
	values = map[string]*secret.Value{"privateKey": material.PrivateKey, "password": material.Password, "publicKey": public}
	if err := s.store.Write(ctx, root, signingCredentialRef, values); err != nil {
		return vaultapi.SecretRef{}, fmt.Errorf("store signing material in Vault: %w", err)
	}
	stored, ok, err := s.store.Read(ctx, root, signingCredentialRef)
	if err != nil || !ok {
		return vaultapi.SecretRef{}, fmt.Errorf("verify signing material Vault write")
	}
	defer destroyValues(stored)
	if !signingFieldsValid(stored) {
		return vaultapi.SecretRef{}, fmt.Errorf("stored signing material is incomplete")
	}
	return signingCredentialRef, nil
}
func signingFieldsValid(values map[string]*secret.Value) bool {
	for _, key := range signingCredentialRef.Keys {
		v := values[key]
		if v == nil {
			return false
		}
		b := v.Copy()
		valid := len(b) > 0
		erase(b)
		if !valid {
			return false
		}
	}
	return true
}

func (s *Service) RotateGitea(ctx context.Context) (vaultapi.SecretRef, error) {
	return s.bootstrapMachine(ctx, giteaCredentialRef, s.gitea, s.credentials.GiteaAdminToken, true)
}

func (s *Service) RotateHarbor(ctx context.Context) (vaultapi.SecretRef, error) {
	return s.bootstrapMachine(ctx, harborCredentialRef, s.harbor, s.credentials.HarborAdminPassword, true)
}

func (s *Service) bootstrapMachine(
	ctx context.Context,
	ref vaultapi.SecretRef,
	client MachineBootstrapClient,
	adminSource func(context.Context) (*secret.Value, error),
	rotate bool,
) (vaultapi.SecretRef, error) {
	root, err := s.readyRootToken(ctx)
	if err != nil {
		return vaultapi.SecretRef{}, err
	}
	defer root.Destroy()

	if !rotate {
		values, exists, err := s.store.Read(ctx, root, ref)
		if err != nil {
			return vaultapi.SecretRef{}, fmt.Errorf("read generated credential reference: %w", err)
		}
		if exists {
			defer destroyValues(values)
			username, token, err := credentialFields(values, ref)
			if err == nil && ref.Path == giteaCredentialRef.Path {
				if values["readToken"] == nil || values["writeToken"] == nil {
					return vaultapi.SecretRef{}, fmt.Errorf("stored Gitea credential predates scoped source/GitOps tokens; use the explicit rotate-machine-credentials command")
				}
			}
			if err == nil && client.Validate(ctx, username, token) == nil {
				return ref, nil
			}
			return vaultapi.SecretRef{}, fmt.Errorf("stored machine credential is invalid; use the explicit rotate-machine-credentials command")
		}
	}

	admin, err := adminSource(ctx)
	if err != nil {
		return vaultapi.SecretRef{}, fmt.Errorf("read initial admin credential: %w", err)
	}
	defer admin.Destroy()

	var generated *MachineCredential
	if rotate {
		generated, err = client.Rotate(ctx, admin)
	} else {
		generated, err = client.MintOrRecover(ctx, admin)
	}
	if err != nil {
		return vaultapi.SecretRef{}, fmt.Errorf("mint scoped machine credential: %w", err)
	}
	defer generated.Destroy()

	key := "token"
	if ref.Path == harborCredentialRef.Path {
		key = "secret"
	}
	username := secret.New([]byte(generated.Username))
	defer username.Destroy()
	values := map[string]*secret.Value{"username": username, key: generated.Secret}
	for field, value := range generated.VaultFields {
		values[field] = value
	}
	if err := s.store.Write(ctx, root, ref, values); err != nil {
		return vaultapi.SecretRef{}, fmt.Errorf("store generated credential in Vault: %w", err)
	}
	stored, exists, err := s.store.Read(ctx, root, ref)
	if err != nil || !exists {
		return vaultapi.SecretRef{}, fmt.Errorf("verify generated credential Vault write")
	}
	defer destroyValues(stored)
	storedUsername, storedCredential, err := credentialFields(stored, ref)
	if err != nil {
		return vaultapi.SecretRef{}, fmt.Errorf("verify generated credential Vault fields: %w", err)
	}
	if err := client.Validate(ctx, storedUsername, storedCredential); err != nil {
		return vaultapi.SecretRef{}, fmt.Errorf("validate generated machine credential: %w", err)
	}
	return ref, nil
}

// IsBootstrapped performs live checks and never treats recorded state as proof.
func (s *Service) IsBootstrapped(ctx context.Context) (BootstrapStatus, error) {
	health, err := s.vault.Health(ctx)
	if err != nil {
		return BootstrapStatus{}, fmt.Errorf("check Vault health: %w", err)
	}
	status := BootstrapStatus{VaultInitialized: health.Initialized, VaultSealed: health.Sealed}
	if !health.Initialized || health.Sealed {
		return status, nil
	}
	root, err := s.cachedRootToken(ctx)
	if err != nil {
		return status, fmt.Errorf("read Vault bootstrap credential: %w", err)
	}
	defer root.Destroy()
	if err := s.store.Configure(ctx, root); err != nil {
		return status, fmt.Errorf("verify Vault bootstrap configuration: %w", err)
	}
	status.VaultConfigured = true
	status.GiteaCredential, err = s.credentialValid(ctx, root, giteaCredentialRef, s.gitea)
	if err != nil {
		return status, err
	}
	status.HarborCredential, err = s.credentialValid(ctx, root, harborCredentialRef, s.harbor)
	if err != nil {
		return status, err
	}
	values, exists, readErr := s.store.Read(ctx, root, signingCredentialRef)
	if readErr != nil {
		return status, fmt.Errorf("read signing material status: %w", readErr)
	}
	if exists {
		defer destroyValues(values)
		status.SigningMaterial = signingFieldsValid(values)
	}
	status.Complete = status.VaultConfigured && status.GiteaCredential && status.HarborCredential && status.SigningMaterial
	return status, nil
}

func (s *Service) readyRootToken(ctx context.Context) (*secret.Value, error) {
	health, err := s.vault.Health(ctx)
	if err != nil {
		return nil, fmt.Errorf("check Vault health: %w", err)
	}
	if !health.Initialized {
		return nil, ErrVaultUninitialized
	}
	if health.Sealed {
		return nil, ErrVaultSealed
	}
	root, err := s.cachedRootToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("read Vault root token: %w", err)
	}
	if err := s.store.Configure(ctx, root); err != nil {
		root.Destroy()
		return nil, fmt.Errorf("configure Vault control-plane store: %w", err)
	}
	return root, nil
}

func (s *Service) cachedRootToken(ctx context.Context) (*secret.Value, error) {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	if s.rootToken != nil && !s.rootToken.Destroyed() {
		copy := s.rootToken.Copy()
		defer erase(copy)
		return secret.New(copy), nil
	}
	value, err := s.credentials.VaultRootToken(ctx)
	if err != nil {
		return nil, err
	}
	copy := value.Copy()
	s.rootToken = secret.New(copy)
	erase(copy)
	return value, nil
}

func (s *Service) credentialValid(ctx context.Context, root *secret.Value, ref vaultapi.SecretRef, client MachineBootstrapClient) (bool, error) {
	values, exists, err := s.store.Read(ctx, root, ref)
	if err != nil || !exists {
		return false, err
	}
	defer destroyValues(values)
	if ref.Path == giteaCredentialRef.Path && (values["readToken"] == nil || values["writeToken"] == nil) {
		return false, nil
	}
	username, token, err := credentialFields(values, ref)
	if err != nil {
		return false, nil
	}
	return client.Validate(ctx, username, token) == nil, nil
}

func credentialFields(values map[string]*secret.Value, ref vaultapi.SecretRef) (string, *secret.Value, error) {
	usernameValue := values["username"]
	key := "token"
	if ref.Path == harborCredentialRef.Path {
		key = "secret"
	}
	token := values[key]
	if usernameValue == nil || token == nil {
		return "", nil, fmt.Errorf("credential is missing required fields")
	}
	usernameBytes := usernameValue.Copy()
	defer erase(usernameBytes)
	return string(usernameBytes), token, nil
}

func destroyValues(values map[string]*secret.Value) {
	for _, value := range values {
		if value != nil {
			value.Destroy()
		}
	}
}

func erase(value []byte) {
	for i := range value {
		value[i] = 0
	}
}

func validateInitOptions(opts VaultInitOptions) error {
	if opts.KeyShares < 1 || opts.KeyThreshold < 1 || opts.KeyThreshold > opts.KeyShares {
		return fmt.Errorf("invalid Vault quorum: key threshold must be between 1 and key shares")
	}
	if len(opts.PGPKeys) != 0 && len(opts.PGPKeys) != opts.KeyShares {
		return fmt.Errorf("Vault PGP key count must equal key shares")
	}
	return nil
}

func metadataFromHealth(health vaultapi.Health, opts VaultInitOptions) VaultInitMetadata {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", health.ClusterID, opts.KeyShares, opts.KeyThreshold)))
	return VaultInitMetadata{
		KeyShares: opts.KeyShares, KeyThreshold: opts.KeyThreshold,
		Fingerprint: hex.EncodeToString(sum[:]),
	}
}
