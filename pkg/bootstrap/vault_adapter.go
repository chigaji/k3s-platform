package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	vault "github.com/hashicorp/vault/api"

	"github.com/chigaji/platform-cli/internal/httpclient"
	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

// VaultAdapterConfig configures direct Vault API access during bootstrap.
type VaultAdapterConfig struct {
	Addresses         []string
	CACert            string
	Timeout           time.Duration
	AllowInsecureHTTP bool
}

// VaultAdapter implements VaultOperator and ControlPlaneStore.
type VaultAdapter struct {
	config     VaultAdapterConfig
	httpClient *http.Client
}

// NewVaultAdapter constructs a direct Vault bootstrap adapter.
func NewVaultAdapter(config VaultAdapterConfig) (*VaultAdapter, error) {
	if len(config.Addresses) == 0 || strings.TrimSpace(config.Addresses[0]) == "" {
		return nil, fmt.Errorf("at least one Vault address is required")
	}
	if config.Timeout <= 0 {
		config.Timeout = 30 * time.Second
	}
	client, err := httpclient.New(config.Addresses[0], config.CACert, config.Timeout, config.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	return &VaultAdapter{config: config, httpClient: client}, nil
}

func (a *VaultAdapter) Health(ctx context.Context) (vaultapi.Health, error) {
	client, err := a.client(a.config.Addresses[0], nil)
	if err != nil {
		return vaultapi.Health{}, err
	}
	status, err := client.Sys().SealStatusWithContext(ctx)
	if err != nil {
		return vaultapi.Health{}, sanitizedAPIError("read Vault seal status", err)
	}
	return vaultapi.Health{
		Initialized: status.Initialized,
		Sealed:      status.Sealed,
		Version:     status.Version,
		ClusterID:   status.ClusterID,
	}, nil
}

func (a *VaultAdapter) Init(ctx context.Context, opts VaultInitOptions) (*InitMaterial, VaultInitMetadata, error) {
	client, err := a.client(a.config.Addresses[0], nil)
	if err != nil {
		return nil, VaultInitMetadata{}, err
	}
	response, err := client.Sys().InitWithContext(ctx, &vault.InitRequest{
		SecretShares: opts.KeyShares, SecretThreshold: opts.KeyThreshold, PGPKeys: opts.PGPKeys,
	})
	if err != nil {
		return nil, VaultInitMetadata{}, sanitizedAPIError("Vault init request failed", err)
	}
	shares := response.KeysB64
	if len(shares) == 0 {
		shares = response.Keys
	}
	usesRecovery := false
	if len(response.RecoveryKeysB64) > 0 || len(response.RecoveryKeys) > 0 {
		usesRecovery = true
		shares = response.RecoveryKeysB64
		if len(shares) == 0 {
			shares = response.RecoveryKeys
		}
	}
	material := &InitMaterial{Shares: make([]*secret.Value, 0, len(shares)), RootToken: secret.New([]byte(response.RootToken)), UsesRecovery: usesRecovery}
	for _, share := range shares {
		material.Shares = append(material.Shares, secret.New([]byte(share)))
	}
	status, statusErr := client.Sys().SealStatusWithContext(ctx)
	clusterID := "unknown"
	if statusErr == nil && status.ClusterID != "" {
		clusterID = status.ClusterID
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", clusterID, opts.KeyShares, opts.KeyThreshold)))
	metadata := VaultInitMetadata{
		InitializedAt: time.Now().UTC(), KeyShares: opts.KeyShares, KeyThreshold: opts.KeyThreshold,
		UsesRecovery: usesRecovery, Fingerprint: hex.EncodeToString(sum[:]),
	}
	return material, metadata, nil
}

func (a *VaultAdapter) Unseal(ctx context.Context, share *secret.Value) (VaultSealStatus, error) {
	shareBytes := share.Copy()
	defer erase(shareBytes)
	shareString := string(shareBytes)
	result := VaultSealStatus{Members: make(map[string]bool)}
	for _, address := range a.config.Addresses {
		client, err := a.client(address, nil)
		if err != nil {
			return VaultSealStatus{}, err
		}
		status, err := client.Sys().SealStatusWithContext(ctx)
		if err != nil {
			return VaultSealStatus{}, sanitizedAPIError("read Vault member seal status", err)
		}
		if status.Sealed {
			status, err = client.Sys().UnsealWithContext(ctx, shareString)
			if err != nil {
				return VaultSealStatus{}, sanitizedAPIError("submit share to Vault member", err)
			}
		}
		result.Members[address] = status.Sealed
		result.Sealed = result.Sealed || status.Sealed
		if status.Progress > result.Progress {
			result.Progress = status.Progress
		}
		if status.T > result.Threshold {
			result.Threshold = status.T
		}
	}
	return result, nil
}

func (a *VaultAdapter) Configure(ctx context.Context, rootToken *secret.Value) error {
	client, err := a.client(a.config.Addresses[0], rootToken)
	if err != nil {
		return err
	}
	mounts, err := client.Sys().ListMountsWithContext(ctx)
	if err != nil {
		return sanitizedAPIError("list Vault mounts", err)
	}
	if existing, ok := mounts["kv/"]; ok {
		if existing.Type != "kv" || existing.Options["version"] != "2" {
			return fmt.Errorf("Vault mount kv/ exists but is not KV v2")
		}
	} else if err := client.Sys().MountWithContext(ctx, "kv", &vault.MountInput{Type: "kv", Options: map[string]string{"version": "2"}}); err != nil {
		return sanitizedAPIError("enable Vault KV v2 mount", err)
	}
	auths, err := client.Sys().ListAuthWithContext(ctx)
	if err != nil {
		return sanitizedAPIError("list Vault auth methods", err)
	}
	if existing, ok := auths["kubernetes/"]; ok {
		if existing.Type != "kubernetes" {
			return fmt.Errorf("Vault auth path kubernetes/ exists with type %q", existing.Type)
		}
	} else if err := client.Sys().EnableAuthWithOptionsWithContext(ctx, "kubernetes", &vault.EnableAuthOptions{Type: "kubernetes"}); err != nil {
		return sanitizedAPIError("enable Vault Kubernetes auth", err)
	}
	if _, err := client.Logical().WriteWithContext(ctx, "auth/kubernetes/config", map[string]any{"kubernetes_host": "https://kubernetes.default.svc", "disable_local_ca_jwt": false}); err != nil {
		return sanitizedAPIError("configure Vault Kubernetes auth", err)
	}
	if err := client.Sys().PutPolicyWithContext(ctx, "platform-cli-operator", platformOperatorPolicy); err != nil {
		return sanitizedAPIError("configure Vault platform operator policy", err)
	}
	if existing, ok := auths["approle/"]; ok {
		if existing.Type != "approle" {
			return fmt.Errorf("Vault auth path approle/ exists with type %q", existing.Type)
		}
	} else if err := client.Sys().EnableAuthWithOptionsWithContext(ctx, "approle", &vault.EnableAuthOptions{Type: "approle"}); err != nil {
		return sanitizedAPIError("enable Vault AppRole auth", err)
	}
	if _, err := client.Logical().WriteWithContext(ctx, "auth/approle/role/platform-cli-operator", map[string]any{"token_policies": []string{"platform-cli-operator"}, "token_type": "service", "token_ttl": "1h", "token_max_ttl": "4h", "secret_id_ttl": "720h", "secret_id_num_uses": 0}); err != nil {
		return sanitizedAPIError("configure Vault platform operator AppRole", err)
	}
	return nil
}

const platformOperatorPolicy = `path "kv/data/platform-cli/control-plane/*" {
  capabilities = ["read"]
}
path "kv/data/platform-cli/services/*" {
  capabilities = ["create", "read", "update"]
}
path "kv/metadata/teams/*" {
  capabilities = ["create", "read", "update", "list"]
}
path "sys/policies/acl/svc-*" {
  capabilities = ["create", "read", "update", "delete"]
}
path "sys/policies/acl/platform-cli-argocd-repositories" {
  capabilities = ["create", "read", "update"]
}
path "auth/kubernetes/role/svc-*" {
  capabilities = ["create", "read", "update", "delete"]
}
path "auth/kubernetes/role/platform-cli-argocd-repositories" {
  capabilities = ["create", "read", "update"]
}`

func (a *VaultAdapter) Read(ctx context.Context, rootToken *secret.Value, ref vaultapi.SecretRef) (map[string]*secret.Value, bool, error) {
	if err := validateControlPlaneRef(ref); err != nil {
		return nil, false, err
	}
	client, err := a.client(a.config.Addresses[0], rootToken)
	if err != nil {
		return nil, false, err
	}
	response, err := client.Logical().ReadWithContext(ctx, ref.Mount+"/data/"+ref.Path)
	if err != nil {
		return nil, false, sanitizedAPIError("read generated Vault credential", err)
	}
	if response == nil {
		return nil, false, nil
	}
	raw, ok := response.Data["data"].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("generated Vault credential has an invalid data envelope")
	}
	values := make(map[string]*secret.Value, len(raw))
	for key, value := range raw {
		text, ok := value.(string)
		if !ok {
			destroyValues(values)
			return nil, false, fmt.Errorf("generated Vault credential field %q is not a string", key)
		}
		values[key] = secret.New([]byte(text))
	}
	return values, true, nil
}

func (a *VaultAdapter) Write(ctx context.Context, rootToken *secret.Value, ref vaultapi.SecretRef, values map[string]*secret.Value) error {
	if err := validateControlPlaneRef(ref); err != nil {
		return err
	}
	client, err := a.client(a.config.Addresses[0], rootToken)
	if err != nil {
		return err
	}
	data := make(map[string]any, len(values))
	for key, value := range values {
		copy := value.Copy()
		data[key] = string(copy)
		erase(copy)
	}
	_, err = client.Logical().WriteWithContext(ctx, ref.Mount+"/data/"+ref.Path, map[string]any{"data": data})
	for key := range data {
		data[key] = nil
	}
	if err != nil {
		return sanitizedAPIError("write generated Vault credential", err)
	}
	return nil
}

func (a *VaultAdapter) client(address string, token *secret.Value) (*vault.Client, error) {
	config := vault.DefaultConfig()
	config.Address = strings.TrimSuffix(address, "/")
	config.HttpClient = a.httpClient
	client, err := vault.NewClient(config)
	if err != nil {
		return nil, fmt.Errorf("construct Vault client: %w", err)
	}
	if token != nil {
		copy := token.Copy()
		client.SetToken(string(copy))
		erase(copy)
	}
	return client, nil
}

func validateControlPlaneRef(ref vaultapi.SecretRef) error {
	if ref.Mount != "kv" || !strings.HasPrefix(ref.Path, "platform-cli/control-plane/") {
		return fmt.Errorf("refusing generated credential write outside the platform control-plane path")
	}
	return nil
}

func sanitizedAPIError(operation string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s (API request failed; response details suppressed)", operation)
}
