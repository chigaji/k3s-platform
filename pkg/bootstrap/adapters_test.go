package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

func TestVaultAdapterInitAndGeneratedCredentialStore(t *testing.T) {
	var mu sync.Mutex
	stored := map[string]string{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/sys/seal-status":
			writeJSON(t, w, map[string]any{"initialized": false, "sealed": true, "t": 3, "n": 5, "cluster_id": "cluster"})
		case r.URL.Path == "/v1/sys/init" && r.Method == http.MethodPut:
			writeJSON(t, w, map[string]any{"keys_base64": []string{"share1", "share2", "share3", "share4", "share5"}, "root_token": "root"})
		case r.URL.Path == "/v1/sys/mounts" && r.Method == http.MethodGet:
			writeJSON(t, w, map[string]any{"kv/": map[string]any{"type": "kv", "options": map[string]string{"version": "2"}}})
		case r.URL.Path == "/v1/sys/auth" && r.Method == http.MethodGet:
			writeJSON(t, w, map[string]any{"kubernetes/": map[string]any{"type": "kubernetes"}, "approle/": map[string]any{"type": "approle"}})
		case r.URL.Path == "/v1/auth/kubernetes/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
			writeJSON(t, w, map[string]any{})
		case r.URL.Path == "/v1/sys/policies/acl/platform-cli-operator" && r.Method == http.MethodPut:
			writeJSON(t, w, map[string]any{})
		case r.URL.Path == "/v1/auth/approle/role/platform-cli-operator" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
			writeJSON(t, w, map[string]any{})
		case r.URL.Path == "/v1/kv/data/platform-cli/control-plane/gitea" && r.Method == http.MethodPut:
			if r.Header.Get("X-Vault-Token") != "root" {
				t.Errorf("missing Vault token")
			}
			var body struct {
				Data map[string]string `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode write: %v", err)
			}
			mu.Lock()
			stored = body.Data
			mu.Unlock()
			writeJSON(t, w, map[string]any{})
		case r.URL.Path == "/v1/kv/data/platform-cli/control-plane/gitea" && r.Method == http.MethodGet:
			mu.Lock()
			data := stored
			mu.Unlock()
			writeJSON(t, w, map[string]any{"data": map[string]any{"data": data, "metadata": map[string]any{}}})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})

	adapter, err := NewVaultAdapter(VaultAdapterConfig{Addresses: []string{"http://vault.test"}, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatalf("NewVaultAdapter(): %v", err)
	}
	adapter.httpClient = newHandlerClient(handler)
	material, metadata, err := adapter.Init(context.Background(), VaultInitOptions{KeyShares: 5, KeyThreshold: 3})
	if err != nil {
		t.Fatalf("Init(): %v", err)
	}
	defer material.Destroy()
	if len(material.Shares) != 5 || metadata.KeyThreshold != 3 {
		t.Fatalf("material/metadata = %d %#v", len(material.Shares), metadata)
	}
	root := secret.New([]byte("root"))
	defer root.Destroy()
	if err := adapter.Configure(context.Background(), root); err != nil {
		t.Fatalf("Configure(): %v", err)
	}
	ref := vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/control-plane/gitea"}
	username, token := secret.New([]byte("bot")), secret.New([]byte("token"))
	defer username.Destroy()
	defer token.Destroy()
	if err := adapter.Write(context.Background(), root, ref, map[string]*secret.Value{"username": username, "token": token}); err != nil {
		t.Fatalf("Write(): %v", err)
	}
	values, exists, err := adapter.Read(context.Background(), root, ref)
	if err != nil || !exists {
		t.Fatalf("Read(): exists=%v err=%v", exists, err)
	}
	defer destroyValues(values)
	if got := string(values["token"].Copy()); got != "token" {
		t.Fatalf("stored token = %q", got)
	}
}

func TestGiteaAdapterMintsScopedNonAdminToken(t *testing.T) {
	createdScopes := map[string][]string{}
	var editLoginName string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/version":
			writeJSON(t, w, map[string]string{"version": "1.25.0"})
		case r.URL.Path == "/api/v1/admin/users" && r.Method == http.MethodGet:
			writeJSON(t, w, []any{})
		case r.URL.Path == "/api/v1/admin/users" && r.Method == http.MethodPost:
			writeJSON(t, w, giteaUserResponse())
		case r.URL.Path == "/api/v1/admin/users/platform-cli-bot" && r.Method == http.MethodPatch:
			var body struct {
				LoginName string `json:"login_name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode user edit: %v", err)
			}
			editLoginName = body.LoginName
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/users/platform-cli-bot/tokens" && r.Method == http.MethodGet:
			writeJSON(t, w, []any{})
		case r.URL.Path == "/api/v1/users/platform-cli-bot/tokens" && r.Method == http.MethodPost:
			var body struct {
				Name   string   `json:"name"`
				Scopes []string `json:"scopes"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode scopes: %v", err)
			}
			createdScopes[body.Name] = body.Scopes
			writeJSON(t, w, map[string]any{"id": len(createdScopes), "name": body.Name, "sha1": body.Name + "-token", "scopes": body.Scopes})
		case r.URL.Path == "/api/v1/user":
			writeJSON(t, w, giteaUserResponse())
		default:
			t.Logf("unexpected Gitea request: %s %s", r.Method, r.URL.String())
			http.Error(w, fmt.Sprintf("unexpected %s %s", r.Method, r.URL.Path), http.StatusNotFound)
		}
	})

	adapter, err := NewGiteaBootstrapAdapter(GiteaBootstrapConfig{URL: "http://gitea.test", AllowInsecureHTTP: true})
	if err != nil {
		t.Fatalf("NewGiteaBootstrapAdapter(): %v", err)
	}
	adapter.http = newHandlerClient(handler)
	admin := secret.New([]byte("admin-token"))
	defer admin.Destroy()
	credential, err := adapter.MintOrRecover(context.Background(), admin)
	if err != nil {
		t.Fatalf("MintOrRecover(): %v", err)
	}
	defer credential.Destroy()
	if strings.Join(createdScopes[giteaTokenName], ",") != "write:organization,write:repository,read:user" ||
		strings.Join(createdScopes[giteaReadTokenName], ",") != "read:repository,read:user" ||
		strings.Join(createdScopes[giteaWriteTokenName], ",") != "write:repository,read:user" {
		t.Fatalf("scopes = %#v", createdScopes)
	}
	if credential.VaultFields["readToken"] == nil || credential.VaultFields["writeToken"] == nil {
		t.Fatal("scoped workload tokens were not returned for Vault storage")
	}
	if editLoginName != giteaBotUsername {
		t.Fatalf("edit login_name = %q", editLoginName)
	}
	if err := adapter.Validate(context.Background(), credential.Username, credential.Secret); err != nil {
		t.Fatalf("Validate(): %v", err)
	}
}

func TestHarborAdapterCreatesAndValidatesScopedRobot(t *testing.T) {
	created := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v2.0/systeminfo" && r.Method == http.MethodGet:
			writeJSON(t, w, map[string]string{"harbor_version": "v2.12.0"})
		case r.URL.Path == "/api/v2.0/robots" && r.Method == http.MethodGet:
			if created {
				writeJSON(t, w, []harborRobot{{ID: 9, Name: "robot$platform-cli", Level: "system", Permissions: platformRobotPermissions}})
			} else {
				writeJSON(t, w, []any{})
			}
		case r.URL.Path == "/api/v2.0/robots" && r.Method == http.MethodPost:
			var body harborRobot
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode Harbor robot: %v", err)
			}
			if len(body.Permissions) != 1 || len(body.Permissions[0].Access) != 5 {
				t.Errorf("permissions = %#v", body.Permissions)
			}
			created = true
			w.WriteHeader(http.StatusCreated)
			writeJSON(t, w, harborRobotCreated{ID: 9, Name: "robot$platform-cli", Secret: "robot-secret", ExpiresAt: 2_000_000_000})
		default:
			http.Error(w, "unexpected request", http.StatusNotFound)
		}
	})

	adapter, err := NewHarborBootstrapAdapter(HarborBootstrapConfig{URL: "http://harbor.test", AllowInsecureHTTP: true})
	if err != nil {
		t.Fatalf("NewHarborBootstrapAdapter(): %v", err)
	}
	adapter.http = newHandlerClient(handler)
	admin := secret.New([]byte("admin-password"))
	defer admin.Destroy()
	credential, err := adapter.MintOrRecover(context.Background(), admin)
	if err != nil {
		t.Fatalf("MintOrRecover(): %v", err)
	}
	defer credential.Destroy()
	if err := adapter.Validate(context.Background(), credential.Username, credential.Secret); err != nil {
		t.Fatalf("Validate(): %v", err)
	}
}

func TestVaultAdapterSuppressesResponseBodyFromErrors(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "root-token-must-not-escape", http.StatusInternalServerError)
	})
	adapter, err := NewVaultAdapter(VaultAdapterConfig{Addresses: []string{"http://vault.test"}, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatalf("NewVaultAdapter(): %v", err)
	}
	adapter.httpClient = newHandlerClient(handler)
	_, err = adapter.Health(context.Background())
	if err == nil {
		t.Fatal("Health() unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), "root-token-must-not-escape") {
		t.Fatalf("Health() error leaked response body: %v", err)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

func giteaUserResponse() map[string]any {
	return map[string]any{"id": 1, "login": "platform-cli-bot", "login_name": "platform-cli-bot", "email": "platform-cli-bot@localhost.invalid", "is_admin": false, "active": true, "restricted": true}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func newHandlerClient(handler http.Handler) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		response := recorder.Result()
		response.Request = request
		return response, nil
	})}
}
