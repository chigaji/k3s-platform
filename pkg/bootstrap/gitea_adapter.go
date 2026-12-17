package bootstrap

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"time"

	"code.gitea.io/sdk/gitea"

	"github.com/chigaji/platform-cli/internal/httpclient"
	"github.com/chigaji/platform-cli/internal/secret"
)

const (
	giteaBotUsername    = "platform-cli-bot"
	giteaTokenName      = "platform-cli-control"
	giteaReadTokenName  = "platform-cli-source-read"
	giteaWriteTokenName = "platform-cli-gitops-write"
)

var giteaTokenScopes = []gitea.AccessTokenScope{
	gitea.AccessTokenScope("write:organization"),
	gitea.AccessTokenScope("write:repository"),
	gitea.AccessTokenScope("read:user"),
}

var giteaReadTokenScopes = []gitea.AccessTokenScope{
	gitea.AccessTokenScope("read:repository"),
	gitea.AccessTokenScope("read:user"),
}

var giteaWriteTokenScopes = []gitea.AccessTokenScope{
	gitea.AccessTokenScope("write:repository"),
	gitea.AccessTokenScope("read:user"),
}

// GiteaBootstrapConfig configures one-time Gitea machine-user creation.
type GiteaBootstrapConfig struct {
	URL               string
	CACert            string
	Timeout           time.Duration
	AllowInsecureHTTP bool
}

// GiteaBootstrapAdapter mints the non-admin platform bot PAT.
type GiteaBootstrapAdapter struct {
	config GiteaBootstrapConfig
	http   *http.Client
}

func NewGiteaBootstrapAdapter(config GiteaBootstrapConfig) (*GiteaBootstrapAdapter, error) {
	if config.Timeout <= 0 {
		config.Timeout = 30 * time.Second
	}
	client, err := httpclient.New(config.URL, config.CACert, config.Timeout, config.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	return &GiteaBootstrapAdapter{config: config, http: client}, nil
}

func (a *GiteaBootstrapAdapter) MintOrRecover(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error) {
	return a.mint(ctx, adminCredential)
}

func (a *GiteaBootstrapAdapter) Rotate(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error) {
	return a.mint(ctx, adminCredential)
}

func (a *GiteaBootstrapAdapter) mint(ctx context.Context, adminCredential *secret.Value) (*MachineCredential, error) {
	admin, err := a.tokenClient(ctx, adminCredential)
	if err != nil {
		return nil, err
	}
	passwordBytes, err := randomCredential(32)
	if err != nil {
		return nil, err
	}
	defer erase(passwordBytes)
	password := string(passwordBytes)

	users, _, err := admin.AdminListUsers(gitea.AdminListUsersOptions{Query: giteaBotUsername})
	if err != nil {
		return nil, sanitizedAPIError("find Gitea machine user", err)
	}
	exists := false
	var machineUser *gitea.User
	for _, user := range users {
		if user.UserName == giteaBotUsername {
			exists = true
			machineUser = user
			if user.IsAdmin {
				return nil, fmt.Errorf("existing Gitea machine user unexpectedly has site-admin privileges")
			}
			break
		}
	}
	no := false
	private := gitea.VisibleTypePrivate
	if !exists {
		machineUser, _, err = admin.AdminCreateUser(gitea.CreateUserOption{
			Username: giteaBotUsername, LoginName: giteaBotUsername,
			FullName: "platform-cli machine user", Email: "platform-cli-bot@localhost.invalid",
			Password: password, MustChangePassword: &no, SendNotify: false, Visibility: &private,
		})
		if err != nil {
			return nil, sanitizedAPIError("create Gitea machine user", err)
		}
	}
	loginName := machineUser.LoginName
	if loginName == "" {
		loginName = giteaBotUsername
	}
	email := machineUser.Email
	if email == "" {
		email = "platform-cli-bot@localhost.invalid"
	}
	fullName := machineUser.FullName
	if fullName == "" {
		fullName = "platform-cli machine user"
	}
	restricted, allowOrganizations, active, adminFlag, prohibitLogin := true, true, true, false, false
	description := "Managed by platform-cli; non-admin automation identity"
	_, err = admin.AdminEditUser(giteaBotUsername, gitea.EditUserOption{
		SourceID: machineUser.SourceID, LoginName: loginName, Email: &email, FullName: &fullName,
		Password: password, Description: &description, Active: &active, Admin: &adminFlag,
		ProhibitLogin: &prohibitLogin, AllowCreateOrganization: &allowOrganizations,
		Restricted: &restricted, Visibility: &private,
	})
	if err != nil {
		return nil, sanitizedAPIError("harden Gitea machine user", err)
	}

	bot, err := gitea.NewClient(
		a.config.URL, gitea.SetHTTPClient(a.http), gitea.SetBasicAuth(giteaBotUsername, password), gitea.SetContext(ctx),
	)
	if err != nil {
		return nil, sanitizedAPIError("authenticate Gitea machine user", err)
	}
	tokens, _, err := bot.ListAccessTokens(gitea.ListAccessTokensOptions{})
	if err != nil {
		return nil, sanitizedAPIError("list Gitea machine tokens", err)
	}
	managedTokenNames := map[string]bool{giteaTokenName: true, giteaReadTokenName: true, giteaWriteTokenName: true, "platform-cli": true}
	for _, token := range tokens {
		if managedTokenNames[token.Name] {
			if _, err := bot.DeleteAccessToken(token.ID); err != nil {
				return nil, sanitizedAPIError("revoke unrecoverable Gitea machine token", err)
			}
		}
	}
	created, _, err := bot.CreateAccessToken(gitea.CreateAccessTokenOption{Name: giteaTokenName, Scopes: giteaTokenScopes})
	if err != nil {
		return nil, sanitizedAPIError("create scoped Gitea machine token", err)
	}
	if strings.TrimSpace(created.Token) == "" {
		return nil, fmt.Errorf("Gitea did not return the one-time machine token")
	}
	readToken, _, err := bot.CreateAccessToken(gitea.CreateAccessTokenOption{Name: giteaReadTokenName, Scopes: giteaReadTokenScopes})
	if err != nil {
		return nil, sanitizedAPIError("create Gitea source-read token", err)
	}
	if strings.TrimSpace(readToken.Token) == "" {
		return nil, fmt.Errorf("Gitea did not return the one-time source-read token")
	}
	writeToken, _, err := bot.CreateAccessToken(gitea.CreateAccessTokenOption{Name: giteaWriteTokenName, Scopes: giteaWriteTokenScopes})
	if err != nil {
		return nil, sanitizedAPIError("create Gitea GitOps-write token", err)
	}
	if strings.TrimSpace(writeToken.Token) == "" {
		return nil, fmt.Errorf("Gitea did not return the one-time GitOps-write token")
	}
	scopes := make([]string, len(giteaTokenScopes))
	for index, scope := range giteaTokenScopes {
		scopes[index] = string(scope)
	}
	return &MachineCredential{
		Username: giteaBotUsername, Secret: secret.New([]byte(created.Token)),
		VaultFields: map[string]*secret.Value{"readToken": secret.New([]byte(readToken.Token)), "writeToken": secret.New([]byte(writeToken.Token))},
		ID:          fmt.Sprintf("%d", created.ID), Scopes: scopes,
	}, nil
}

func (a *GiteaBootstrapAdapter) Validate(ctx context.Context, username string, credential *secret.Value) error {
	if username != giteaBotUsername {
		return fmt.Errorf("unexpected Gitea machine username")
	}
	client, err := a.tokenClient(ctx, credential)
	if err != nil {
		return err
	}
	user, _, err := client.GetMyUserInfo()
	if err != nil {
		return sanitizedAPIError("validate Gitea machine token", err)
	}
	if user.UserName != giteaBotUsername || user.IsAdmin || !user.IsActive {
		return fmt.Errorf("Gitea machine identity does not match the required non-admin active user")
	}
	return nil
}

func (a *GiteaBootstrapAdapter) tokenClient(ctx context.Context, token *secret.Value) (*gitea.Client, error) {
	copy := token.Copy()
	defer erase(copy)
	client, err := gitea.NewClient(a.config.URL, gitea.SetHTTPClient(a.http), gitea.SetToken(string(copy)), gitea.SetContext(ctx))
	if err != nil {
		return nil, sanitizedAPIError("connect to Gitea", err)
	}
	return client, nil
}

func randomCredential(size int) ([]byte, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generate machine credential: %w", err)
	}
	encoded := make([]byte, base64.RawURLEncoding.EncodedLen(len(raw)))
	base64.RawURLEncoding.Encode(encoded, raw)
	erase(raw)
	return encoded, nil
}
