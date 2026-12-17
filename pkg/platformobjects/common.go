// Package platformobjects generates and reconciles the per-service Kubernetes
// resources which connect ESO, Tekton, Gitea, Argo CD, and Kyverno.
package platformobjects

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type Images struct {
	Git         string `json:"git" yaml:"git"`
	Buildkit    string `json:"buildkit" yaml:"buildkit"`
	Trivy       string `json:"trivy" yaml:"trivy"`
	Cosign      string `json:"cosign" yaml:"cosign"`
	Interceptor string `json:"interceptor" yaml:"interceptor"`
}

type Config struct {
	Applier              k8sclient.ObjectApplier
	GiteaURL             string
	VaultAddress         string
	WorkloadCABundle     string
	WebhookHost          string
	WebhookTLSSecret     string
	WebhookTLSIssuer     string
	WebhookTLSIssuerKind string
	IngressClassName     string
	IngressProvider      string
	IngressNamespace     string
	TraefikNamespace     string
	ArgoCDNamespace      string
	PipelineRunRetention int
	PromotionRetries     int
	// AllowInsecureRegistry is a development-only escape hatch for local
	// HTTP endpoints and registries. Production sites leave it false.
	AllowInsecureRegistry bool
	Images                Images
}

func (c Config) validateTekton() error {
	if c.Applier == nil {
		return fmt.Errorf("Kubernetes object applier is required")
	}
	for name, raw := range map[string]string{"Gitea URL": c.GiteaURL, "Vault address": c.VaultAddress} {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !(c.AllowInsecureRegistry && u.Scheme == "http")) {
			return fmt.Errorf("%s must be an absolute HTTPS URL", name)
		}
	}
	if c.WebhookHost == "" || strings.ContainsAny(c.WebhookHost, "/: ") || c.WebhookTLSSecret == "" {
		return fmt.Errorf("webhook host and TLS secret are required")
	}
	if c.TraefikNamespace == "" {
		c.TraefikNamespace = "kube-system"
	}
	if c.ArgoCDNamespace == "" {
		c.ArgoCDNamespace = "argocd"
	}
	for name, image := range map[string]string{"git": c.Images.Git, "buildkit": c.Images.Buildkit, "trivy": c.Images.Trivy, "cosign": c.Images.Cosign, "interceptor": c.Images.Interceptor} {
		parts := strings.Split(image, "@sha256:")
		if len(parts) != 2 || parts[0] == "" || len(parts[1]) != 64 {
			return fmt.Errorf("%s image must be pinned by sha256 digest", name)
		}
	}
	return nil
}

func (c Config) validateArgoCD() error {
	if c.Applier == nil {
		return fmt.Errorf("Kubernetes object applier is required")
	}
	u, err := url.Parse(c.GiteaURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(c.AllowInsecureRegistry && u.Scheme == "http")) {
		return fmt.Errorf("Gitea URL must be an absolute HTTPS URL")
	}
	if c.ArgoCDNamespace == "" {
		return fmt.Errorf("Argo CD namespace is required")
	}
	return nil
}

func labels(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) map[string]string {
	return map[string]string{
		"app.kubernetes.io/managed-by":     "platform-cli",
		"platform.chigaji.dev/team":        svc.Identity.Team,
		"platform.chigaji.dev/service":     svc.Identity.Service,
		"platform.chigaji.dev/cluster-uid": state.ClusterUID,
	}
}

func object(gvr schema.GroupVersionResource, apiVersion, kind, namespace, name string, labels map[string]string, spec map[string]any) k8sclient.ManagedObject {
	o := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels":    stringAny(labels),
		},
	}}
	if namespace == "" {
		delete(o.Object["metadata"].(map[string]any), "namespace")
	}
	if spec != nil {
		o.Object["spec"] = spec
	}
	return k8sclient.ManagedObject{GVR: gvr, Object: o}
}

// objectWithFields builds resources such as Role and RoleBinding whose payload
// fields live at the top level rather than under spec.
func objectWithFields(gvr schema.GroupVersionResource, apiVersion, kind, namespace, name string, labels map[string]string, fields map[string]any) k8sclient.ManagedObject {
	o := object(gvr, apiVersion, kind, namespace, name, labels, nil)
	for key, value := range fields {
		o.Object.Object[key] = value
	}
	return o
}

func stringAny(in map[string]string) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func resourceResult(objects []k8sclient.ManagedObject, generation int64) onboarding.StepResult {
	result := onboarding.StepResult{Resources: map[string]onboarding.ResourceRef{}, ObservedGeneration: generation}
	for _, item := range objects {
		key := strings.ToLower(item.Object.GetKind()) + "/" + item.Object.GetName()
		result.Resources[key] = onboarding.ResourceRef{System: "kubernetes", Kind: item.Object.GetKind(), Namespace: item.Object.GetNamespace(), Name: item.Object.GetName()}
	}
	return result
}

var (
	gvrNamespaces          = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	gvrServiceAccounts     = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
	gvrServices            = schema.GroupVersionResource{Version: "v1", Resource: "services"}
	gvrConfigMaps          = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	gvrRoles               = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}
	gvrRoleBindings        = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}
	gvrClusterRoles        = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	gvrClusterRoleBindings = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
	gvrDeployments         = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	gvrIngresses           = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}
	gvrNetworkPolicies     = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}
	gvrSecretStores        = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "secretstores"}
	gvrExternalSecrets     = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
	gvrPipelines           = schema.GroupVersionResource{Group: "tekton.dev", Version: "v1", Resource: "pipelines"}
	gvrTriggerBindings     = schema.GroupVersionResource{Group: "triggers.tekton.dev", Version: "v1beta1", Resource: "triggerbindings"}
	gvrTriggerTemplates    = schema.GroupVersionResource{Group: "triggers.tekton.dev", Version: "v1beta1", Resource: "triggertemplates"}
	gvrEventListeners      = schema.GroupVersionResource{Group: "triggers.tekton.dev", Version: "v1beta1", Resource: "eventlisteners"}
	gvrAppProjects         = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "appprojects"}
	gvrApplications        = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	gvrClusterPolicies     = schema.GroupVersionResource{Group: "kyverno.io", Version: "v1", Resource: "clusterpolicies"}
	gvrMiddlewares         = schema.GroupVersionResource{Group: "traefik.io", Version: "v1alpha1", Resource: "middlewares"}
	gvrCertificates        = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
)

// ClusterPolicyGVR is exported for the production onboarding readiness gate.
func ClusterPolicyGVR() schema.GroupVersionResource { return gvrClusterPolicies }
