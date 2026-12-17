package platformobjects

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
)

type ArgoCDClient struct{ config Config }

func NewArgoCDClient(config Config) (*ArgoCDClient, error) {
	if config.TraefikNamespace == "" {
		config.TraefikNamespace = "kube-system"
	}
	if config.ArgoCDNamespace == "" {
		config.ArgoCDNamespace = "argocd"
	}
	if err := config.validateArgoCD(); err != nil {
		return nil, err
	}
	return &ArgoCDClient{config: config}, nil
}

func (c *ArgoCDClient) Apply(ctx context.Context, svc onboarding.ServiceSpec, state *onboarding.OnboardingState) (onboarding.StepResult, error) {
	objects := c.objects(svc, state)
	if err := c.config.Applier.Apply(ctx, objects); err != nil {
		return onboarding.StepResult{}, err
	}
	result := resourceResult(objects, state.Generation)
	result.Metadata = map[string]string{"sourcePath": svc.Deployment.ManifestPath, "sourceRevision": svc.Deployment.Revision}
	return result, nil
}
func (c *ArgoCDClient) Inspect(ctx context.Context, svc onboarding.ServiceSpec, state *onboarding.OnboardingState) (onboarding.Completion, error) {
	objects := c.objects(svc, state)
	got, err := c.config.Applier.Inspect(ctx, objects)
	if err != nil {
		return onboarding.Completion{}, err
	}
	if got.Conflict || !got.Complete {
		return onboarding.Completion{Exists: got.Exists, Conflict: got.Conflict, Reason: got.Reason}, nil
	}
	result := resourceResult(objects, state.Generation)
	result.Metadata = map[string]string{"sourcePath": svc.Deployment.ManifestPath, "sourceRevision": svc.Deployment.Revision}
	return onboarding.Completion{Complete: true, Exists: true, Result: result}, nil
}
func (c *ArgoCDClient) Delete(ctx context.Context, svc onboarding.ServiceSpec, state *onboarding.OnboardingState) error {
	objects := c.objects(svc, state)
	// AppProject is shared by every service in the team and is intentionally
	// retained when one service is removed.
	return c.config.Applier.Delete(ctx, objects[1:2])
}

func (c *ArgoCDClient) objects(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) []k8sclient.ManagedObject {
	base := strings.TrimSuffix(c.config.GiteaURL, "/")
	teamRepoPattern := base + "/" + svc.Identity.Team + "/*"
	repo := base + "/" + svc.Identity.Team + "/" + svc.Repositories.ManifestsName + ".git"
	projectLabels := merge(labels(svc, state), map[string]string{"platform.chigaji.dev/service": "team"})
	project := object(gvrAppProjects, "argoproj.io/v1alpha1", "AppProject", c.config.ArgoCDNamespace, "team-"+svc.Identity.Team, projectLabels, map[string]any{
		"description":                "platform-cli tenant boundary for " + svc.Identity.Team,
		"sourceRepos":                []any{teamRepoPattern},
		"destinations":               []any{map[string]any{"server": "https://kubernetes.default.svc", "namespace": svc.Identity.Team + "-*"}},
		"clusterResourceWhitelist":   []any{},
		"namespaceResourceBlacklist": []any{map[string]any{"group": "", "kind": "ResourceQuota"}, map[string]any{"group": "networking.k8s.io", "kind": "NetworkPolicy"}},
	})
	application := object(gvrApplications, "argoproj.io/v1alpha1", "Application", c.config.ArgoCDNamespace, svc.Identity.Team+"-"+svc.Identity.Service, labels(svc, state), map[string]any{
		"project":     "team-" + svc.Identity.Team,
		"source":      map[string]any{"repoURL": repo, "targetRevision": svc.Deployment.Revision, "path": svc.Deployment.ManifestPath},
		"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": svc.Deployment.Namespace},
		"syncPolicy":  map[string]any{"automated": map[string]any{"prune": svc.Deployment.Prune, "selfHeal": svc.Deployment.SelfHeal, "allowEmpty": false}, "syncOptions": []any{"ApplyOutOfSyncOnly=true"}, "retry": map[string]any{"limit": int64(5), "backoff": map[string]any{"duration": "5s", "factor": int64(2), "maxDuration": "3m"}}},
	})
	sharedLabels := map[string]string{"app.kubernetes.io/managed-by": "platform-cli", "platform.chigaji.dev/team": "platform", "platform.chigaji.dev/service": "argocd-repositories", "platform.chigaji.dev/cluster-uid": state.ClusterUID}
	serviceAccount := object(gvrServiceAccounts, "v1", "ServiceAccount", c.config.ArgoCDNamespace, "platform-cli-repo-creds", sharedLabels, nil)
	store := secretStore(c.config.ArgoCDNamespace, "platform-cli-repo-creds", "platform-cli-argocd-repositories", "platform-cli-repo-creds", c.config.VaultAddress, workloadCAConfigMap(c.config.WorkloadCABundle), sharedLabels)
	repoCredential := object(gvrExternalSecrets, "external-secrets.io/v1", "ExternalSecret", c.config.ArgoCDNamespace, "platform-cli-gitea-repo-creds", sharedLabels, map[string]any{
		"refreshInterval": "1h",
		"secretStoreRef":  map[string]any{"name": "platform-cli-repo-creds", "kind": "SecretStore"},
		"target": map[string]any{
			"name":           "platform-cli-gitea-repo-creds",
			"creationPolicy": "Owner",
			"deletionPolicy": "Retain",
			"template": map[string]any{
				"engineVersion": "v2",
				"type":          "Opaque",
				"metadata":      map[string]any{"labels": map[string]any{"argocd.argoproj.io/secret-type": "repo-creds"}},
				"data":          map[string]any{"type": "git", "url": base, "username": "{{ .username }}", "password": "{{ .token }}"},
			},
		},
		"data": []any{map[string]any{"secretKey": "username", "remoteRef": map[string]any{"key": "platform-cli/control-plane/gitea", "property": "username"}}, map[string]any{"secretKey": "token", "remoteRef": map[string]any{"key": "platform-cli/control-plane/gitea", "property": "readToken"}}},
	})
	objects := []k8sclient.ManagedObject{project, application, serviceAccount, store, repoCredential}
	if c.config.WorkloadCABundle != "" {
		u, _ := url.Parse(base)
		objects = append(objects,
			objectWithFields(gvrConfigMaps, "v1", "ConfigMap", c.config.ArgoCDNamespace, "platform-cli-ca", sharedLabels, map[string]any{"data": map[string]any{"ca.crt": c.config.WorkloadCABundle}}),
			objectWithFields(gvrConfigMaps, "v1", "ConfigMap", c.config.ArgoCDNamespace, "argocd-tls-certs-cm", sharedLabels, map[string]any{"data": map[string]any{u.Hostname(): c.config.WorkloadCABundle}}),
		)
	}
	return objects
}

func (c *ArgoCDClient) ApplicationManifest(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) ([]byte, error) {
	objects := c.objects(svc, state)
	if len(objects) < 2 {
		return nil, fmt.Errorf("Argo CD object generation failed")
	}
	return objects[1].Object.MarshalJSON()
}

var _ onboarding.ObjectStepClient = (*ArgoCDClient)(nil)
