package onboarding

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strconv"
	"time"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/chigaji/platform-cli/pkg/giteaapi"
	"github.com/chigaji/platform-cli/pkg/harborapi"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

type GiteaStep struct{ client giteaapi.Client }

func NewGiteaStep(client giteaapi.Client) *GiteaStep { return &GiteaStep{client: client} }
func (*GiteaStep) Name() string                      { return StepGitea }
func (s *GiteaStep) spec(svc ServiceSpec, state *OnboardingState) giteaapi.ServiceSpec {
	marker := "Managed by platform-cli; team=" + svc.Identity.Team + "; cluster=" + state.ClusterUID
	repos := []giteaapi.RepositorySpec{{Organization: svc.Identity.Team, Name: svc.Repositories.AppName, Description: "Application source; " + marker, Private: true, DefaultBranch: svc.Repositories.DefaultBranch, AutoInit: true}, {Organization: svc.Identity.Team, Name: svc.Repositories.ManifestsName, Description: "GitOps manifests; " + marker, Private: true, DefaultBranch: svc.Repositories.DefaultBranch, AutoInit: true}}
	identity := []byte(fmt.Sprintf("clusterUID: %q\nteam: %q\nservice: %q\nspecDigest: %q\ntemplateVersion: %q\n", state.ClusterUID, svc.Identity.Team, svc.Identity.Service, state.SpecDigest, svc.TemplateVersion))
	files := make([]giteaapi.FileSpec, 0, 2)
	for _, r := range repos {
		files = append(files, giteaapi.FileSpec{Organization: svc.Identity.Team, Repository: r.Name, Branch: svc.Repositories.DefaultBranch, Path: ".platform-cli/identity.yaml", Content: identity, Message: "chore: record platform ownership"})
	}
	return giteaapi.ServiceSpec{Organization: giteaapi.OrganizationSpec{Name: svc.Identity.Team, Description: marker, Visibility: "private"}, Team: giteaapi.TeamSpec{Organization: svc.Identity.Team, Name: "developers", Permission: "write", Units: []string{"repo.code"}, CanCreateRepos: false, IncludesAllRepos: false}, Repositories: repos, Members: svc.Members, Files: files}
}
func (s *GiteaStep) Apply(ctx context.Context, svc ServiceSpec, state *OnboardingState) (StepResult, error) {
	want := s.spec(svc, state)
	org, err := s.client.EnsureOrganization(ctx, want.Organization)
	if err != nil {
		return StepResult{}, err
	}
	team, err := s.client.EnsureTeam(ctx, want.Team)
	if err != nil {
		return StepResult{}, err
	}
	resources := map[string]ResourceRef{"organization": {System: "gitea", Kind: "Organization", Name: org.Name, ID: strconv.FormatInt(org.ID, 10)}, "team": {System: "gitea", Kind: "Team", Name: team.Name, ID: strconv.FormatInt(team.ID, 10)}}
	for _, repo := range want.Repositories {
		r, err := s.client.EnsureRepository(ctx, repo)
		if err != nil {
			return StepResult{}, err
		}
		if err := s.client.EnsureTeamRepository(ctx, repo.Organization, want.Team.Name, repo.Name); err != nil {
			return StepResult{}, err
		}
		resources[repo.Name] = ResourceRef{System: "gitea", Kind: "Repository", Name: repo.Organization + "/" + repo.Name, ID: strconv.FormatInt(r.ID, 10), URL: r.URL}
	}
	for _, m := range want.Members {
		if err := s.client.EnsureTeamMember(ctx, want.Organization.Name, want.Team.Name, m); err != nil {
			return StepResult{}, err
		}
	}
	for _, f := range want.Files {
		if _, err := s.client.EnsureFile(ctx, f); err != nil {
			return StepResult{}, err
		}
	}
	return StepResult{Resources: resources, Metadata: map[string]string{"defaultBranch": svc.Repositories.DefaultBranch}, ObservedGeneration: state.Generation}, nil
}
func (s *GiteaStep) IsComplete(ctx context.Context, svc ServiceSpec, state *OnboardingState) (Completion, error) {
	got, err := s.client.InspectService(ctx, s.spec(svc, state))
	if err != nil {
		return Completion{}, err
	}
	result := StepResult{Resources: map[string]ResourceRef{}, ObservedGeneration: state.Generation}
	for _, r := range got.Resources {
		result.Resources[r.Name] = ResourceRef{System: "gitea", Kind: "Resource", Name: r.Name, ID: strconv.FormatInt(r.ID, 10), URL: r.URL}
	}
	return Completion{Complete: got.Complete, Exists: got.Exists, Conflict: got.Conflict, Reason: got.Reason, Result: result}, nil
}
func (*GiteaStep) Rollback(context.Context, ServiceSpec, *OnboardingState) error { return nil }

type HarborStepConfig struct {
	StorageLimit  int64
	RetentionDays int
	RobotExpiry   time.Duration
}
type HarborStep struct {
	client harborapi.Client
	config HarborStepConfig
}

func NewHarborStep(client harborapi.Client, config HarborStepConfig) (*HarborStep, error) {
	if client == nil || config.StorageLimit <= 0 || config.RetentionDays <= 0 {
		return nil, fmt.Errorf("Harbor onboarding defaults require client, positive quota, and retention days")
	}
	if config.RobotExpiry <= 0 {
		config.RobotExpiry = 365 * 24 * time.Hour
	}
	return &HarborStep{client: client, config: config}, nil
}
func (*HarborStep) Name() string { return StepHarbor }
func (s *HarborStep) spec(svc ServiceSpec, state *OnboardingState) (harborapi.ProjectSpec, harborapi.RobotSpec) {
	project := harborapi.ProjectSpec{Name: svc.Registry.Project, Public: false, StorageLimit: s.config.StorageLimit, ScanOnPush: true, RetentionDays: s.config.RetentionDays, Marker: state.ClusterUID + "/" + svc.Identity.Team + "/" + svc.Identity.Service}
	robot := harborapi.RobotSpec{Name: "tekton-" + svc.Registry.Project, Description: "Managed by platform-cli; " + project.Marker, Level: "project", ExpiresIn: s.config.RobotExpiry, Permissions: []harborapi.Permission{{Namespace: svc.Registry.Project, Resource: "repository", Action: "pull"}, {Namespace: svc.Registry.Project, Resource: "repository", Action: "push"}, {Namespace: svc.Registry.Project, Resource: "artifact", Action: "read"}, {Namespace: svc.Registry.Project, Resource: "scan", Action: "create"}, {Namespace: svc.Registry.Project, Resource: "scan", Action: "read"}}}
	return project, robot
}
func (s *HarborStep) Apply(ctx context.Context, svc ServiceSpec, state *OnboardingState) (StepResult, error) {
	project, robot := s.spec(svc, state)
	p, err := s.client.EnsureProject(ctx, project)
	if err != nil {
		return StepResult{}, err
	}
	r, err := s.client.EnsureRobot(ctx, robot)
	if err != nil {
		return StepResult{}, err
	}
	return StepResult{Resources: map[string]ResourceRef{"project": {System: "harbor", Kind: "Project", Name: p.Name, ID: strconv.FormatInt(p.ID, 10)}, "robot": {System: "harbor", Kind: "Robot", Name: r.Name, ID: strconv.FormatInt(r.ID, 10)}}, Metadata: map[string]string{"registryHost": svc.Registry.Host}, ObservedGeneration: state.Generation}, nil
}
func (s *HarborStep) IsComplete(ctx context.Context, svc ServiceSpec, state *OnboardingState) (Completion, error) {
	project, robot := s.spec(svc, state)
	p, err := s.client.InspectProject(ctx, project)
	if err != nil {
		return Completion{}, err
	}
	if p.Conflict {
		return Completion{Exists: p.Exists, Conflict: true, Reason: p.Reason}, nil
	}
	if !p.Complete {
		return Completion{Exists: p.Exists}, nil
	}
	r, err := s.client.InspectRobot(ctx, robot)
	if err != nil {
		return Completion{}, err
	}
	if r.Conflict {
		return Completion{Exists: true, Conflict: true, Reason: r.Reason}, nil
	}
	if !r.Complete {
		return Completion{Exists: true}, nil
	}
	return Completion{Complete: true, Exists: true, Result: StepResult{Resources: map[string]ResourceRef{"project": {System: "harbor", Kind: "Project", Name: p.Resource.Name, ID: strconv.FormatInt(p.Resource.ID, 10)}, "robot": {System: "harbor", Kind: "Robot", Name: r.Resource.Name, ID: strconv.FormatInt(r.Resource.ID, 10)}}, ObservedGeneration: state.Generation}}, nil
}
func (*HarborStep) Rollback(context.Context, ServiceSpec, *OnboardingState) error { return nil }

type VaultStepConfig struct {
	TokenTTL, TokenMaxTTL time.Duration
	RobotExpiry           time.Duration
	ArgoCDNamespace       string
	Random                func([]byte) (int, error)
}
type VaultStep struct {
	vault  vaultapi.Client
	harbor harborapi.Client
	config VaultStepConfig
}

func NewVaultStep(v vaultapi.Client, h harborapi.Client, config VaultStepConfig) (*VaultStep, error) {
	if v == nil || h == nil || config.TokenTTL <= 0 || config.TokenMaxTTL < config.TokenTTL {
		return nil, fmt.Errorf("Vault onboarding step requires clients and valid token TTLs")
	}
	if config.Random == nil {
		config.Random = rand.Read
	}
	if config.RobotExpiry <= 0 {
		config.RobotExpiry = 365 * 24 * time.Hour
	}
	if config.ArgoCDNamespace == "" {
		config.ArgoCDNamespace = "argocd"
	}
	return &VaultStep{vault: v, harbor: h, config: config}, nil
}
func (s *VaultStep) argoCDRepositoryAccess() (vaultapi.PolicySpec, vaultapi.KubernetesRoleSpec) {
	const name = "platform-cli-argocd-repositories"
	policy := vaultapi.PolicySpec{Name: name, Rules: `path "kv/data/platform-cli/control-plane/gitea" { capabilities = ["read"] }`}
	role := vaultapi.KubernetesRoleSpec{Name: name, ServiceAccountNames: []string{"platform-cli-repo-creds"}, Namespaces: []string{s.config.ArgoCDNamespace}, Audience: "vault", Policies: []string{name}, TokenTTL: s.config.TokenTTL, TokenMaxTTL: s.config.TokenMaxTTL}
	return policy, role
}
func (*VaultStep) Name() string { return StepVault }
func (s *VaultStep) access(svc ServiceSpec) vaultapi.ServiceAccessSpec {
	rules := fmt.Sprintf("path %q { capabilities = [\"read\"] }\npath %q { capabilities = [\"read\", \"list\"] }", svc.Secrets.DataPath, svc.Secrets.MetadataPath)
	return vaultapi.ServiceAccessSpec{Team: svc.Identity.Team, Service: svc.Identity.Service, DataPath: svc.Secrets.DataPath, MetadataPath: svc.Secrets.MetadataPath, Policy: vaultapi.PolicySpec{Name: svc.Secrets.PolicyName, Rules: rules}, Role: vaultapi.KubernetesRoleSpec{Name: svc.Secrets.RoleName, ServiceAccountNames: []string{svc.Secrets.ServiceAccount}, Namespaces: []string{svc.Deployment.Namespace}, Audience: "vault", Policies: []string{svc.Secrets.PolicyName}, TokenTTL: s.config.TokenTTL, TokenMaxTTL: s.config.TokenMaxTTL}}
}
func (s *VaultStep) pipelineAccess(svc ServiceSpec) (vaultapi.PolicySpec, vaultapi.KubernetesRoleSpec) {
	name := "svc-" + svc.Identity.Team + "-" + svc.Identity.Service + "-pipeline"
	base := "kv/data/platform-cli/services/" + svc.Identity.Team + "/" + svc.Identity.Service + "/*"
	rules := fmt.Sprintf("path %q { capabilities = [\"read\"] }\npath %q { capabilities = [\"read\"] }\npath %q { capabilities = [\"read\"] }", base, "kv/data/platform-cli/control-plane/signing", "kv/data/platform-cli/control-plane/gitea")
	return vaultapi.PolicySpec{Name: name, Rules: rules}, vaultapi.KubernetesRoleSpec{Name: name, ServiceAccountNames: []string{svc.Secrets.ServiceAccount}, Namespaces: []string{svc.Deployment.Namespace}, Audience: "vault", Policies: []string{name}, TokenTTL: s.config.TokenTTL, TokenMaxTTL: s.config.TokenMaxTTL}
}
func generatedRef(svc ServiceSpec, name string, keys ...string) vaultapi.SecretRef {
	return vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/services/" + svc.Identity.Team + "/" + svc.Identity.Service + "/" + name, Keys: keys}
}
func (s *VaultStep) robotSpec(svc ServiceSpec, state *OnboardingState) harborapi.RobotSpec {
	_, robot := (&HarborStep{config: HarborStepConfig{RobotExpiry: s.config.RobotExpiry}}).spec(svc, state)
	return robot
}
func (s *VaultStep) Apply(ctx context.Context, svc ServiceSpec, state *OnboardingState) (StepResult, error) {
	health, err := s.vault.Health(ctx)
	if err != nil {
		return StepResult{}, err
	}
	if !health.Initialized || health.Sealed {
		return StepResult{}, ErrVaultSealed
	}
	argoPolicy, argoRole := s.argoCDRepositoryAccess()
	if _, err := s.vault.EnsurePolicy(ctx, argoPolicy); err != nil {
		return StepResult{}, err
	}
	if _, err := s.vault.EnsureKubernetesRole(ctx, argoRole); err != nil {
		return StepResult{}, err
	}
	if _, err := s.vault.EnsureServiceAccess(ctx, s.access(svc)); err != nil {
		return StepResult{}, err
	}
	policy, role := s.pipelineAccess(svc)
	if _, err := s.vault.EnsurePolicy(ctx, policy); err != nil {
		return StepResult{}, err
	}
	if _, err := s.vault.EnsureKubernetesRole(ctx, role); err != nil {
		return StepResult{}, err
	}
	harborRef := generatedRef(svc, "harbor", "username", "password")
	valid, err := s.robotCredentialValid(ctx, harborRef)
	if err != nil {
		return StepResult{}, err
	}
	if !valid {
		credential, err := s.harbor.CreateOrRefreshRobotCredential(ctx, s.robotSpec(svc, state))
		if err != nil {
			return StepResult{}, err
		}
		defer credential.Secret.Destroy()
		username := secret.New([]byte(credential.Username))
		defer username.Destroy()
		if err := s.vault.PutGeneratedCredential(ctx, harborRef, map[string]*secret.Value{"username": username, "password": credential.Secret}); err != nil {
			return StepResult{}, err
		}
	}
	webhookRef := generatedRef(svc, "webhook", "hmac")
	exists, err := s.vault.GeneratedCredentialExists(ctx, webhookRef)
	if err != nil {
		return StepResult{}, err
	}
	if !exists {
		raw := make([]byte, 32)
		if _, err := s.config.Random(raw); err != nil {
			return StepResult{}, fmt.Errorf("generate webhook credential")
		}
		encoded := make([]byte, base64.RawURLEncoding.EncodedLen(len(raw)))
		base64.RawURLEncoding.Encode(encoded, raw)
		wipeBytes(raw)
		value := secret.New(encoded)
		wipeBytes(encoded)
		defer value.Destroy()
		if err := s.vault.PutGeneratedCredential(ctx, webhookRef, map[string]*secret.Value{"hmac": value}); err != nil {
			return StepResult{}, err
		}
	}
	return StepResult{Resources: map[string]ResourceRef{"argoRepositoryPolicy": {System: "vault", Kind: "Policy", Name: argoPolicy.Name}, "argoRepositoryRole": {System: "vault", Kind: "KubernetesRole", Name: argoRole.Name}, "policy": {System: "vault", Kind: "Policy", Name: svc.Secrets.PolicyName}, "role": {System: "vault", Kind: "KubernetesRole", Name: svc.Secrets.RoleName}, "pipelinePolicy": {System: "vault", Kind: "Policy", Name: policy.Name}, "pipelineRole": {System: "vault", Kind: "KubernetesRole", Name: role.Name}}, Metadata: map[string]string{"harborCredentialRef": harborRef.Path, "webhookCredentialRef": webhookRef.Path, "signingCredentialRef": "platform-cli/control-plane/signing"}, ObservedGeneration: state.Generation}, nil
}
func (s *VaultStep) robotCredentialValid(ctx context.Context, ref vaultapi.SecretRef) (bool, error) {
	exists, err := s.vault.GeneratedCredentialExists(ctx, ref)
	if err != nil || !exists {
		return false, err
	}
	u, err := s.vault.ReadGeneratedCredential(ctx, ref, "username")
	if err != nil || u == nil {
		return false, err
	}
	defer u.Destroy()
	p, err := s.vault.ReadGeneratedCredential(ctx, ref, "password")
	if err != nil || p == nil {
		return false, err
	}
	defer p.Destroy()
	raw := u.Copy()
	username := string(raw)
	wipeBytes(raw)
	if err := s.harbor.RobotCredentialValid(ctx, username, p); err != nil {
		return false, nil
	}
	return true, nil
}
func (s *VaultStep) IsComplete(ctx context.Context, svc ServiceSpec, state *OnboardingState) (Completion, error) {
	health, err := s.vault.Health(ctx)
	if err != nil {
		return Completion{}, err
	}
	if !health.Initialized || health.Sealed {
		return Completion{}, ErrVaultSealed
	}
	argoPolicy, argoRole := s.argoCDRepositoryAccess()
	argoPolicyState, err := s.vault.InspectPolicy(ctx, argoPolicy)
	if err != nil {
		return Completion{}, err
	}
	if argoPolicyState.Conflict {
		return Completion{Exists: argoPolicyState.Exists, Conflict: true, Reason: argoPolicyState.Reason}, nil
	}
	argoRoleState, err := s.vault.InspectKubernetesRole(ctx, argoRole)
	if err != nil {
		return Completion{}, err
	}
	if argoRoleState.Conflict {
		return Completion{Exists: argoRoleState.Exists, Conflict: true, Reason: argoRoleState.Reason}, nil
	}
	if !argoPolicyState.Complete || !argoRoleState.Complete {
		return Completion{Exists: argoPolicyState.Exists || argoRoleState.Exists}, nil
	}
	inspection, err := s.vault.InspectServiceAccess(ctx, s.access(svc))
	if err != nil {
		return Completion{}, err
	}
	if inspection.Conflict {
		return Completion{Exists: inspection.Exists, Conflict: true, Reason: inspection.Reason}, nil
	}
	if !inspection.Complete {
		return Completion{Exists: inspection.Exists}, nil
	}
	policy, role := s.pipelineAccess(svc)
	policyState, err := s.vault.InspectPolicy(ctx, policy)
	if err != nil {
		return Completion{}, err
	}
	if policyState.Conflict {
		return Completion{Exists: policyState.Exists, Conflict: true, Reason: policyState.Reason}, nil
	}
	roleState, err := s.vault.InspectKubernetesRole(ctx, role)
	if err != nil {
		return Completion{}, err
	}
	if roleState.Conflict {
		return Completion{Exists: roleState.Exists, Conflict: true, Reason: roleState.Reason}, nil
	}
	if !policyState.Complete || !roleState.Complete {
		return Completion{Exists: policyState.Exists || roleState.Exists}, nil
	}
	valid, err := s.robotCredentialValid(ctx, generatedRef(svc, "harbor", "username", "password"))
	if err != nil || !valid {
		return Completion{Exists: true}, err
	}
	webhook, err := s.vault.GeneratedCredentialExists(ctx, generatedRef(svc, "webhook", "hmac"))
	if err != nil || !webhook {
		return Completion{Exists: true}, err
	}
	return Completion{Complete: true, Exists: true, Result: StepResult{
		Resources: map[string]ResourceRef{
			"argoRepositoryPolicy": {System: "vault", Kind: "Policy", Name: argoPolicy.Name},
			"argoRepositoryRole":   {System: "vault", Kind: "KubernetesRole", Name: argoRole.Name},
			"policy":               {System: "vault", Kind: "Policy", Name: svc.Secrets.PolicyName},
			"role":                 {System: "vault", Kind: "KubernetesRole", Name: svc.Secrets.RoleName},
			"pipelinePolicy":       {System: "vault", Kind: "Policy", Name: policy.Name},
			"pipelineRole":         {System: "vault", Kind: "KubernetesRole", Name: role.Name},
		},
		Metadata: map[string]string{
			"harborCredentialRef":  "platform-cli/services/" + svc.Identity.Team + "/" + svc.Identity.Service + "/harbor",
			"webhookCredentialRef": "platform-cli/services/" + svc.Identity.Team + "/" + svc.Identity.Service + "/webhook",
			"signingCredentialRef": "platform-cli/control-plane/signing",
		},
		ObservedGeneration: state.Generation,
	}}, nil
}
func (s *VaultStep) Rollback(ctx context.Context, svc ServiceSpec, _ *OnboardingState) error {
	// The concrete Vault client intentionally exposes deletion only for the
	// application service access. Pipeline access remains data-preserving and
	// is cleaned by the later explicit cleanup workflow.
	return s.vault.DeleteServiceAccess(ctx, s.access(svc))
}

// ObjectStepClient is implemented by Stage 4.6's Tekton and Argo SSA adapters.
type ObjectStepClient interface {
	Inspect(context.Context, ServiceSpec, *OnboardingState) (Completion, error)
	Apply(context.Context, ServiceSpec, *OnboardingState) (StepResult, error)
	Delete(context.Context, ServiceSpec, *OnboardingState) error
}
type ObjectStep struct {
	name   string
	client ObjectStepClient
}

func NewTektonStep(c ObjectStepClient) *ObjectStep { return &ObjectStep{name: StepTekton, client: c} }
func NewArgoCDStep(c ObjectStepClient) *ObjectStep { return &ObjectStep{name: StepArgoCD, client: c} }
func (s *ObjectStep) Name() string                 { return s.name }
func (s *ObjectStep) Apply(ctx context.Context, svc ServiceSpec, state *OnboardingState) (StepResult, error) {
	if s.client == nil {
		return StepResult{}, fmt.Errorf("%s object client is not configured", s.name)
	}
	return s.client.Apply(ctx, svc, state)
}
func (s *ObjectStep) IsComplete(ctx context.Context, svc ServiceSpec, state *OnboardingState) (Completion, error) {
	if s.client == nil {
		return Completion{}, fmt.Errorf("%s object client is not configured", s.name)
	}
	return s.client.Inspect(ctx, svc, state)
}
func (s *ObjectStep) Rollback(ctx context.Context, svc ServiceSpec, state *OnboardingState) error {
	if s.client == nil {
		return fmt.Errorf("%s object client is not configured", s.name)
	}
	return s.client.Delete(ctx, svc, state)
}
func wipeBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
