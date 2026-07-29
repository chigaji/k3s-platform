package vaultapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
)

type tokens struct{}

func (tokens) Token(context.Context) (*secret.Value, error) {
	return secret.New([]byte("vault-token")), nil
}

type trip func(*http.Request) (*http.Response, error)

func (f trip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func vaultReply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}
func TestGeneratedCredentialPathConfinement(t *testing.T) {
	c, _ := New(Config{Address: "https://vault.test", TokenProvider: tokens{}, HTTPClient: &http.Client{Transport: trip(func(r *http.Request) (*http.Response, error) { t.Fatal("request should not be sent"); return nil, nil })}})
	err := c.PutGeneratedCredential(context.Background(), SecretRef{Mount: "kv", Path: "teams/a/services/b"}, map[string]*secret.Value{"x": secret.New([]byte("y"))})
	if err == nil {
		t.Fatal("wanted path rejection")
	}
}
func TestReadGeneratedCredential(t *testing.T) {
	c, _ := New(Config{Address: "https://vault.test", TokenProvider: tokens{}, HTTPClient: &http.Client{Transport: trip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Vault-Token") != "vault-token" {
			t.Fatal("missing Vault token")
		}
		return vaultReply(200, `{"data":{"data":{"webhook":"hmac-value"},"metadata":{"version":1}}}`), nil
	})}})
	v, err := c.ReadGeneratedCredential(context.Background(), SecretRef{Mount: "kv", Path: "platform-cli/services/a/b"}, "webhook")
	if err != nil {
		t.Fatal(err)
	}
	b := v.Copy()
	defer wipe(b)
	if string(b) != "hmac-value" {
		t.Fatalf("unexpected value")
	}
}

func TestGeneratedCredentialMissingIsNotAnAPIError(t *testing.T) {
	c, _ := New(Config{Address: "https://vault.test", TokenProvider: tokens{}, HTTPClient: &http.Client{Transport: trip(func(r *http.Request) (*http.Response, error) {
		response := vaultReply(http.StatusNotFound, `{"errors":[]}`)
		response.Request = r
		return response, nil
	})}})
	exists, err := c.GeneratedCredentialExists(context.Background(), SecretRef{Mount: "kv", Path: "platform-cli/services/a/b/harbor", Keys: []string{"username", "password"}})
	if err != nil || exists {
		t.Fatalf("exists=%v err=%v", exists, err)
	}
}
func TestEnsureServiceAccessRejectsIdentityMismatch(t *testing.T) {
	c, _ := New(Config{Address: "https://vault.test", TokenProvider: tokens{}, HTTPClient: &http.Client{}})
	s := ServiceAccessSpec{Team: "a", Service: "b", DataPath: "kv/data/teams/a/services/b/*", MetadataPath: "kv/metadata/teams/a/services/b/*", Policy: PolicySpec{Name: "wrong", Rules: "path x {}"}, Role: KubernetesRoleSpec{Name: "wrong", ServiceAccountNames: []string{"external-secrets"}, Namespaces: []string{"a-b"}, Audience: "vault", Policies: []string{"wrong"}, TokenTTL: time.Minute, TokenMaxTTL: time.Minute}}
	if _, err := c.EnsureServiceAccess(context.Background(), s); err == nil {
		t.Fatal("wanted identity rejection")
	}
}
func TestVaultErrorSuppressesResponseBody(t *testing.T) {
	c, _ := New(Config{Address: "https://vault.test", TokenProvider: tokens{}, HTTPClient: &http.Client{Transport: trip(func(r *http.Request) (*http.Response, error) {
		resp := vaultReply(500, `{"errors":["token leaked-value"]}`)
		resp.Request = r
		return resp, nil
	})}})
	_, err := c.EnsurePolicy(context.Background(), PolicySpec{Name: "p", Rules: "path x {}"})
	if err == nil || strings.Contains(err.Error(), "leaked-value") {
		t.Fatalf("unsafe error: %v", err)
	}
}
func TestDeleteServiceAccessPreservesData(t *testing.T) {
	var paths []string
	c, _ := New(Config{Address: "https://vault.test", TokenProvider: tokens{}, HTTPClient: &http.Client{Transport: trip(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		return vaultReply(204, ``), nil
	})}})
	name := "svc-a-b-eso"
	rules := `path "kv/data/teams/a/services/b/*" { capabilities = ["read"] }
path "kv/metadata/teams/a/services/b/*" { capabilities = ["read", "list"] }`
	s := ServiceAccessSpec{Team: "a", Service: "b", DataPath: "kv/data/teams/a/services/b/*", MetadataPath: "kv/metadata/teams/a/services/b/*", Policy: PolicySpec{Name: name, Rules: rules}, Role: KubernetesRoleSpec{Name: name, ServiceAccountNames: []string{"external-secrets"}, Namespaces: []string{"a-b"}, Audience: "vault", Policies: []string{name}, TokenTTL: time.Minute, TokenMaxTTL: time.Minute}}
	if err := c.DeleteServiceAccess(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if strings.Contains(p, "/kv/") {
			t.Fatalf("data path touched: %v", paths)
		}
	}
	if len(paths) != 2 {
		t.Fatalf("unexpected calls: %v", paths)
	}
}

func TestEnsurePathMetadataCreatesWithoutSecretDataAndIsIdempotent(t *testing.T) {
	calls := 0
	c, _ := New(Config{Address: "https://vault.test", TokenProvider: tokens{}, HTTPClient: &http.Client{Transport: trip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/v1/kv/metadata/teams/payments/services/ledger/database" {
			t.Fatalf("unexpected Vault path %q", r.URL.Path)
		}
		switch calls {
		case 1:
			if r.Method != http.MethodGet {
				t.Fatalf("first method = %s", r.Method)
			}
			response := vaultReply(http.StatusNotFound, `{"errors":[]}`)
			response.Request = r
			return response, nil
		case 2:
			if r.Method != http.MethodPut {
				t.Fatalf("second method = %s", r.Method)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if _, exists := body["data"]; exists {
				t.Fatalf("metadata write included secret data: %#v", body)
			}
			if _, exists := body["custom_metadata"]; !exists {
				t.Fatalf("metadata write = %#v", body)
			}
			return vaultReply(http.StatusNoContent, ``), nil
		case 3:
			return vaultReply(http.StatusOK, `{"data":{"custom_metadata":{"managed-by":"platform-cli","team":"payments","service":"ledger","relative-path":"database"}}}`), nil
		default:
			t.Fatalf("unexpected additional request %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})}})
	metadata := map[string]string{"managed-by": "platform-cli", "team": "payments", "service": "ledger", "relative-path": "database"}
	created, err := c.EnsurePathMetadata(context.Background(), "kv", "teams/payments/services/ledger/database", metadata)
	if err != nil {
		t.Fatal(err)
	}
	if !created.Created || created.Updated {
		t.Fatalf("create result = %#v", created)
	}
	unchanged, err := c.EnsurePathMetadata(context.Background(), "kv", "teams/payments/services/ledger/database", metadata)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Created || unchanged.Updated || calls != 3 {
		t.Fatalf("idempotent result = %#v, calls = %d", unchanged, calls)
	}
}
