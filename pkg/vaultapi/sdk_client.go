package vaultapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/internal/httpclient"
	"github.com/chigaji/platform-cli/internal/secret"
	vault "github.com/hashicorp/vault/api"
)

type SDKClient struct {
	config Config
	http   *http.Client
}

func New(config Config) (*SDKClient, error) {
	if strings.TrimSpace(config.Address) == "" {
		return nil, fmt.Errorf("Vault address is required")
	}
	if config.TokenProvider == nil {
		return nil, fmt.Errorf("Vault token provider is required")
	}
	if config.Timeout <= 0 {
		config.Timeout = 30 * time.Second
	}
	h := config.HTTPClient
	if h == nil {
		var err error
		h, err = httpclient.New(config.Address, config.CACert, config.Timeout, config.AllowInsecureHTTP)
		if err != nil {
			return nil, err
		}
	}
	return &SDKClient{config: config, http: h}, nil
}
func (c *SDKClient) client(ctx context.Context, authenticated bool) (*vault.Client, error) {
	cfg := vault.DefaultConfig()
	cfg.Address = strings.TrimSuffix(c.config.Address, "/")
	cfg.HttpClient = c.http
	v, err := vault.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("construct Vault client")
	}
	if authenticated {
		t, err := c.config.TokenProvider.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("obtain Vault credential")
		}
		if t == nil {
			return nil, fmt.Errorf("Vault credential provider returned no credential")
		}
		b := t.Copy()
		t.Destroy()
		v.SetToken(string(b))
		wipe(b)
	}
	return v, nil
}
func safe(op string, _ error) error {
	return fmt.Errorf("%s (API request failed; response details suppressed)", op)
}
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func (c *SDKClient) Health(ctx context.Context) (Health, error) {
	v, err := c.client(ctx, false)
	if err != nil {
		return Health{}, err
	}
	h, err := v.Sys().HealthWithContext(ctx)
	if err != nil {
		return Health{}, safe("read Vault health", err)
	}
	return Health{Initialized: h.Initialized, Sealed: h.Sealed, Standby: h.Standby, Version: h.Version, ClusterID: h.ClusterID}, nil
}
func (c *SDKClient) EnsureKVv2(ctx context.Context, mount string) (ReconcileResult, error) {
	mount = strings.Trim(mount, "/")
	if mount == "" || strings.Contains(mount, "/") {
		return ReconcileResult{}, fmt.Errorf("Vault KV mount must be one path segment")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return ReconcileResult{}, err
	}
	ms, err := v.Sys().ListMountsWithContext(ctx)
	if err != nil {
		return ReconcileResult{}, safe("list Vault mounts", err)
	}
	if m, ok := ms[mount+"/"]; ok {
		if m.Type != "kv" || m.Options["version"] != "2" {
			return ReconcileResult{}, fmt.Errorf("Vault mount %q exists but is not KV v2", mount)
		}
		return ReconcileResult{ID: mount}, nil
	}
	if err := v.Sys().MountWithContext(ctx, mount, &vault.MountInput{Type: "kv", Options: map[string]string{"version": "2"}}); err != nil {
		return ReconcileResult{}, safe("enable Vault KV v2", err)
	}
	return ReconcileResult{ID: mount, Created: true}, nil
}
func (c *SDKClient) EnsurePolicy(ctx context.Context, s PolicySpec) (ReconcileResult, error) {
	if strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Rules) == "" {
		return ReconcileResult{}, fmt.Errorf("Vault policy name and rules are required")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return ReconcileResult{}, err
	}
	old, err := v.Sys().GetPolicyWithContext(ctx, s.Name)
	if err != nil {
		return ReconcileResult{}, safe("read Vault policy", err)
	}
	if canonical(old) == canonical(s.Rules) {
		return ReconcileResult{ID: s.Name}, nil
	}
	if err := v.Sys().PutPolicyWithContext(ctx, s.Name, s.Rules); err != nil {
		return ReconcileResult{}, safe("write Vault policy", err)
	}
	return ReconcileResult{ID: s.Name, Created: strings.TrimSpace(old) == "", Updated: strings.TrimSpace(old) != ""}, nil
}
func canonical(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := range lines {
		lines[i] = strings.Join(strings.Fields(lines[i]), " ")
	}
	return strings.Join(lines, "\n")
}

func (c *SDKClient) InspectPolicy(ctx context.Context, s PolicySpec) (Inspection, error) {
	if strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Rules) == "" {
		return Inspection{}, fmt.Errorf("Vault policy name and rules are required")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return Inspection{}, err
	}
	rules, err := v.Sys().GetPolicyWithContext(ctx, s.Name)
	if err != nil {
		return Inspection{}, safe("inspect Vault policy", err)
	}
	if strings.TrimSpace(rules) == "" {
		return Inspection{}, nil
	}
	if canonical(rules) != canonical(s.Rules) {
		return Inspection{Exists: true, Conflict: true, Reason: "Vault policy differs"}, nil
	}
	return Inspection{Complete: true, Exists: true}, nil
}

func roleData(s KubernetesRoleSpec) map[string]any {
	return map[string]any{"bound_service_account_names": sorted(s.ServiceAccountNames), "bound_service_account_namespaces": sorted(s.Namespaces), "audience": s.Audience, "token_policies": sorted(s.Policies), "token_ttl": int64(s.TokenTTL / time.Second), "token_max_ttl": int64(s.TokenMaxTTL / time.Second)}
}
func sorted(v []string) []string { r := append([]string(nil), v...); sort.Strings(r); return r }
func (c *SDKClient) EnsureKubernetesRole(ctx context.Context, s KubernetesRoleSpec) (ReconcileResult, error) {
	if strings.TrimSpace(s.Name) == "" || len(s.ServiceAccountNames) == 0 || len(s.Namespaces) == 0 || len(s.Policies) == 0 || s.TokenTTL <= 0 || s.TokenMaxTTL < s.TokenTTL {
		return ReconcileResult{}, fmt.Errorf("invalid Vault Kubernetes role specification")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return ReconcileResult{}, err
	}
	path := "auth/kubernetes/role/" + s.Name
	old, err := v.Logical().ReadWithContext(ctx, path)
	if err != nil {
		return ReconcileResult{}, safe("read Vault Kubernetes role", err)
	}
	desired := roleData(s)
	if old != nil && roleMatches(old.Data, desired) {
		return ReconcileResult{ID: s.Name}, nil
	}
	if _, err := v.Logical().WriteWithContext(ctx, path, desired); err != nil {
		return ReconcileResult{}, safe("write Vault Kubernetes role", err)
	}
	return ReconcileResult{ID: s.Name, Created: old == nil, Updated: old != nil}, nil
}
func (c *SDKClient) InspectKubernetesRole(ctx context.Context, s KubernetesRoleSpec) (Inspection, error) {
	if strings.TrimSpace(s.Name) == "" || len(s.ServiceAccountNames) == 0 || len(s.Namespaces) == 0 || len(s.Policies) == 0 || s.TokenTTL <= 0 || s.TokenMaxTTL < s.TokenTTL {
		return Inspection{}, fmt.Errorf("invalid Vault Kubernetes role specification")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return Inspection{}, err
	}
	role, err := v.Logical().ReadWithContext(ctx, "auth/kubernetes/role/"+s.Name)
	if err != nil {
		return Inspection{}, safe("inspect Vault Kubernetes role", err)
	}
	if role == nil {
		return Inspection{}, nil
	}
	if !roleMatches(role.Data, roleData(s)) {
		return Inspection{Exists: true, Conflict: true, Reason: "Vault Kubernetes role differs"}, nil
	}
	return Inspection{Complete: true, Exists: true}, nil
}
func roleMatches(old, want map[string]any) bool {
	return stringSlice(old["bound_service_account_names"]) == stringSlice(want["bound_service_account_names"]) && stringSlice(old["bound_service_account_namespaces"]) == stringSlice(want["bound_service_account_namespaces"]) && fmt.Sprint(old["audience"]) == fmt.Sprint(want["audience"]) && stringSlice(first(old, "token_policies", "policies")) == stringSlice(want["token_policies"]) && number(old["token_ttl"]) == number(want["token_ttl"]) && number(old["token_max_ttl"]) == number(want["token_max_ttl"])
}
func first(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}
func stringSlice(v any) string {
	var ss []string
	switch x := v.(type) {
	case []string:
		ss = x
	case []any:
		for _, e := range x {
			ss = append(ss, fmt.Sprint(e))
		}
	case string:
		ss = strings.Split(x, ",")
	}
	sort.Strings(ss)
	return strings.Join(ss, "\x00")
}
func number(v any) string {
	switch x := v.(type) {
	case jsonNumber:
		return string(x)
	}
	return fmt.Sprint(v)
}

type jsonNumber string

func (c *SDKClient) EnsureServiceAccess(ctx context.Context, s ServiceAccessSpec) (ReconcileResult, error) {
	if err := validateService(s); err != nil {
		return ReconcileResult{}, err
	}
	p, err := c.EnsurePolicy(ctx, s.Policy)
	if err != nil {
		return ReconcileResult{}, err
	}
	r, err := c.EnsureKubernetesRole(ctx, s.Role)
	if err != nil {
		return ReconcileResult{}, err
	}
	return ReconcileResult{ID: s.Role.Name, Created: p.Created || r.Created, Updated: p.Updated || r.Updated}, nil
}
func (c *SDKClient) InspectServiceAccess(ctx context.Context, s ServiceAccessSpec) (Inspection, error) {
	if err := validateService(s); err != nil {
		return Inspection{}, err
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return Inspection{}, err
	}
	rules, err := v.Sys().GetPolicyWithContext(ctx, s.Policy.Name)
	if err != nil {
		return Inspection{}, safe("inspect Vault policy", err)
	}
	if strings.TrimSpace(rules) == "" {
		return Inspection{Complete: false}, nil
	}
	if canonical(rules) != canonical(s.Policy.Rules) {
		return Inspection{Exists: true, Conflict: true, Reason: "Vault service policy differs"}, nil
	}
	role, err := v.Logical().ReadWithContext(ctx, "auth/kubernetes/role/"+s.Role.Name)
	if err != nil {
		return Inspection{}, safe("inspect Vault Kubernetes role", err)
	}
	if role == nil {
		return Inspection{Exists: true, Complete: false}, nil
	}
	if !roleMatches(role.Data, roleData(s.Role)) {
		return Inspection{Exists: true, Conflict: true, Reason: "Vault Kubernetes role differs"}, nil
	}
	return Inspection{Exists: true, Complete: true}, nil
}
func validateService(s ServiceAccessSpec) error {
	base := "teams/" + s.Team + "/services/" + s.Service
	if s.Team == "" || s.Service == "" || s.DataPath != "kv/data/"+base+"/*" || s.MetadataPath != "kv/metadata/"+base+"/*" {
		return fmt.Errorf("Vault service paths do not match team/service identity")
	}
	name := "svc-" + s.Team + "-" + s.Service + "-eso"
	if s.Policy.Name != name || s.Role.Name != name || !reflect.DeepEqual(sorted(s.Role.ServiceAccountNames), []string{"external-secrets"}) || !reflect.DeepEqual(sorted(s.Role.Namespaces), []string{s.Team + "-" + s.Service}) || s.Role.Audience != "vault" {
		return fmt.Errorf("Vault service policy or role identity is invalid")
	}
	if !reflect.DeepEqual(sorted(s.Role.Policies), []string{name}) {
		return fmt.Errorf("Vault service role must contain exactly its service policy")
	}
	wantRules := fmt.Sprintf("path %q { capabilities = [\"read\"] }\npath %q { capabilities = [\"read\", \"list\"] }", s.DataPath, s.MetadataPath)
	if canonical(s.Policy.Rules) != canonical(wantRules) {
		return fmt.Errorf("Vault service policy contains unexpected capabilities or paths")
	}
	return nil
}

func validateGenerated(ref SecretRef) error {
	if ref.Mount != "kv" || (!strings.HasPrefix(ref.Path, "platform-cli/services/") && !strings.HasPrefix(ref.Path, "platform-cli/control-plane/")) || strings.Contains(ref.Path, "..") {
		return fmt.Errorf("refusing generated credential access outside platform control-plane paths")
	}
	return nil
}
func (c *SDKClient) PutGeneratedCredential(ctx context.Context, ref SecretRef, values map[string]*secret.Value) error {
	if err := validateGenerated(ref); err != nil {
		return err
	}
	if len(values) == 0 {
		return fmt.Errorf("generated credential has no values")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return err
	}
	data := map[string]any{}
	for k, val := range values {
		if val == nil {
			return fmt.Errorf("generated credential value %q is nil", k)
		}
		b := val.Copy()
		data[k] = string(b)
		wipe(b)
	}
	_, err = v.KVv2(ref.Mount).Put(ctx, ref.Path, data)
	for k := range data {
		data[k] = nil
	}
	if err != nil {
		return safe("write generated Vault credential", err)
	}
	return nil
}
func (c *SDKClient) ReadGeneratedCredential(ctx context.Context, ref SecretRef, key string) (*secret.Value, error) {
	if err := validateGenerated(ref); err != nil {
		return nil, err
	}
	if key == "" {
		return nil, fmt.Errorf("generated credential key is required")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return nil, err
	}
	got, err := v.KVv2(ref.Mount).Get(ctx, ref.Path)
	if err != nil {
		if vaultNotFound(err) {
			return nil, nil
		}
		return nil, safe("read generated Vault credential", err)
	}
	if got == nil || got.Data == nil {
		return nil, nil
	}
	raw, ok := got.Data[key]
	if !ok {
		return nil, nil
	}
	s, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("generated Vault credential field %q is not a string", key)
	}
	return secret.New([]byte(s)), nil
}
func (c *SDKClient) GeneratedCredentialExists(ctx context.Context, ref SecretRef) (bool, error) {
	if err := validateGenerated(ref); err != nil {
		return false, err
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return false, err
	}
	got, err := v.KVv2(ref.Mount).Get(ctx, ref.Path)
	if err != nil {
		if vaultNotFound(err) {
			return false, nil
		}
		return false, safe("read generated Vault credential", err)
	}
	if got == nil || got.Data == nil {
		return false, nil
	}
	if len(ref.Keys) == 0 {
		return len(got.Data) > 0, nil
	}
	for _, k := range ref.Keys {
		if _, ok := got.Data[k]; !ok {
			return false, nil
		}
	}
	return true, nil
}

// EnsurePathMetadata creates or reconciles KV v2 custom metadata without
// creating a secret version or accepting application secret values.
func (c *SDKClient) EnsurePathMetadata(ctx context.Context, mount, path string, metadata map[string]string) (ReconcileResult, error) {
	if mount != "kv" || path != strings.Trim(path, "/") || !strings.HasPrefix(path, "teams/") || strings.Contains(path, "..") || len(strings.Split(path, "/")) < 5 || len(metadata) == 0 {
		return ReconcileResult{}, fmt.Errorf("invalid managed Vault service metadata path")
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return ReconcileResult{}, err
	}
	apiPath := mount + "/metadata/" + path
	existing, err := v.Logical().ReadWithContext(ctx, apiPath)
	if err != nil && !vaultNotFound(err) {
		return ReconcileResult{}, safe("read Vault path metadata", err)
	}
	merged := map[string]any{}
	if existing != nil {
		if current, ok := existing.Data["custom_metadata"].(map[string]any); ok {
			for key, value := range current {
				merged[key] = value
			}
		}
	}
	changed := existing == nil
	for key, value := range metadata {
		if fmt.Sprint(merged[key]) != value {
			changed = true
		}
		merged[key] = value
	}
	if !changed {
		return ReconcileResult{ID: path}, nil
	}
	if _, err := v.Logical().WriteWithContext(ctx, apiPath, map[string]any{"custom_metadata": merged}); err != nil {
		return ReconcileResult{}, safe("write Vault path metadata", err)
	}
	return ReconcileResult{ID: path, Created: existing == nil, Updated: existing != nil}, nil
}

func vaultNotFound(err error) bool {
	if errors.Is(err, vault.ErrSecretNotFound) {
		return true
	}
	var response *vault.ResponseError
	return errors.As(err, &response) && response.StatusCode == http.StatusNotFound
}
func (c *SDKClient) DeleteServiceAccess(ctx context.Context, s ServiceAccessSpec) error {
	if err := validateService(s); err != nil {
		return err
	}
	v, err := c.client(ctx, true)
	if err != nil {
		return err
	}
	if _, err := v.Logical().DeleteWithContext(ctx, "auth/kubernetes/role/"+s.Role.Name); err != nil {
		return safe("delete Vault Kubernetes role", err)
	}
	if err := v.Sys().DeletePolicyWithContext(ctx, s.Policy.Name); err != nil {
		return safe("delete Vault policy", err)
	}
	return nil
}
