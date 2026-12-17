package platformobjects

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
)

type PolicyMode string

const (
	PolicyAudit   PolicyMode = "Audit"
	PolicyEnforce PolicyMode = "Enforce"
)

type SigningPolicyConfig struct {
	Applier    k8sclient.ObjectApplier
	ClusterUID string
	HarborHost string
	PublicKey  string
	Mode       PolicyMode
}

type SigningPolicyClient struct{ config SigningPolicyConfig }

func NewSigningPolicyClient(config SigningPolicyConfig) (*SigningPolicyClient, error) {
	if config.Applier == nil || config.ClusterUID == "" {
		return nil, fmt.Errorf("policy applier and cluster identity are required")
	}
	if config.Mode == "" {
		config.Mode = PolicyAudit
	}
	if config.Mode != PolicyAudit && config.Mode != PolicyEnforce {
		return nil, fmt.Errorf("policy mode must be Audit or Enforce")
	}
	if strings.Contains(config.HarborHost, "://") {
		u, err := url.Parse(config.HarborHost)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid Harbor host")
		}
		config.HarborHost = u.Host
	}
	if config.HarborHost == "" || strings.ContainsAny(config.HarborHost, " /\t\r\n") {
		return nil, fmt.Errorf("Harbor host is required")
	}
	if !strings.Contains(config.PublicKey, "-----BEGIN PUBLIC KEY-----") || !strings.Contains(config.PublicKey, "-----END PUBLIC KEY-----") {
		return nil, fmt.Errorf("Cosign public key must be PEM encoded")
	}
	return &SigningPolicyClient{config: config}, nil
}

func (c *SigningPolicyClient) Object() k8sclient.ManagedObject {
	l := map[string]string{"app.kubernetes.io/managed-by": "platform-cli", "platform.chigaji.dev/team": "platform", "platform.chigaji.dev/service": "policies", "platform.chigaji.dev/cluster-uid": c.config.ClusterUID}
	attestor := []any{map[string]any{"count": int64(1), "entries": []any{map[string]any{"keys": map[string]any{"publicKeys": c.config.PublicKey}}}}}
	verify := map[string]any{
		"imageReferences": []any{c.config.HarborHost + "/*"}, "mutateDigest": c.config.Mode == PolicyEnforce, "verifyDigest": true, "required": true,
		"attestors":    attestor,
		"attestations": []any{map[string]any{"predicateType": "https://slsa.dev/provenance/v1", "attestors": attestor, "conditions": []any{map[string]any{"all": []any{map[string]any{"key": "{{ runDetails.builder.id }}", "operator": "Equals", "value": "platform-cli/tekton"}}}}}},
	}
	spec := map[string]any{
		"background": true, "emitWarning": c.config.Mode == PolicyAudit, "failurePolicy": "Fail",
		// validationFailureAction remains the field used by verifyImages in the
		// Kyverno v1 policy API. The CLI exposes the Audit -> Enforce transition.
		"validationFailureAction": string(c.config.Mode),
		"rules": []any{
			map[string]any{"name": "verify-platform-signature-and-provenance", "match": managedPods(), "exclude": tektonControlPods(), "verifyImages": []any{verify}},
			map[string]any{"name": "require-platform-registry-and-digest", "match": managedPods(), "exclude": tektonControlPods(), "validate": map[string]any{"failureAction": string(c.config.Mode), "message": "images must come from the configured Harbor registry, resolve to a digest, and use the managed pull secret", "pattern": map[string]any{"spec": map[string]any{"imagePullSecrets": []any{map[string]any{"name": "harbor-pull"}}, "containers": []any{map[string]any{"image": c.config.HarborHost + "/*@sha256:*"}}, "=(initContainers)": []any{map[string]any{"image": c.config.HarborHost + "/*@sha256:*"}}}}}},
			map[string]any{"name": "require-container-resources", "match": managedPods(), "exclude": tektonControlPods(), "validate": map[string]any{"failureAction": string(c.config.Mode), "message": "every container must declare CPU and memory requests and limits", "pattern": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"resources": map[string]any{"requests": map[string]any{"cpu": "?*", "memory": "?*"}, "limits": map[string]any{"cpu": "?*", "memory": "?*"}}}}}}}},
		},
	}
	return object(gvrClusterPolicies, "kyverno.io/v1", "ClusterPolicy", "", "platform-require-signed-images", l, spec)
}

func tektonControlPods() map[string]any {
	return map[string]any{"any": []any{
		map[string]any{"resources": map[string]any{"selector": map[string]any{"matchExpressions": []any{map[string]any{"key": "tekton.dev/pipelineRun", "operator": "Exists"}}}}},
		map[string]any{"resources": map[string]any{"selector": map[string]any{"matchExpressions": []any{map[string]any{"key": "platform.chigaji.dev/eventlistener", "operator": "Exists"}}}}},
	}}
}

func managedPods() map[string]any {
	return map[string]any{"any": []any{map[string]any{"resources": map[string]any{"kinds": []any{"Pod"}, "namespaceSelector": map[string]any{"matchLabels": map[string]any{"platform.chigaji.dev/managed": "true"}}}}}}
}

func (c *SigningPolicyClient) Apply(ctx context.Context) error {
	return c.config.Applier.Apply(ctx, []k8sclient.ManagedObject{c.Object()})
}
func (c *SigningPolicyClient) Inspect(ctx context.Context) (k8sclient.ObjectInspection, error) {
	return c.config.Applier.Inspect(ctx, []k8sclient.ManagedObject{c.Object()})
}
func (c *SigningPolicyClient) Delete(ctx context.Context) error {
	return c.config.Applier.Delete(ctx, []k8sclient.ManagedObject{c.Object()})
}
