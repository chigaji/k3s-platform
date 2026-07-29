// Package vaultapi defines the testable Vault boundary used for platform
// policies, Kubernetes auth roles, and generated control-plane credentials.
// Application secret values are intentionally absent from this API.
package vaultapi

import (
	"context"
	"net/http"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
)

type TokenProvider interface {
	Token(context.Context) (*secret.Value, error)
}
type Config struct {
	Address, CACert   string
	Timeout           time.Duration
	AllowInsecureHTTP bool
	HTTPClient        *http.Client
	TokenProvider     TokenProvider
}

// SecretRef is a non-sensitive pointer to named keys in Vault.
type SecretRef struct {
	Mount string   `json:"mount" yaml:"mount"`
	Path  string   `json:"path" yaml:"path"`
	Keys  []string `json:"keys,omitempty" yaml:"keys,omitempty"`
}

// Health describes Vault's operator-relevant state without secret data.
type Health struct {
	Initialized bool
	Sealed      bool
	Standby     bool
	Version     string
	ClusterID   string
}

// PolicySpec declares an ACL policy by stable name and canonical HCL rules.
type PolicySpec struct {
	Name  string
	Rules string
}

// KubernetesRoleSpec binds one Vault role to exact Kubernetes identities.
type KubernetesRoleSpec struct {
	Name                string
	ServiceAccountNames []string
	Namespaces          []string
	Audience            string
	Policies            []string
	TokenTTL            time.Duration
	TokenMaxTTL         time.Duration
}

// ServiceAccessSpec is the mechanical Vault/ESO boundary for one service.
type ServiceAccessSpec struct {
	Team         string
	Service      string
	DataPath     string
	MetadataPath string
	Policy       PolicySpec
	Role         KubernetesRoleSpec
}

// ReconcileResult reports a non-sensitive idempotent API outcome.
type ReconcileResult struct {
	Created bool
	Updated bool
	ID      string
}
type Inspection struct {
	Complete bool
	Exists   bool
	Conflict bool
	Reason   string
}

// Client is the narrow Vault API consumed by bootstrap and onboarding.
// PutGeneratedCredential accepts only platform control-plane paths; concrete
// implementations must reject application-data paths.
type Client interface {
	InspectServiceAccess(ctx context.Context, spec ServiceAccessSpec) (Inspection, error)
	InspectPolicy(ctx context.Context, spec PolicySpec) (Inspection, error)
	InspectKubernetesRole(ctx context.Context, spec KubernetesRoleSpec) (Inspection, error)
	Health(ctx context.Context) (Health, error)
	EnsureKVv2(ctx context.Context, mount string) (ReconcileResult, error)
	EnsurePolicy(ctx context.Context, spec PolicySpec) (ReconcileResult, error)
	EnsureKubernetesRole(ctx context.Context, spec KubernetesRoleSpec) (ReconcileResult, error)
	EnsureServiceAccess(ctx context.Context, spec ServiceAccessSpec) (ReconcileResult, error)
	PutGeneratedCredential(ctx context.Context, ref SecretRef, values map[string]*secret.Value) error
	ReadGeneratedCredential(ctx context.Context, ref SecretRef, key string) (*secret.Value, error)
	GeneratedCredentialExists(ctx context.Context, ref SecretRef) (bool, error)
	EnsurePathMetadata(ctx context.Context, mount, path string, metadata map[string]string) (ReconcileResult, error)
	DeleteServiceAccess(ctx context.Context, spec ServiceAccessSpec) error
}
