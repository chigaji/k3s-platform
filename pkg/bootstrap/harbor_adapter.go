package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/internal/httpclient"
	"github.com/chigaji/platform-cli/internal/secret"
)

const harborRobotName = "platform-cli"

// HarborBootstrapConfig configures scoped system-robot creation.
type HarborBootstrapConfig struct {
	URL               string
	AdminUsername     string
	CACert            string
	Timeout           time.Duration
	AllowInsecureHTTP bool
}

// HarborBootstrapAdapter is a deliberately small Harbor v2 REST client.
type HarborBootstrapAdapter struct {
	config HarborBootstrapConfig
	http   *http.Client
	base   string
}

type harborAccess struct {
	Resource string `json:"resource"`
	Action   string `json:"action"`
	Effect   string `json:"effect,omitempty"`
}

type harborPermission struct {
	Kind      string         `json:"kind"`
	Namespace string         `json:"namespace"`
	Access    []harborAccess `json:"access"`
}

type harborRobot struct {
	ID          int64              `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Level       string             `json:"level"`
	Duration    int64              `json:"duration"`
	Disable     bool               `json:"disable"`
	ExpiresAt   int64              `json:"expires_at"`
	Permissions []harborPermission `json:"permissions"`
}

type harborRobotCreated struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Secret    string `json:"secret"`
	ExpiresAt int64  `json:"expires_at"`
}

var platformRobotPermissions = []harborPermission{{
	Kind: "system", Namespace: "/",
	Access: []harborAccess{
		{Resource: "project", Action: "list"},
		{Resource: "project", Action: "create"},
		{Resource: "robot", Action: "list"},
		{Resource: "robot", Action: "read"},
		{Resource: "robot", Action: "create"},
	},
}}

func NewHarborBootstrapAdapter(config HarborBootstrapConfig) (*HarborBootstrapAdapter, error) {
	if config.AdminUsername == "" {
		config.AdminUsername = "admin"
	}
	if config.Timeout <= 0 {
		config.Timeout = 30 * time.Second
	}
	client, err := httpclient.New(config.URL, config.CACert, config.Timeout, config.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	return &HarborBootstrapAdapter{config: config, http: client, base: strings.TrimSuffix(config.URL, "/")}, nil
}

func (a *HarborBootstrapAdapter) MintOrRecover(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error) {
	return a.mint(ctx, adminCredential)
}

func (a *HarborBootstrapAdapter) Rotate(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error) {
	return a.mint(ctx, adminCredential)
}

func (a *HarborBootstrapAdapter) mint(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error) {
	password := adminCredential.Copy()
	defer erase(password)
	if err := a.requireSupportedVersion(ctx, a.config.AdminUsername, password); err != nil {
		return nil, err
	}
	robots, err := a.listRobots(ctx, a.config.AdminUsername, password)
	if err != nil {
		return nil, err
	}
	var existing *harborRobot
	for index := range robots {
		if robotBaseName(robots[index].Name) == harborRobotName {
			existing = &robots[index]
			break
		}
	}
	if existing != nil {
		if err := a.updateRobot(ctx, a.config.AdminUsername, password, existing.ID); err != nil {
			return nil, err
		}
		return a.refreshRobot(ctx, a.config.AdminUsername, password, *existing)
	}
	return a.createRobot(ctx, a.config.AdminUsername, password)
}

func (a *HarborBootstrapAdapter) Validate(ctx context.Context, username string, credential *secret.Value) error {
	if robotBaseName(username) != harborRobotName {
		return fmt.Errorf("unexpected Harbor machine username")
	}
	password := credential.Copy()
	defer erase(password)
	robots, err := a.listRobots(ctx, username, password)
	if err != nil {
		return err
	}
	for _, robot := range robots {
		if robotBaseName(robot.Name) == harborRobotName && !robot.Disable {
			return nil
		}
	}
	return fmt.Errorf("Harbor machine robot is not visible to its own scoped credential")
}

func (a *HarborBootstrapAdapter) createRobot(ctx context.Context, username string, password []byte) (*MachineCredential, error) {
	payload := harborRobot{
		Name: harborRobotName, Description: "Managed by platform-cli; scoped project/robot provisioning",
		Level: "system", Duration: 365, Disable: false, Permissions: platformRobotPermissions,
	}
	var created harborRobotCreated
	if err := a.requestJSON(ctx, http.MethodPost, "/api/v2.0/robots", username, password, payload, &created, http.StatusCreated); err != nil {
		return nil, err
	}
	if created.Secret == "" {
		return nil, fmt.Errorf("Harbor did not return the one-time robot secret")
	}
	return harborMachineCredential(created), nil
}

func (a *HarborBootstrapAdapter) requireSupportedVersion(ctx context.Context, username string, password []byte) error {
	var info struct {
		Version string `json:"harbor_version"`
	}
	if err := a.requestJSON(ctx, http.MethodGet, "/api/v2.0/systeminfo", username, password, nil, &info, http.StatusOK); err != nil {
		return fmt.Errorf("verify Harbor version: %w", err)
	}
	version := strings.TrimPrefix(info.Version, "v")
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return fmt.Errorf("Harbor returned an unrecognized version")
	}
	major, majorErr := strconv.Atoi(parts[0])
	minor, minorErr := strconv.Atoi(parts[1])
	if majorErr != nil || minorErr != nil || major < 2 || (major == 2 && minor < 12) {
		return fmt.Errorf("Harbor 2.12 or newer is required for scoped project-creation robot permissions")
	}
	return nil
}

func (a *HarborBootstrapAdapter) updateRobot(ctx context.Context, username string, password []byte, id int64) error {
	payload := harborRobot{
		ID: id, Name: harborRobotName, Description: "Managed by platform-cli; scoped project/robot provisioning",
		Level: "system", Duration: 365, Disable: false, Permissions: platformRobotPermissions,
	}
	return a.requestJSON(ctx, http.MethodPut, "/api/v2.0/robots/"+strconv.FormatInt(id, 10), username, password, payload, nil, http.StatusOK)
}

func (a *HarborBootstrapAdapter) refreshRobot(ctx context.Context, username string, password []byte, robot harborRobot) (*MachineCredential, error) {
	var refreshed struct {
		Secret string `json:"secret"`
	}
	path := "/api/v2.0/robots/" + strconv.FormatInt(robot.ID, 10)
	if err := a.requestJSON(ctx, http.MethodPatch, path, username, password, map[string]string{}, &refreshed, http.StatusOK); err != nil {
		return nil, err
	}
	if refreshed.Secret == "" {
		return nil, fmt.Errorf("Harbor did not return the refreshed one-time robot secret")
	}
	return &MachineCredential{
		Username: robot.Name, Secret: secret.New([]byte(refreshed.Secret)), ID: strconv.FormatInt(robot.ID, 10),
		Scopes:    []string{"project:list", "project:create", "robot:list", "robot:read", "robot:create"},
		ExpiresAt: time.Unix(robot.ExpiresAt, 0).UTC(),
	}, nil
}

func (a *HarborBootstrapAdapter) listRobots(ctx context.Context, username string, password []byte) ([]harborRobot, error) {
	var result []harborRobot
	for page := 1; ; page++ {
		var batch []harborRobot
		path := "/api/v2.0/robots?page=" + strconv.Itoa(page) + "&page_size=100"
		if err := a.requestJSON(ctx, http.MethodGet, path, username, password, nil, &batch, http.StatusOK); err != nil {
			return nil, err
		}
		result = append(result, batch...)
		if len(batch) < 100 {
			break
		}
		if page >= 100 {
			return nil, fmt.Errorf("Harbor robot listing exceeded the safety page limit")
		}
	}
	return result, nil
}

func (a *HarborBootstrapAdapter) requestJSON(
	ctx context.Context,
	method, path, username string,
	password []byte,
	requestBody any,
	responseBody any,
	wantStatus int,
) error {
	var body io.Reader
	if requestBody != nil {
		encoded, err := json.Marshal(requestBody)
		if err != nil {
			return fmt.Errorf("encode Harbor request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	endpoint, err := url.JoinPath(a.base, path)
	if err != nil {
		return fmt.Errorf("construct Harbor endpoint")
	}
	if strings.Contains(path, "?") {
		endpoint = a.base + path
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return fmt.Errorf("construct Harbor request")
	}
	request.Header.Set("Accept", "application/json")
	if requestBody != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.SetBasicAuth(username, string(password))
	response, err := a.http.Do(request)
	if err != nil {
		return fmt.Errorf("Harbor API request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != wantStatus {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return fmt.Errorf("Harbor API returned HTTP %d", response.StatusCode)
	}
	if responseBody == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return nil
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
	if err := decoder.Decode(responseBody); err != nil {
		return fmt.Errorf("decode Harbor API response")
	}
	return nil
}

func harborMachineCredential(created harborRobotCreated) *MachineCredential {
	return &MachineCredential{
		Username: created.Name, Secret: secret.New([]byte(created.Secret)), ID: strconv.FormatInt(created.ID, 10),
		Scopes:    []string{"project:list", "project:create", "robot:list", "robot:read", "robot:create"},
		ExpiresAt: time.Unix(created.ExpiresAt, 0).UTC(),
	}
}

func robotBaseName(name string) string {
	if index := strings.LastIndex(name, "$"); index >= 0 {
		return name[index+1:]
	}
	return name
}
