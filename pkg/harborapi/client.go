// Package harborapi defines a mockable boundary over Harbor's REST API.
package harborapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
)

var ErrConflict = errors.New("existing Harbor resource conflicts with the requested configuration")

type Credential struct {
	Username string
	Secret   *secret.Value
}
type CredentialProvider interface {
	Credential(context.Context) (Credential, error)
}
type Config struct {
	URL, CACert        string
	Timeout            time.Duration
	AllowInsecureHTTP  bool
	HTTPClient         *http.Client
	CredentialProvider CredentialProvider
}

// ProjectSpec describes a private per-service Harbor project.
type ProjectSpec struct {
	Name          string
	Public        bool
	StorageLimit  int64
	ScanOnPush    bool
	RetentionDays int
	// Marker is persisted by the onboarding state store. Harbor 2.12's
	// ProjectMetadata schema has no description or custom metadata field, so
	// the REST client cannot round-trip it through the project API.
	Marker string
}

// Permission is one Harbor robot action/resource grant.
type Permission struct {
	Namespace string
	Resource  string
	Action    string
}

// RobotSpec describes a deterministic system- or project-level robot.
type RobotSpec struct {
	Name        string
	Description string
	Level       string
	ExpiresIn   time.Duration
	Permissions []Permission
}

// Resource is a non-sensitive Harbor identity.
type Resource struct {
	ID      int64
	Name    string
	Created bool
	Updated bool
}

// RobotCredential is returned exactly once after create/refresh. Call Destroy
// after its secret has been durably written to Vault.
type RobotCredential struct {
	Robot     Resource
	Username  string
	Secret    *secret.Value
	ExpiresAt time.Time
}
type Inspection struct {
	Complete bool
	Exists   bool
	Conflict bool
	Reason   string
	Resource Resource
}

// Client exposes only Harbor operations required by bootstrap and onboarding.
type Client interface {
	InspectProject(ctx context.Context, spec ProjectSpec) (Inspection, error)
	InspectRobot(ctx context.Context, spec RobotSpec) (Inspection, error)
	EnsureProject(ctx context.Context, spec ProjectSpec) (Resource, error)
	EnsureRobot(ctx context.Context, spec RobotSpec) (Resource, error)
	CreateOrRefreshRobotCredential(ctx context.Context, spec RobotSpec) (RobotCredential, error)
	RobotCredentialValid(ctx context.Context, username string, credential *secret.Value) error
	DeleteRobot(ctx context.Context, name string) error
	DeleteProject(ctx context.Context, name string) error
}
