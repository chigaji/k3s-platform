package onboarding

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var (
	ErrStateNotFound     = errors.New("onboarding state not found")
	ErrStateExists       = errors.New("onboarding state already exists")
	ErrStateConflict     = errors.New("onboarding state update conflict")
	ErrOwnershipConflict = errors.New("resource ownership conflict")
	ErrLeaseHeld         = errors.New("onboarding lease is held by another operation")
	ErrLeaseLost         = errors.New("onboarding lease was lost")
	ErrVaultSealed       = errors.New("Vault is sealed")
)

const (
	StepGitea  = "gitea-repositories"
	StepHarbor = "harbor-project"
	StepVault  = "vault-path-policy"
	StepTekton = "tekton-wiring"
	StepArgoCD = "argocd-application"
)

var OrderedStepNames = []string{StepGitea, StepHarbor, StepVault, StepTekton, StepArgoCD}
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
var memberName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]*[A-Za-z0-9])?$`)
var allowedAnnotations = map[string]bool{"platform.chigaji.dev/owner": true, "platform.chigaji.dev/description": true, "platform.chigaji.dev/support-contact": true}

// ValidateServiceSpec rejects naming and immutable-topology errors before any lease or API call.
func ValidateServiceSpec(s ServiceSpec) error {
	if s.SchemaVersion != CurrentSchemaVersion {
		return fmt.Errorf("unsupported service schema version %d", s.SchemaVersion)
	}
	if err := validateIdentityName("team", s.Identity.Team); err != nil {
		return err
	}
	if err := validateIdentityName("service", s.Identity.Service); err != nil {
		return err
	}
	t, svc := s.Identity.Team, s.Identity.Service
	checks := map[string]string{"app repository": s.Repositories.AppName, "manifests repository": s.Repositories.ManifestsName, "namespace": s.Deployment.Namespace, "Harbor project": s.Registry.Project, "Vault policy": s.Secrets.PolicyName, "Vault role": s.Secrets.RoleName}
	for kind, name := range checks {
		if len(name) > 63 || !dnsLabel.MatchString(name) {
			return fmt.Errorf("%s %q must be a lowercase DNS label of at most 63 characters", kind, name)
		}
	}
	if s.Repositories.AppName != "app-"+svc || s.Repositories.ManifestsName != "manifests-"+svc || s.Repositories.DefaultBranch != "main" {
		return fmt.Errorf("repository settings do not match service identity")
	}
	if s.Registry.Project != t+"-"+svc || strings.TrimSpace(s.Registry.Host) == "" {
		return fmt.Errorf("registry settings do not match service identity")
	}
	if s.Deployment.Namespace != t+"-"+svc || s.Deployment.ManifestPath == "" || s.Deployment.Revision == "" {
		return fmt.Errorf("deployment settings do not match service identity")
	}
	base := "teams/" + t + "/services/" + svc
	if s.Secrets.DataPath != "kv/data/"+base+"/*" || s.Secrets.MetadataPath != "kv/metadata/"+base+"/*" {
		return fmt.Errorf("Vault paths do not match service identity")
	}
	access := "svc-" + t + "-" + svc + "-eso"
	if s.Secrets.PolicyName != access || s.Secrets.RoleName != access || s.Secrets.ServiceAccount != "external-secrets" || s.Secrets.SecretStore != "vault" {
		return fmt.Errorf("Vault/ESO settings do not match service identity")
	}
	if strings.TrimSpace(s.TemplateVersion) == "" {
		return fmt.Errorf("template version is required")
	}
	for _, member := range s.Members {
		if len(member) > 40 || !memberName.MatchString(member) {
			return fmt.Errorf("Gitea member %q has an invalid username", member)
		}
	}
	for key, value := range s.Annotations {
		if !allowedAnnotations[key] {
			return fmt.Errorf("service annotation %q is not allow-listed", key)
		}
		if len(value) > 256 || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("service annotation %q has an invalid value", key)
		}
	}
	return nil
}
func validateIdentityName(kind, name string) error {
	if name == "" || len(name) > 40 || !dnsLabel.MatchString(name) {
		return fmt.Errorf("%s %q must be a lowercase DNS label of at most 40 characters", kind, name)
	}
	reserved := name == "platform-system" || name == "vault" || name == "harbor" || name == "gitea" || name == "argocd" || name == "kyverno" || name == "monitoring" || name == "_platform" || strings.HasPrefix(name, "tekton-") || strings.HasPrefix(name, "kube-")
	if reserved {
		return fmt.Errorf("%s name %q is reserved", kind, name)
	}
	return nil
}

// SpecDigest hashes only immutable, canonical service inputs.
func SpecDigest(s ServiceSpec) (string, error) {
	if err := ValidateServiceSpec(s); err != nil {
		return "", err
	}
	immutable := struct {
		SchemaVersion   int                `json:"schemaVersion"`
		Identity        ServiceIdentity    `json:"identity"`
		Repositories    RepositorySettings `json:"repositories"`
		Registry        RegistrySettings   `json:"registry"`
		Deployment      DeploymentSettings `json:"deployment"`
		Secrets         SecretSettings     `json:"secrets"`
		TemplateVersion string             `json:"templateVersion"`
	}{s.SchemaVersion, s.Identity, s.Repositories, s.Registry, s.Deployment, s.Secrets, s.TemplateVersion}
	b, err := json.Marshal(immutable)
	if err != nil {
		return "", fmt.Errorf("encode immutable service specification: %w", err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// CanonicalizeMutable sorts and deduplicates mutable membership for stable state.
func CanonicalizeMutable(s ServiceSpec) ServiceSpec {
	s.Members = uniqueSorted(s.Members)
	if s.Annotations == nil {
		s.Annotations = map[string]string{}
	}
	return s
}
func uniqueSorted(values []string) []string {
	seen := map[string]struct{}{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" {
			seen[v] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}
