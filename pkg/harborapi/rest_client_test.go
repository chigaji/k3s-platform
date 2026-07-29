package harborapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/chigaji/platform-cli/internal/secret"
)

type provider struct{}

func (provider) Credential(context.Context) (Credential, error) {
	return Credential{Username: "robot$platform-cli", Secret: secret.New([]byte("admin-secret"))}, nil
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}
func TestEnsureProjectRejectsForeignConfiguration(t *testing.T) {
	c, _ := New(Config{URL: "https://harbor.test", CredentialProvider: provider{}, HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		return reply(200, `[{"project_id":3,"name":"a-b","metadata":{"public":"true","auto_scan":"false","platform_cli_marker":"other"}}]`), nil
	})}})
	_, err := c.EnsureProject(context.Background(), ProjectSpec{Name: "a-b", Public: false, ScanOnPush: true, Marker: "cluster/team/service"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("wanted conflict, got %v", err)
	}
}
func TestEnsureProjectCreatesQuotaAndRetention(t *testing.T) {
	var calls []string
	c, _ := New(Config{URL: "https://harbor.test", CredentialProvider: provider{}, HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch len(calls) {
		case 1:
			return reply(200, `[]`), nil
		case 2:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["project_name"] != "a-b" || body["storage_limit"] != float64(1024) {
				t.Fatalf("unexpected project body: %#v", body)
			}
			return reply(201, ``), nil
		case 3:
			return reply(200, `[{"project_id":3,"name":"a-b","metadata":{"public":"false","auto_scan":"true"}}]`), nil
		case 4:
			return reply(200, `{"quota":{"hard":{"storage":1024}}}`), nil
		case 5:
			return reply(201, ``), nil
		default:
			t.Fatalf("unexpected request %s", r.URL)
			return nil, nil
		}
	})}})
	got, err := c.EnsureProject(context.Background(), ProjectSpec{Name: "a-b", StorageLimit: 1024, ScanOnPush: true, RetentionDays: 30, Marker: "state-only"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Created || got.ID != 3 || len(calls) != 5 {
		t.Fatalf("unexpected result %#v calls=%v", got, calls)
	}
}
func TestHarborErrorsSuppressBodies(t *testing.T) {
	c, _ := New(Config{URL: "https://harbor.test", CredentialProvider: provider{}, HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) { return reply(500, `{"password":"leaked"}`), nil })}})
	_, err := c.EnsureProject(context.Background(), ProjectSpec{Name: "a-b"})
	if err == nil || strings.Contains(err.Error(), "leaked") {
		t.Fatalf("unsafe error: %v", err)
	}
}
func TestRobotExtraPermissionIsConflict(t *testing.T) {
	body := `[{"id":9,"name":"robot$tekton-a-b","description":"managed","level":"project","permissions":[{"kind":"project","namespace":"a-b","access":[{"resource":"repository","action":"pull"},{"resource":"repository","action":"delete"}]}]}]`
	c, _ := New(Config{URL: "https://harbor.test", CredentialProvider: provider{}, HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v2.0/projects" {
			return reply(200, `[{"project_id":3,"name":"a-b","metadata":{}}]`), nil
		}
		if got := r.URL.Query().Get("q"); got != "Level=project,ProjectID=3" {
			t.Fatalf("robot query = %q", got)
		}
		return reply(200, body), nil
	})}})
	_, err := c.EnsureRobot(context.Background(), RobotSpec{Name: "tekton-a-b", Description: "managed", Level: "project", Permissions: []Permission{{Namespace: "a-b", Resource: "repository", Action: "pull"}}})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("wanted conflict, got %v", err)
	}
}

func TestProjectRobotCredentialValidatesAgainstItsProject(t *testing.T) {
	c, _ := New(Config{URL: "https://harbor.test", CredentialProvider: provider{}, HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v2.0/projects" || r.URL.Query().Get("name") != "a-b" {
			t.Fatalf("unexpected validation request %s", r.URL)
		}
		return reply(200, `[{"project_id":3,"name":"a-b"}]`), nil
	})}})
	credential := secret.New([]byte("robot-password"))
	defer credential.Destroy()
	if err := c.RobotCredentialValid(context.Background(), "robot$a-b+tekton-a-b", credential); err != nil {
		t.Fatal(err)
	}
}
