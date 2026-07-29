package giteaapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"code.gitea.io/sdk/gitea"

	"github.com/chigaji/platform-cli/internal/httpclient"
)

// SDKClient is the production Gitea implementation.
type SDKClient struct {
	config Config
	http   *http.Client
}

func (c *SDKClient) InspectService(ctx context.Context, s ServiceSpec) (Inspection, error) {
	gc, err := c.client(ctx)
	if err != nil {
		return Inspection{}, err
	}
	out := Inspection{Complete: true}
	org, resp, err := gc.GetOrg(s.Organization.Name)
	if err != nil {
		if missing(resp) {
			return Inspection{Complete: false}, nil
		}
		return Inspection{}, safe("inspect Gitea organization", err)
	}
	if org.Description != s.Organization.Description || org.Visibility != s.Organization.Visibility {
		return Inspection{Conflict: true, Reason: "organization configuration differs"}, nil
	}
	out.Resources = append(out.Resources, Resource{ID: org.ID, Name: org.Name})
	teams, _, err := gc.ListOrgTeams(s.Organization.Name, gitea.ListTeamsOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return Inspection{}, safe("inspect Gitea teams", err)
	}
	var team *gitea.Team
	for _, v := range teams {
		if v.Name == s.Team.Name {
			team = v
			break
		}
	}
	if team == nil {
		return Inspection{Complete: false}, nil
	}
	if !teamMatches(team, s.Team) {
		return Inspection{Conflict: true, Reason: "team permissions differ"}, nil
	}
	out.Resources = append(out.Resources, Resource{ID: team.ID, Name: team.Name})
	teamRepos, _, err := gc.ListTeamRepositories(team.ID, gitea.ListTeamRepositoriesOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return Inspection{}, safe("inspect Gitea team repositories", err)
	}
	grants := map[string]bool{}
	for _, r := range teamRepos {
		if r.Owner != nil && r.Owner.UserName == s.Organization.Name {
			grants[r.Name] = true
		}
	}
	missingRepository := false
	for _, want := range s.Repositories {
		r, resp, err := gc.GetRepo(want.Organization, want.Name)
		if err != nil {
			if missing(resp) {
				missingRepository = true
				continue
			}
			return Inspection{}, safe("inspect Gitea repository", err)
		}
		owner := ""
		if r.Owner != nil {
			owner = r.Owner.UserName
		}
		if owner != want.Organization || r.Private != want.Private || r.DefaultBranch != want.DefaultBranch || r.Description != want.Description {
			return Inspection{Exists: true, Conflict: true, Reason: "repository configuration differs"}, nil
		}
		out.Exists = true
		if !grants[want.Name] {
			return Inspection{Complete: false, Exists: true}, nil
		}
		out.Resources = append(out.Resources, Resource{ID: r.ID, Name: r.Name, URL: r.HTMLURL})
	}
	if missingRepository {
		return Inspection{Complete: false, Exists: out.Exists, Resources: out.Resources}, nil
	}
	members, _, err := gc.ListTeamMembers(team.ID, gitea.ListTeamMembersOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return Inspection{}, safe("inspect Gitea team members", err)
	}
	memberSet := map[string]bool{}
	for _, m := range members {
		memberSet[m.UserName] = true
	}
	for _, m := range s.Members {
		if !memberSet[m] {
			return Inspection{Complete: false, Exists: out.Exists}, nil
		}
	}
	for _, want := range s.Files {
		f, resp, err := gc.GetContents(want.Organization, want.Repository, want.Branch, want.Path)
		if err != nil {
			if missing(resp) {
				return Inspection{Complete: false, Exists: out.Exists}, nil
			}
			return Inspection{}, safe("inspect Gitea managed file", err)
		}
		encoded := base64.StdEncoding.EncodeToString(want.Content)
		if f.Content == nil || strings.ReplaceAll(*f.Content, "\n", "") != encoded {
			return Inspection{Exists: true, Conflict: true, Reason: "managed identity file differs"}, nil
		}
	}
	return out, nil
}

func New(config Config) (*SDKClient, error) {
	if config.TokenProvider == nil {
		return nil, fmt.Errorf("Gitea token provider is required")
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
	return &SDKClient{config: config, http: h}, nil
}

func (c *SDKClient) client(ctx context.Context) (*gitea.Client, error) {
	v, err := c.config.TokenProvider.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("obtain Gitea credential")
	}
	if v == nil {
		return nil, fmt.Errorf("Gitea credential provider returned no credential")
	}
	b := v.Copy()
	v.Destroy()
	defer wipe(b)
	client, err := gitea.NewClient(c.config.URL, gitea.SetHTTPClient(c.http), gitea.SetToken(string(b)), gitea.SetContext(ctx))
	if err != nil {
		return nil, safe("construct Gitea client", err)
	}
	return client, nil
}

func (c *SDKClient) EnsureOrganization(ctx context.Context, s OrganizationSpec) (Resource, error) {
	if err := validateName("organization name", s.Name); err != nil {
		return Resource{}, err
	}
	gc, err := c.client(ctx)
	if err != nil {
		return Resource{}, err
	}
	o, resp, err := gc.GetOrg(s.Name)
	if err == nil {
		if o.Description != s.Description || o.Visibility != s.Visibility {
			return Resource{}, conflict("organization", s.Name)
		}
		return Resource{ID: o.ID, Name: o.Name}, nil
	}
	if !missing(resp) {
		return Resource{}, safe("read Gitea organization", err)
	}
	o, _, err = gc.CreateOrg(gitea.CreateOrgOption{Name: s.Name, Description: s.Description, Visibility: gitea.VisibleType(s.Visibility)})
	if err != nil {
		return Resource{}, safe("create Gitea organization", err)
	}
	return Resource{ID: o.ID, Name: o.Name, Created: true}, nil
}

func (c *SDKClient) EnsureTeam(ctx context.Context, s TeamSpec) (Resource, error) {
	if err := validateName("organization", s.Organization); err != nil {
		return Resource{}, err
	}
	if err := validateName("team name", s.Name); err != nil {
		return Resource{}, err
	}
	gc, err := c.client(ctx)
	if err != nil {
		return Resource{}, err
	}
	teams, _, err := gc.ListOrgTeams(s.Organization, gitea.ListTeamsOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return Resource{}, safe("list Gitea teams", err)
	}
	for _, t := range teams {
		if t.Name == s.Name {
			if !teamMatches(t, s) {
				return Resource{}, conflict("team", s.Name)
			}
			return Resource{ID: t.ID, Name: t.Name}, nil
		}
	}
	units := make([]gitea.RepoUnitType, len(s.Units))
	for i := range s.Units {
		units[i] = gitea.RepoUnitType(s.Units[i])
	}
	t, _, err := gc.CreateTeam(s.Organization, gitea.CreateTeamOption{Name: s.Name, Permission: gitea.AccessMode(s.Permission), Units: units, CanCreateOrgRepo: s.CanCreateRepos, IncludesAllRepositories: s.IncludesAllRepos})
	if err != nil {
		return Resource{}, safe("create Gitea team", err)
	}
	return Resource{ID: t.ID, Name: t.Name, Created: true}, nil
}

func teamMatches(t *gitea.Team, s TeamSpec) bool {
	a := make([]string, len(t.Units))
	for i := range t.Units {
		a[i] = string(t.Units[i])
	}
	b := append([]string(nil), s.Units...)
	sort.Strings(a)
	sort.Strings(b)
	permissionMatches := t.Permission == gitea.AccessMode(s.Permission)
	if t.Permission == gitea.AccessModeNone && len(t.UnitsMap) > 0 {
		permissionMatches = true
		for _, unit := range s.Units {
			if t.UnitsMap[unit] != s.Permission {
				permissionMatches = false
				break
			}
		}
	}
	return permissionMatches && t.CanCreateOrgRepo == s.CanCreateRepos && t.IncludesAllRepositories == s.IncludesAllRepos && strings.Join(a, "\x00") == strings.Join(b, "\x00")
}

func (c *SDKClient) EnsureRepository(ctx context.Context, s RepositorySpec) (Resource, error) {
	if err := validateName("organization", s.Organization); err != nil {
		return Resource{}, err
	}
	if err := validateName("repository name", s.Name); err != nil {
		return Resource{}, err
	}
	gc, err := c.client(ctx)
	if err != nil {
		return Resource{}, err
	}
	r, resp, err := gc.GetRepo(s.Organization, s.Name)
	if err == nil {
		owner := ""
		if r.Owner != nil {
			owner = r.Owner.UserName
		}
		if owner != s.Organization || r.Private != s.Private || r.DefaultBranch != s.DefaultBranch || r.Description != s.Description {
			return Resource{}, conflict("repository", s.Name)
		}
		return Resource{ID: r.ID, Name: r.Name, URL: r.HTMLURL}, nil
	}
	if !missing(resp) {
		return Resource{}, safe("read Gitea repository", err)
	}
	r, _, err = gc.CreateOrgRepo(s.Organization, gitea.CreateRepoOption{Name: s.Name, Description: s.Description, Private: s.Private, DefaultBranch: s.DefaultBranch, AutoInit: s.AutoInit})
	if err != nil {
		return Resource{}, safe("create Gitea repository", err)
	}
	return Resource{ID: r.ID, Name: r.Name, URL: r.HTMLURL, Created: true}, nil
}

func (c *SDKClient) team(ctx context.Context, org, name string) (*gitea.Client, *gitea.Team, error) {
	gc, err := c.client(ctx)
	if err != nil {
		return nil, nil, err
	}
	ts, _, err := gc.ListOrgTeams(org, gitea.ListTeamsOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return nil, nil, safe("list Gitea teams", err)
	}
	for _, t := range ts {
		if t.Name == name {
			return gc, t, nil
		}
	}
	return nil, nil, fmt.Errorf("Gitea team %q does not exist", name)
}
func (c *SDKClient) EnsureTeamRepository(ctx context.Context, org, team, repo string) error {
	gc, t, err := c.team(ctx, org, team)
	if err != nil {
		return err
	}
	rs, _, err := gc.ListTeamRepositories(t.ID, gitea.ListTeamRepositoriesOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return safe("list Gitea team repositories", err)
	}
	for _, r := range rs {
		if r.Name == repo && r.Owner != nil && r.Owner.UserName == org {
			return nil
		}
	}
	_, err = gc.AddTeamRepository(t.ID, org, repo)
	if err != nil {
		return safe("grant Gitea team repository", err)
	}
	return nil
}
func (c *SDKClient) EnsureTeamMember(ctx context.Context, org, team, user string) error {
	gc, t, err := c.team(ctx, org, team)
	if err != nil {
		return err
	}
	us, _, err := gc.ListTeamMembers(t.ID, gitea.ListTeamMembersOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return safe("list Gitea team members", err)
	}
	for _, u := range us {
		if u.UserName == user {
			return nil
		}
	}
	_, err = gc.AddTeamMember(t.ID, user)
	if err != nil {
		return safe("add Gitea team member", err)
	}
	return nil
}

func (c *SDKClient) EnsureFile(ctx context.Context, s FileSpec) (Resource, error) {
	gc, err := c.client(ctx)
	if err != nil {
		return Resource{}, err
	}
	f, resp, err := gc.GetContents(s.Organization, s.Repository, s.Branch, s.Path)
	encoded := base64.StdEncoding.EncodeToString(s.Content)
	if err == nil {
		if f.Content != nil && strings.ReplaceAll(*f.Content, "\n", "") == encoded {
			return Resource{ID: 0, Name: s.Path}, nil
		}
		if s.ExpectedSHA == "" || f.SHA != s.ExpectedSHA {
			return Resource{}, conflict("file", s.Path)
		}
		_, _, err = gc.UpdateFile(s.Organization, s.Repository, s.Path, gitea.UpdateFileOptions{FileOptions: gitea.FileOptions{Message: s.Message, BranchName: s.Branch}, SHA: s.ExpectedSHA, Content: encoded})
		if err != nil {
			return Resource{}, safe("update Gitea file", err)
		}
		return Resource{Name: s.Path, Updated: true}, nil
	}
	if !missing(resp) {
		return Resource{}, safe("read Gitea file", err)
	}
	if s.ExpectedSHA != "" {
		return Resource{}, conflict("file", s.Path)
	}
	_, _, err = gc.CreateFile(s.Organization, s.Repository, s.Path, gitea.CreateFileOptions{FileOptions: gitea.FileOptions{Message: s.Message, BranchName: s.Branch}, Content: encoded})
	if err != nil {
		return Resource{}, safe("create Gitea file", err)
	}
	return Resource{Name: s.Path, Created: true}, nil
}

func (c *SDKClient) EnsureWebhook(ctx context.Context, s WebhookSpec) (Resource, error) {
	if c.config.SecretReader == nil {
		return Resource{}, fmt.Errorf("Gitea webhook secret reader is required")
	}
	if len(s.SecretRef.Keys) != 1 {
		return Resource{}, fmt.Errorf("Gitea webhook secret reference must name exactly one key")
	}
	gc, err := c.client(ctx)
	if err != nil {
		return Resource{}, err
	}
	hs, _, err := gc.ListRepoHooks(s.Organization, s.Repository, gitea.ListHooksOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return Resource{}, safe("list Gitea webhooks", err)
	}
	for _, h := range hs {
		if h.Config["url"] == s.TargetURL {
			if !sameStrings(h.Events, s.Events) || h.Active != s.Active {
				return Resource{}, conflict("webhook", s.TargetURL)
			}
			return Resource{ID: h.ID, Name: s.TargetURL}, nil
		}
	}
	v, err := c.config.SecretReader.ReadGeneratedCredential(ctx, s.SecretRef, s.SecretRef.Keys[0])
	if err != nil {
		return Resource{}, fmt.Errorf("read Gitea webhook credential")
	}
	if v == nil {
		return Resource{}, fmt.Errorf("Gitea webhook credential does not exist")
	}
	b := v.Copy()
	v.Destroy()
	defer wipe(b)
	h, _, err := gc.CreateRepoHook(s.Organization, s.Repository, gitea.CreateHookOption{Type: gitea.HookTypeGitea, Config: map[string]string{"url": s.TargetURL, "content_type": "json", "secret": string(b)}, Events: s.Events, Active: s.Active})
	if err != nil {
		return Resource{}, safe("create Gitea webhook", err)
	}
	return Resource{ID: h.ID, Name: s.TargetURL, Created: true}, nil
}
func (c *SDKClient) InspectWebhook(ctx context.Context, s WebhookSpec) (Inspection, error) {
	gc, err := c.client(ctx)
	if err != nil {
		return Inspection{}, err
	}
	hs, _, err := gc.ListRepoHooks(s.Organization, s.Repository, gitea.ListHooksOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return Inspection{}, safe("list Gitea webhooks", err)
	}
	for _, h := range hs {
		if h.Config["url"] != s.TargetURL {
			continue
		}
		if !sameStrings(h.Events, s.Events) || h.Active != s.Active {
			return Inspection{Exists: true, Conflict: true, Reason: "webhook configuration differs"}, nil
		}
		return Inspection{Complete: true, Exists: true, Resources: []Resource{{ID: h.ID, Name: s.TargetURL}}}, nil
	}
	return Inspection{}, nil
}
func (c *SDKClient) DeleteWebhook(ctx context.Context, s WebhookSpec) error {
	gc, err := c.client(ctx)
	if err != nil {
		return err
	}
	hs, _, err := gc.ListRepoHooks(s.Organization, s.Repository, gitea.ListHooksOptions{ListOptions: gitea.ListOptions{PageSize: 100}})
	if err != nil {
		return safe("list Gitea webhooks", err)
	}
	for _, h := range hs {
		if h.Config["url"] != s.TargetURL {
			continue
		}
		if !sameStrings(h.Events, s.Events) || h.Active != s.Active {
			return conflict("webhook", s.TargetURL)
		}
		if _, err := gc.DeleteRepoHook(s.Organization, s.Repository, h.ID); err != nil {
			return safe("delete Gitea webhook", err)
		}
		return nil
	}
	return nil
}
func (c *SDKClient) CredentialValid(ctx context.Context) error {
	gc, err := c.client(ctx)
	if err != nil {
		return err
	}
	_, _, err = gc.GetMyUserInfo()
	if err != nil {
		return safe("validate Gitea credential", err)
	}
	return nil
}

func missing(r *gitea.Response) bool   { return r != nil && r.StatusCode == http.StatusNotFound }
func conflict(kind, name string) error { return fmt.Errorf("%w: %s %q", ErrConflict, kind, name) }
func safe(op string, _ error) error {
	return fmt.Errorf("%s (API request failed; response details suppressed)", op)
}
func sameStrings(a, b []string) bool {
	aa := append([]string(nil), a...)
	bb := append([]string(nil), b...)
	sort.Strings(aa)
	sort.Strings(bb)
	return strings.Join(aa, "\x00") == strings.Join(bb, "\x00")
}
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
