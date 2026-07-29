// Package bootstrap owns one-time trust establishment. Sensitive Vault init
// material is displayed by the concrete implementation and never returned from
// this package's public contract.
package bootstrap

import (
	"context"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

// VaultInitOptions controls the one irreversible initialization operation.
type VaultInitOptions struct {
	KeyShares    int
	KeyThreshold int
	PGPKeys      []string
}

// VaultInitMetadata contains only non-sensitive facts safe for orchestration
// state and logs. It never contains keys, tokens, or recovery material.
type VaultInitMetadata struct {
	InitializedAt time.Time
	KeyShares     int
	KeyThreshold  int
	UsesRecovery  bool
	Fingerprint   string
}

// VaultSealStatus reports progress after one operator-supplied share.
type VaultSealStatus struct {
	Sealed    bool            `json:"sealed" yaml:"sealed"`
	Progress  int             `json:"progress" yaml:"progress"`
	Threshold int             `json:"threshold" yaml:"threshold"`
	Members   map[string]bool `json:"members,omitempty" yaml:"members,omitempty"`
}

// CredentialSource obtains bootstrap inputs from a no-echo TTY or explicitly
// supported environment variables. Implementations must never format values.
type CredentialSource interface {
	GiteaAdminToken(ctx context.Context) (*secret.Value, error)
	HarborAdminPassword(ctx context.Context) (*secret.Value, error)
	VaultRootToken(ctx context.Context) (*secret.Value, error)
}

// BootstrapStatus is a non-sensitive, resumable phase report.
type BootstrapStatus struct {
	FoundationInstalled bool `json:"foundationInstalled" yaml:"foundationInstalled"`
	VaultInitialized    bool `json:"vaultInitialized" yaml:"vaultInitialized"`
	VaultSealed         bool `json:"vaultSealed" yaml:"vaultSealed"`
	VaultConfigured     bool `json:"vaultConfigured" yaml:"vaultConfigured"`
	GiteaCredential     bool `json:"giteaCredential" yaml:"giteaCredential"`
	HarborCredential    bool `json:"harborCredential" yaml:"harborCredential"`
	SigningMaterial     bool `json:"signingMaterial" yaml:"signingMaterial"`
	Complete            bool `json:"complete" yaml:"complete"`
}

// Bootstrapper establishes initial trust exactly once per cluster.
//
// InitVault returns only VaultInitMetadata. The concrete bootstrapper owns the
// mandatory one-time terminal display, ensuring keys and root token cannot be
// returned to a Cobra command or generic logger by this interface.
type Bootstrapper interface {
	InitVault(ctx context.Context, opts VaultInitOptions) (VaultInitMetadata, error)
	SubmitUnsealShare(ctx context.Context, share *secret.Value) (VaultSealStatus, error)
	BootstrapGitea(ctx context.Context) (vaultapi.SecretRef, error)
	BootstrapHarbor(ctx context.Context) (vaultapi.SecretRef, error)
	BootstrapSigning(ctx context.Context) (vaultapi.SecretRef, error)
	RotateGitea(ctx context.Context) (vaultapi.SecretRef, error)
	RotateHarbor(ctx context.Context) (vaultapi.SecretRef, error)
	IsBootstrapped(ctx context.Context) (BootstrapStatus, error)
}
