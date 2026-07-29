package harborapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/internal/httpclient"
	"github.com/chigaji/platform-cli/internal/secret"
)

type RESTClient struct {
	config Config
	http   *http.Client
	base   string
}
type project struct {
	ID       int64             `json:"project_id"`
	Name     string            `json:"name"`
	Metadata map[string]string `json:"metadata"`
}
type projectSummary struct {
	Quota struct {
		Hard map[string]int64 `json:"hard"`
	} `json:"quota"`
}
type access struct {
	Resource string `json:"resource"`
	Action   string `json:"action"`
	Effect   string `json:"effect,omitempty"`
}
type robotPermission struct {
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace"`
	Access    []access `json:"access"`
}
type robot struct {
	ID          int64             `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Level       string            `json:"level"`
	Duration    int64             `json:"duration"`
	Disable     bool              `json:"disable"`
	ExpiresAt   int64             `json:"expires_at"`
	Permissions []robotPermission `json:"permissions"`
	Secret      string            `json:"secret,omitempty"`
}
type auth struct {
	user     string
	password []byte
}

func (c *RESTClient) InspectProject(ctx context.Context, s ProjectSpec) (Inspection, error) {
	if strings.TrimSpace(s.Name) == "" {
		return Inspection{}, fmt.Errorf("Harbor project name is required")
	}
	a, err := c.credentials(ctx)
	if err != nil {
		return Inspection{}, err
	}
	defer a.destroy()
	p, err := c.findProject(ctx, a, s.Name)
	if err != nil {
		return Inspection{}, err
	}
	if p == nil {
		return Inspection{Complete: false}, nil
	}
	if p.Metadata["public"] != strconv.FormatBool(s.Public) || p.Metadata["auto_scan"] != strconv.FormatBool(s.ScanOnPush) {
		return Inspection{Exists: true, Conflict: true, Reason: "project privacy or scan-on-push differs"}, nil
	}
	if s.StorageLimit > 0 {
		var summary projectSummary
		if _, _, err := c.request(ctx, a, http.MethodGet, "/api/v2.0/projects/"+url.PathEscape(s.Name)+"/summary", nil, &summary, http.StatusOK); err != nil {
			return Inspection{}, err
		}
		if summary.Quota.Hard["storage"] != s.StorageLimit {
			return Inspection{Exists: true, Conflict: true, Reason: "project storage quota differs"}, nil
		}
	}
	if s.RetentionDays > 0 {
		ok, conflict, err := c.inspectRetention(ctx, a, *p, s.RetentionDays)
		if err != nil {
			return Inspection{}, err
		}
		if conflict {
			return Inspection{Exists: true, Conflict: true, Reason: "project retention policy differs"}, nil
		}
		if !ok {
			return Inspection{Exists: true, Complete: false}, nil
		}
	}
	return Inspection{Exists: true, Complete: true, Resource: Resource{ID: p.ID, Name: p.Name}}, nil
}

func (c *RESTClient) findProject(ctx context.Context, a auth, name string) (*project, error) {
	for page := 1; page <= 100; page++ {
		var projects []project
		path := "/api/v2.0/projects?name=" + url.QueryEscape(name) + "&page=" + strconv.Itoa(page) + "&page_size=100"
		if _, _, err := c.request(ctx, a, http.MethodGet, path, nil, &projects, http.StatusOK); err != nil {
			return nil, err
		}
		for i := range projects {
			if projects[i].Name == name {
				return &projects[i], nil
			}
		}
		if len(projects) < 100 {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("Harbor project listing exceeded safety limit")
}
func (c *RESTClient) inspectRetention(ctx context.Context, a auth, p project, days int) (bool, bool, error) {
	id := p.Metadata["retention_id"]
	if id == "" {
		return false, false, nil
	}
	var existing struct {
		Algorithm string `json:"algorithm"`
		Scope     struct {
			Level string `json:"level"`
			Ref   int64  `json:"ref"`
		} `json:"scope"`
		Rules []struct {
			Disabled bool           `json:"disabled"`
			Action   string         `json:"action"`
			Template string         `json:"template"`
			Params   map[string]any `json:"params"`
		} `json:"rules"`
	}
	if _, _, err := c.request(ctx, a, http.MethodGet, "/api/v2.0/retentions/"+url.PathEscape(id), nil, &existing, http.StatusOK); err != nil {
		return false, false, err
	}
	match := existing.Algorithm == "or" && existing.Scope.Level == "project" && existing.Scope.Ref == p.ID && len(existing.Rules) == 1 && !existing.Rules[0].Disabled && existing.Rules[0].Action == "retain" && existing.Rules[0].Template == "nDaysSinceLastPull" && fmt.Sprint(existing.Rules[0].Params["nDaysSinceLastPull"]) == strconv.Itoa(days)
	return match, !match, nil
}
func (c *RESTClient) InspectRobot(ctx context.Context, s RobotSpec) (Inspection, error) {
	a, err := c.credentials(ctx)
	if err != nil {
		return Inspection{}, err
	}
	defer a.destroy()
	r, err := c.findRobotForSpec(ctx, a, s)
	if err != nil {
		return Inspection{}, err
	}
	if r == nil {
		return Inspection{Complete: false}, nil
	}
	if !robotMatches(r, s) {
		return Inspection{Exists: true, Conflict: true, Reason: "robot permissions or identity differ"}, nil
	}
	return Inspection{Exists: true, Complete: true, Resource: Resource{ID: r.ID, Name: r.Name}}, nil
}

func New(config Config) (*RESTClient, error) {
	if config.CredentialProvider == nil {
		return nil, fmt.Errorf("Harbor credential provider is required")
	}
	if config.Timeout <= 0 {
		config.Timeout = 30 * time.Second
	}
	h := config.HTTPClient
	if h == nil {
		var err error
		h, err = httpclient.New(config.URL, config.CACert, config.Timeout, config.AllowInsecureHTTP)
		if err != nil {
			return nil, err
		}
	}
	h = httpclient.WithReadRetries(h)
	return &RESTClient{config: config, http: h, base: strings.TrimSuffix(config.URL, "/")}, nil
}
func (c *RESTClient) credentials(ctx context.Context) (auth, error) {
	v, err := c.config.CredentialProvider.Credential(ctx)
	if err != nil {
		return auth{}, fmt.Errorf("obtain Harbor credential")
	}
	if v.Secret == nil || v.Username == "" {
		return auth{}, fmt.Errorf("Harbor credential provider returned an incomplete credential")
	}
	b := v.Secret.Copy()
	v.Secret.Destroy()
	return auth{v.Username, b}, nil
}
func (a *auth) destroy() {
	for i := range a.password {
		a.password[i] = 0
	}
	a.password = nil
}

func (c *RESTClient) request(ctx context.Context, a auth, method, path string, in, out any, want ...int) (int, http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, nil, fmt.Errorf("encode Harbor request")
		}
		body = bytes.NewReader(b)
	}
	endpoint := c.base + path
	r, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, nil, fmt.Errorf("construct Harbor request")
	}
	r.Header.Set("Accept", "application/json")
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	r.SetBasicAuth(a.user, string(a.password))
	resp, err := c.http.Do(r)
	if err != nil {
		return 0, nil, fmt.Errorf("Harbor API request failed")
	}
	defer resp.Body.Close()
	ok := false
	for _, s := range want {
		if resp.StatusCode == s {
			ok = true
		}
	}
	if !ok {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, resp.Header, fmt.Errorf("Harbor API returned HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return resp.StatusCode, resp.Header, fmt.Errorf("decode Harbor API response")
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	}
	return resp.StatusCode, resp.Header, nil
}

func (c *RESTClient) EnsureProject(ctx context.Context, s ProjectSpec) (Resource, error) {
	if strings.TrimSpace(s.Name) == "" || s.StorageLimit < 0 || s.RetentionDays < 0 {
		return Resource{}, fmt.Errorf("invalid Harbor project specification")
	}
	a, err := c.credentials(ctx)
	if err != nil {
		return Resource{}, err
	}
	defer a.destroy()
	p, err := c.findProject(ctx, a, s.Name)
	if err != nil {
		return Resource{}, err
	}
	created := false
	if p == nil {
		payload := map[string]any{"project_name": s.Name, "metadata": map[string]string{"public": strconv.FormatBool(s.Public), "auto_scan": strconv.FormatBool(s.ScanOnPush)}, "storage_limit": s.StorageLimit}
		_, _, err = c.request(ctx, a, http.MethodPost, "/api/v2.0/projects", payload, nil, http.StatusCreated)
		if err != nil {
			return Resource{}, err
		}
		p, err = c.findProject(ctx, a, s.Name)
		if err != nil {
			return Resource{}, err
		}
		if p == nil {
			return Resource{}, fmt.Errorf("Harbor project was not visible after creation")
		}
		created = true
	} else if p.Metadata["public"] != strconv.FormatBool(s.Public) || p.Metadata["auto_scan"] != strconv.FormatBool(s.ScanOnPush) {
		return Resource{}, fmt.Errorf("%w: project %q", ErrConflict, s.Name)
	}
	if s.StorageLimit > 0 {
		var summary projectSummary
		if _, _, err := c.request(ctx, a, http.MethodGet, "/api/v2.0/projects/"+url.PathEscape(s.Name)+"/summary", nil, &summary, http.StatusOK); err != nil {
			return Resource{}, err
		}
		if summary.Quota.Hard["storage"] != s.StorageLimit {
			return Resource{}, fmt.Errorf("%w: project %q storage quota", ErrConflict, s.Name)
		}
	}
	if err := c.ensureRetention(ctx, a, *p, s.RetentionDays); err != nil {
		return Resource{}, err
	}
	return Resource{ID: p.ID, Name: p.Name, Created: created}, nil
}

func (c *RESTClient) ensureRetention(ctx context.Context, a auth, p project, days int) error {
	if days == 0 {
		return nil
	}
	desired := retentionPolicy(p.ID, days)
	id := p.Metadata["retention_id"]
	if id == "" {
		_, _, err := c.request(ctx, a, http.MethodPost, "/api/v2.0/retentions", desired, nil, http.StatusCreated)
		return err
	}
	var existing struct {
		Algorithm string `json:"algorithm"`
		Scope     struct {
			Level string `json:"level"`
			Ref   int64  `json:"ref"`
		} `json:"scope"`
		Rules []struct {
			Disabled         bool `json:"disabled"`
			Action, Template string
			Params           map[string]any `json:"params"`
		} `json:"rules"`
	}
	_, _, err := c.request(ctx, a, http.MethodGet, "/api/v2.0/retentions/"+url.PathEscape(id), nil, &existing, http.StatusOK)
	if err != nil {
		return err
	}
	if existing.Algorithm != "or" || existing.Scope.Level != "project" || existing.Scope.Ref != p.ID || len(existing.Rules) != 1 || existing.Rules[0].Disabled || existing.Rules[0].Action != "retain" || existing.Rules[0].Template != "nDaysSinceLastPull" || fmt.Sprint(existing.Rules[0].Params["nDaysSinceLastPull"]) != strconv.Itoa(days) {
		return fmt.Errorf("%w: retention policy for project %q", ErrConflict, p.Name)
	}
	return nil
}
func retentionPolicy(projectID int64, days int) map[string]any {
	return map[string]any{"algorithm": "or", "trigger": map[string]any{"kind": "Schedule", "settings": map[string]any{"cron": "0 0 0 * * *"}}, "scope": map[string]any{"level": "project", "ref": projectID}, "rules": []any{map[string]any{"id": 1, "priority": 1, "disabled": false, "action": "retain", "template": "nDaysSinceLastPull", "params": map[string]any{"nDaysSinceLastPull": days}, "tag_selectors": []any{map[string]any{"kind": "doublestar", "decoration": "matches", "pattern": "**"}}, "scope_selectors": map[string]any{"repository": []any{map[string]any{"kind": "doublestar", "decoration": "repoMatches", "pattern": "**"}}}}}}
}

func permissions(s RobotSpec) []robotPermission {
	by := map[string][]access{}
	for _, p := range s.Permissions {
		k := p.Namespace
		by[k] = append(by[k], access{Resource: p.Resource, Action: p.Action})
	}
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]robotPermission, 0, len(keys))
	for _, k := range keys {
		sort.Slice(by[k], func(i, j int) bool {
			return by[k][i].Resource+"/"+by[k][i].Action < by[k][j].Resource+"/"+by[k][j].Action
		})
		out = append(out, robotPermission{Kind: s.Level, Namespace: k, Access: by[k]})
	}
	return out
}
func robotName(n string) string {
	if i := strings.LastIndex(n, "$"); i >= 0 {
		n = n[i+1:]
	}
	if i := strings.LastIndex(n, "+"); i >= 0 {
		n = n[i+1:]
	}
	return n
}
func (c *RESTClient) findRobotForSpec(ctx context.Context, a auth, s RobotSpec) (*robot, error) {
	query := "Level=system"
	if s.Level == "project" {
		if len(s.Permissions) == 0 || s.Permissions[0].Namespace == "" {
			return nil, fmt.Errorf("project robot namespace is required")
		}
		project, err := c.findProject(ctx, a, s.Permissions[0].Namespace)
		if err != nil {
			return nil, err
		}
		if project == nil {
			return nil, nil
		}
		query = "Level=project,ProjectID=" + strconv.FormatInt(project.ID, 10)
	}
	for page := 1; page <= 100; page++ {
		var robots []robot
		path := "/api/v2.0/robots?q=" + url.QueryEscape(query) + "&page=" + strconv.Itoa(page) + "&page_size=100"
		if _, _, err := c.request(ctx, a, http.MethodGet, path, nil, &robots, http.StatusOK); err != nil {
			return nil, err
		}
		for i := range robots {
			if robotName(robots[i].Name) == robotName(s.Name) {
				return &robots[i], nil
			}
		}
		if len(robots) < 100 {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("Harbor robot listing exceeded safety limit")
}
func (c *RESTClient) findRobot(ctx context.Context, a auth, name string) (*robot, error) {
	for page := 1; page <= 100; page++ {
		var rs []robot
		_, _, err := c.request(ctx, a, http.MethodGet, "/api/v2.0/robots?page="+strconv.Itoa(page)+"&page_size=100", nil, &rs, http.StatusOK)
		if err != nil {
			return nil, err
		}
		for i := range rs {
			if robotName(rs[i].Name) == robotName(name) {
				return &rs[i], nil
			}
		}
		if len(rs) < 100 {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("Harbor robot listing exceeded safety limit")
}
func robotMatches(r *robot, s RobotSpec) bool {
	if r.Description != s.Description || r.Level != s.Level || r.Disable {
		return false
	}
	return permissionKeys(r.Permissions) == permissionKeys(permissions(s))
}
func permissionKeys(ps []robotPermission) string {
	var v []string
	for _, p := range ps {
		for _, a := range p.Access {
			v = append(v, p.Kind+"|"+p.Namespace+"|"+a.Resource+"|"+a.Action)
		}
	}
	sort.Strings(v)
	return strings.Join(v, "\n")
}
func (c *RESTClient) EnsureRobot(ctx context.Context, s RobotSpec) (Resource, error) {
	a, err := c.credentials(ctx)
	if err != nil {
		return Resource{}, err
	}
	defer a.destroy()
	r, err := c.findRobotForSpec(ctx, a, s)
	if err != nil {
		return Resource{}, err
	}
	if r != nil {
		if !robotMatches(r, s) {
			return Resource{}, fmt.Errorf("%w: robot %q", ErrConflict, s.Name)
		}
		return Resource{ID: r.ID, Name: r.Name}, nil
	}
	payload := robot{Name: s.Name, Description: s.Description, Level: s.Level, Duration: int64(s.ExpiresIn / (24 * time.Hour)), Permissions: permissions(s)}
	var made robot
	_, _, err = c.request(ctx, a, http.MethodPost, "/api/v2.0/robots", payload, &made, http.StatusCreated)
	if err != nil {
		return Resource{}, err
	}
	return Resource{ID: made.ID, Name: made.Name, Created: true}, nil
}
func (c *RESTClient) CreateOrRefreshRobotCredential(ctx context.Context, s RobotSpec) (RobotCredential, error) {
	a, err := c.credentials(ctx)
	if err != nil {
		return RobotCredential{}, err
	}
	defer a.destroy()
	r, err := c.findRobotForSpec(ctx, a, s)
	if err != nil {
		return RobotCredential{}, err
	}
	created := false
	if r == nil {
		payload := robot{Name: s.Name, Description: s.Description, Level: s.Level, Duration: int64(s.ExpiresIn / (24 * time.Hour)), Permissions: permissions(s)}
		r = &robot{}
		_, _, err = c.request(ctx, a, http.MethodPost, "/api/v2.0/robots", payload, r, http.StatusCreated)
		created = true
	} else if !robotMatches(r, s) {
		return RobotCredential{}, fmt.Errorf("%w: robot %q", ErrConflict, s.Name)
	} else {
		var sec struct {
			Secret string `json:"secret"`
		}
		_, _, err = c.request(ctx, a, http.MethodPatch, "/api/v2.0/robots/"+strconv.FormatInt(r.ID, 10), map[string]string{}, &sec, http.StatusOK)
		r.Secret = sec.Secret
	}
	if err != nil {
		return RobotCredential{}, err
	}
	if r.Secret == "" {
		return RobotCredential{}, fmt.Errorf("Harbor did not return the one-time robot secret")
	}
	return RobotCredential{Robot: Resource{ID: r.ID, Name: r.Name, Created: created}, Username: r.Name, Secret: secret.New([]byte(r.Secret)), ExpiresAt: time.Unix(r.ExpiresAt, 0).UTC()}, nil
}
func (c *RESTClient) RobotCredentialValid(ctx context.Context, username string, credential *secret.Value) error {
	if credential == nil {
		return fmt.Errorf("Harbor robot credential is required")
	}
	b := credential.Copy()
	defer func() {
		for i := range b {
			b[i] = 0
		}
	}()
	a := auth{username, b}
	if projectName, ok := robotProject(username); ok {
		var projects []project
		path := "/api/v2.0/projects?name=" + url.QueryEscape(projectName) + "&page=1&page_size=100"
		if _, _, err := c.request(ctx, a, http.MethodGet, path, nil, &projects, http.StatusOK); err != nil {
			return err
		}
		for i := range projects {
			if projects[i].Name == projectName {
				return nil
			}
		}
		return fmt.Errorf("Harbor robot credential is not valid")
	}
	r, err := c.findRobot(ctx, a, username)
	if err != nil {
		return err
	}
	if r == nil || r.Disable {
		return fmt.Errorf("Harbor robot credential is not valid")
	}
	return nil
}

func robotProject(username string) (string, bool) {
	dollar := strings.LastIndex(username, "$")
	plus := strings.LastIndex(username, "+")
	if dollar < 0 || plus <= dollar+1 {
		return "", false
	}
	return username[dollar+1 : plus], true
}
func (c *RESTClient) DeleteRobot(ctx context.Context, name string) error {
	a, err := c.credentials(ctx)
	if err != nil {
		return err
	}
	defer a.destroy()
	r, err := c.findRobot(ctx, a, name)
	if err != nil || r == nil {
		return err
	}
	_, _, err = c.request(ctx, a, http.MethodDelete, "/api/v2.0/robots/"+strconv.FormatInt(r.ID, 10), nil, nil, http.StatusOK, http.StatusNoContent)
	return err
}
func (c *RESTClient) DeleteProject(ctx context.Context, name string) error {
	a, err := c.credentials(ctx)
	if err != nil {
		return err
	}
	defer a.destroy()
	status, _, err := c.request(ctx, a, http.MethodDelete, "/api/v2.0/projects/"+url.PathEscape(name), nil, nil, http.StatusOK, http.StatusNoContent, http.StatusNotFound)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}
