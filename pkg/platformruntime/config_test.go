package platformruntime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadConfigDurationsAndDefaults(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "platform.yaml")
	if err := os.WriteFile(filepath.Join(directory, "platform-ca.crt"), []byte("test CA bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`onboarding:
  giteaURL: https://gitea.example.com
  giteaWorkloadURL: https://gitea.gitea.svc:3000
  harborURL: https://harbor.example.com
  harborRegistryHost: registry.example.com
  vaultAddress: https://vault.example.com
  vaultWorkloadAddress: https://vault-active.vault.svc:8200
  workloadCACert: ./platform-ca.crt
  webhookHost: hooks.example.com
  webhookTLSSecret: hooks-tls
  vaultTokenTTL: 45m
  vaultTokenMaxTTL: 3h
`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.tokenTTL != 45*time.Minute || c.tokenMaxTTL != 3*time.Hour {
		t.Fatalf("durations=%s/%s", c.tokenTTL, c.tokenMaxTTL)
	}
	if c.HarborStorageBytes != 10<<30 || c.HarborRetentionDays != 30 || c.ArgoCDNamespace != "argocd" {
		t.Fatalf("defaults=%#v", c)
	}
	if c.registryHost() != "registry.example.com" || c.GiteaWorkloadURL != "https://gitea.gitea.svc:3000" || c.VaultWorkloadAddress != "https://vault-active.vault.svc:8200" || c.workloadCABundle != "test CA bundle" {
		t.Fatalf("production endpoint/CA config=%#v", c)
	}
}

func TestEnvVaultTokenUsesAppRoleAndCachesLease(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	t.Setenv("VAULT_ROLE_ID", "role-id")
	t.Setenv("VAULT_SECRET_ID", "secret-id")
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/auth/approle/login" || body["role_id"] != "role-id" || body["secret_id"] != "secret-id" {
			t.Errorf("invalid AppRole login request: %s %s %#v", r.Method, r.URL.Path, body)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"auth":{"client_token":"operator-token","lease_duration":3600}}`)), Header: make(http.Header)}, nil
	})}
	provider := &envVaultToken{address: "https://vault.example.com", http: client}
	for range 2 {
		token, err := provider.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got := string(token.Copy()); got != "operator-token" {
			t.Fatalf("token = %q", got)
		}
		token.Destroy()
	}
	if calls != 1 {
		t.Fatalf("AppRole login calls = %d, want 1", calls)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestLoadConfigRejectsUnknownField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "platform.yaml")
	if err := os.WriteFile(path, []byte("onboarding:\n  typo: value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("unknown configuration field should fail")
	}
}
