// Package giteaapi defines a mockable, idempotent boundary over the official
// Gitea SDK. It contains no HTTP or SDK construction in Stage 3.
package giteaapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

// ErrConflict means an existing object is not safe to adopt.
var ErrConflict = errors.New("existing Gitea resource conflicts with the requested configuration")

// TokenProvider returns a short-lived owned credential. The caller destroys it.
type TokenProvider interface {
	Token(context.Context) (*secret.Value, error)
}

// SecretReader resolves one generated control-plane secret for webhook setup.
type SecretReader interface {
	ReadGeneratedCredential(context.Context, vaultapi.SecretRef, string) (*secret.Value, error)
}

// Config configures the concrete Gitea SDK client.
type Config struct {
	URL               string
	CACert            string
	Timeout           time.Duration
	AllowInsecureHTTP bool
	HTTPClient        *http.Client
	TokenProvider     TokenProvider
	SecretReader      SecretReader
}

func validateName(kind, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", kind)
	}
	return nil
}

// OrganizationSpec describes one private tenant organization.
type OrganizationSpec struct {
	Name        string
	Description string
	Visibility  string
}

// TeamSpec describes the least-privilege developer team in an organization.
type TeamSpec struct {
	Organization     string
	Name             string
	Permission       string
	Units            []string
	CanCreateRepos   bool
	IncludesAllRepos bool
}

// RepositorySpec describes a platform-managed repository.
type RepositorySpec struct {
	Organization  string
	Name          string
	Description   string
	Private       bool
	DefaultBranch string
	AutoInit      bool
}

// FileSpec describes a generated repository file committed by the bot.
type FileSpec struct {
	Organization string
	Repository   string
	Branch       string
	Path         string
	Content      []byte
	Message      string
	ExpectedSHA  string
}

// WebhookSpec describes an authenticated push webhook. SecretRef is a Vault
// reference, never the HMAC value itself.
type WebhookSpec struct {
	Organization string
	Repository   string
	TargetURL    string
	SecretRef    vaultapi.SecretRef
	Events       []string
	Active       bool
}

// ServiceSpec groups the Gitea-owned portion of one onboarding operation.
type ServiceSpec struct {
	Organization OrganizationSpec
	Team         TeamSpec
	Repositories []RepositorySpec
	Members      []string
	Files        []FileSpec
}
type Inspection struct {
	Complete  bool
	Exists    bool
	Conflict  bool
	Reason    string
	Resources []Resource
}

// Resource is a non-sensitive Gitea identity returned by ensure operations.
type Resource struct {
	ID      int64
	Name    string
	URL     string
	Created bool
	Updated bool
}

// Client is the consumer-facing subset of Gitea operations used by onboarding.
type Client interface {
	InspectService(ctx context.Context, spec ServiceSpec) (Inspection, error)
	InspectWebhook(ctx context.Context, spec WebhookSpec) (Inspection, error)
	EnsureOrganization(ctx context.Context, spec OrganizationSpec) (Resource, error)
	EnsureTeam(ctx context.Context, spec TeamSpec) (Resource, error)
	EnsureRepository(ctx context.Context, spec RepositorySpec) (Resource, error)
	EnsureTeamRepository(ctx context.Context, organization, team, repository string) error
	EnsureTeamMember(ctx context.Context, organization, team, username string) error
	EnsureFile(ctx context.Context, spec FileSpec) (Resource, error)
	EnsureWebhook(ctx context.Context, spec WebhookSpec) (Resource, error)
	DeleteWebhook(ctx context.Context, spec WebhookSpec) error
	CredentialValid(ctx context.Context) error
}
