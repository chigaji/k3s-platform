package giteaapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"code.gitea.io/sdk/gitea"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

type tokenProvider struct{ value string }

func (p tokenProvider) Token(context.Context) (*secret.Value, error) {
	return secret.New([]byte(p.value)), nil
}

type roundTrip func(*http.Request) (*http.Response, error)
type reader struct{ value *secret.Value }

func (r reader) ReadGeneratedCredential(context.Context, vaultapi.SecretRef, string) (*secret.Value, error) {
	return r.value, nil
}

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestEnsureOrganizationCreatesAfterNotFound(t *testing.T) {
	var calls int
	c, err := New(Config{URL: "https://gitea.test", TokenProvider: tokenProvider{"top-secret"}, HTTPClient: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/version") {
			return response(200, `{"version":"1.22.0"}`), nil
		}
		calls++
		if got := r.Header.Get("Authorization"); !strings.Contains(got, "top-secret") {
			t.Fatalf("missing token")
		}
		if r.Method == http.MethodGet {
			return response(404, `{"message":"secret server body"}`), nil
		}
		return response(201, `{"id":7,"name":"team-a","description":"managed","visibility":"private"}`), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.EnsureOrganization(context.Background(), OrganizationSpec{Name: "team-a", Description: "managed", Visibility: "private"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Created || got.ID != 7 || calls != 2 {
		t.Fatalf("unexpected result: %#v calls=%d", got, calls)
	}
}
func TestWebhookSecretIsDestroyedAfterCreate(t *testing.T) {
	v := secret.New([]byte("hmac-secret"))
	c, _ := New(Config{URL: "https://gitea.test", TokenProvider: tokenProvider{"token"}, SecretReader: reader{v}, HTTPClient: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/version") {
			return response(200, `{"version":"1.22.0"}`), nil
		}
		if r.Method == http.MethodGet {
			return response(200, `[]`), nil
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "hmac-secret") {
			t.Fatal("webhook secret missing")
		}
		return response(201, `{"id":11}`), nil
	})}})
	got, err := c.EnsureWebhook(context.Background(), WebhookSpec{Organization: "a", Repository: "app-b", TargetURL: "https://hooks.test", SecretRef: vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/services/a/b", Keys: []string{"webhook"}}, Events: []string{"push"}, Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Created || !v.Destroyed() {
		t.Fatalf("result=%#v destroyed=%v", got, v.Destroyed())
	}
}
func TestEnsureOrganizationConflictAndSafeError(t *testing.T) {
	c, _ := New(Config{URL: "https://gitea.test", TokenProvider: tokenProvider{"token"}, HTTPClient: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/version") {
			return response(200, `{"version":"1.22.0"}`), nil
		}
		return response(200, `{"id":7,"name":"team-a","description":"foreign","visibility":"public"}`), nil
	})}})
	_, err := c.EnsureOrganization(context.Background(), OrganizationSpec{Name: "team-a", Description: "managed", Visibility: "private"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("wanted conflict, got %v", err)
	}
	c, _ = New(Config{URL: "https://gitea.test", TokenProvider: tokenProvider{"token"}, HTTPClient: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/version") {
			return response(200, `{"version":"1.22.0"}`), nil
		}
		return response(500, `{"token":"leaked-value"}`), nil
	})}})
	_, err = c.EnsureOrganization(context.Background(), OrganizationSpec{Name: "team-a"})
	if err == nil || strings.Contains(err.Error(), "leaked-value") {
		t.Fatalf("unsafe error: %v", err)
	}
}

func TestTeamMatchesPerUnitPermissions(t *testing.T) {
	want := TeamSpec{Name: "developers", Permission: "write", Units: []string{"repo.code"}, CanCreateRepos: false, IncludesAllRepos: false}
	got := &gitea.Team{Permission: gitea.AccessModeNone, Units: []gitea.RepoUnitType{gitea.RepoUnitCode}, UnitsMap: map[string]string{"repo.code": "write"}}
	if !teamMatches(got, want) {
		t.Fatal("equivalent Gitea per-unit permission should match")
	}
	got.UnitsMap["repo.code"] = "read"
	if teamMatches(got, want) {
		t.Fatal("weaker per-unit permission must not match")
	}
}
