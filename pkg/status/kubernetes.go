package status

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	pipelineRunsGVR  = schema.GroupVersionResource{Group: "tekton.dev", Version: "v1", Resource: "pipelineruns"}
	applicationsGVR  = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	rolloutsGVR      = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
	policyReportsGVR = schema.GroupVersionResource{Group: "wgpolicyk8s.io", Version: "v1alpha2", Resource: "policyreports"}
)

// KubernetesReader normalizes live controller state without depending on CRD
// Go types, keeping status usable across supported controller patch releases.
type KubernetesReader struct {
	clients       *k8sclient.Clients
	argoNamespace string
	now           func() time.Time
}

func NewKubernetesReader(clients *k8sclient.Clients, argoNamespace string) (*KubernetesReader, error) {
	if clients == nil || clients.Typed == nil || clients.Dynamic == nil {
		return nil, fmt.Errorf("status Kubernetes clients are required")
	}
	if argoNamespace == "" {
		argoNamespace = "argocd"
	}
	return &KubernetesReader{clients: clients, argoNamespace: argoNamespace, now: func() time.Time { return time.Now().UTC() }}, nil
}

func (r *KubernetesReader) Service(ctx context.Context, state *onboarding.OnboardingState) ServiceStatus {
	result := ServiceStatus{Identity: state.Identity, Phase: state.Phase, ObservedAt: r.now()}
	result.Build = []Condition{r.build(ctx, state)}
	result.GitOps = r.gitOps(ctx, state)
	result.Rollout = []Condition{r.rollout(ctx, state)}
	result.Runtime = []Condition{r.runtime(ctx, state)}
	result.Policy = []Condition{r.policy(ctx, state)}
	return result
}

func (r *KubernetesReader) build(ctx context.Context, state *onboarding.OnboardingState) Condition {
	items, err := r.clients.Dynamic.Resource(pipelineRunsGVR).Namespace(state.Spec.Deployment.Namespace).List(ctx, metav1.ListOptions{LabelSelector: serviceSelector(state.Identity)})
	if err != nil {
		return unknown("Build", "ReadFailed", "PipelineRun status is unavailable")
	}
	if len(items.Items) == 0 {
		return unknown("Build", "NotFound", "no PipelineRun has been created")
	}
	sort.Slice(items.Items, func(i, j int) bool {
		return items.Items[i].GetCreationTimestamp().After(items.Items[j].GetCreationTimestamp().Time)
	})
	return objectCondition("Build", &items.Items[0], "Succeeded")
}

func (r *KubernetesReader) gitOps(ctx context.Context, state *onboarding.OnboardingState) []Condition {
	name := state.Identity.Team + "-" + state.Identity.Service
	app, err := r.clients.Dynamic.Resource(applicationsGVR).Namespace(r.argoNamespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return []Condition{unknown("GitOps", "NotFound", "Argo CD Application is absent")}
	}
	if err != nil {
		return []Condition{unknown("GitOps", "ReadFailed", "Argo CD Application status is unavailable")}
	}
	health, _, _ := unstructured.NestedString(app.Object, "status", "health", "status")
	healthMessage, _, _ := unstructured.NestedString(app.Object, "status", "health", "message")
	sync, _, _ := unstructured.NestedString(app.Object, "status", "sync", "status")
	return []Condition{{Type: "Health", Status: normalizeStatus(health, "Healthy"), Reason: health, Message: bounded(healthMessage)}, {Type: "Sync", Status: normalizeStatus(sync, "Synced"), Reason: sync}}
}

func (r *KubernetesReader) rollout(ctx context.Context, state *onboarding.OnboardingState) Condition {
	ro, err := r.clients.Dynamic.Resource(rolloutsGVR).Namespace(state.Spec.Deployment.Namespace).Get(ctx, state.Identity.Service, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return unknown("Rollout", "NotFound", "service does not currently use an Argo Rollout")
	}
	if err != nil {
		return unknown("Rollout", "ReadFailed", "Argo Rollout status is unavailable")
	}
	if aborted, _, _ := unstructured.NestedBool(ro.Object, "status", "abort"); aborted {
		return Condition{Type: "Rollout", Status: "False", Reason: "Aborted"}
	}
	if pauses, _, _ := unstructured.NestedSlice(ro.Object, "status", "pauseConditions"); len(pauses) > 0 {
		return Condition{Type: "Rollout", Status: "Unknown", Reason: "Paused", Message: fmt.Sprintf("%d pause condition(s)", len(pauses))}
	}
	return objectCondition("Rollout", ro, "Healthy")
}

func (r *KubernetesReader) runtime(ctx context.Context, state *onboarding.OnboardingState) Condition {
	pods, err := r.clients.Typed.CoreV1().Pods(state.Spec.Deployment.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return unknown("Runtime", "ReadFailed", "Pod status is unavailable")
	}
	if len(pods.Items) == 0 {
		return unknown("Runtime", "NotFound", "no workload Pods exist")
	}
	ready := 0
	for i := range pods.Items {
		if podReady(&pods.Items[i]) {
			ready++
		}
	}
	statusValue := "False"
	if ready == len(pods.Items) {
		statusValue = "True"
	}
	return Condition{Type: "Runtime", Status: statusValue, Reason: "PodReadiness", Message: fmt.Sprintf("%d/%d Pods ready", ready, len(pods.Items))}
}

func (r *KubernetesReader) policy(ctx context.Context, state *onboarding.OnboardingState) Condition {
	reports, err := r.clients.Dynamic.Resource(policyReportsGVR).Namespace(state.Spec.Deployment.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return unknown("Policy", "ReadFailed", "PolicyReport status is unavailable")
	}
	failures, total := 0, 0
	for _, report := range reports.Items {
		results, _, _ := unstructured.NestedSlice(report.Object, "results")
		for _, raw := range results {
			item, ok := raw.(map[string]any)
			if !ok || fmt.Sprint(item["policy"]) != "platform-require-signed-images" {
				continue
			}
			total++
			switch strings.ToLower(fmt.Sprint(item["result"])) {
			case "fail", "error", "warn":
				failures++
			}
		}
	}
	if total == 0 {
		return unknown("Policy", "NoResults", "no image-verification PolicyReport results")
	}
	value := "True"
	if failures > 0 {
		value = "False"
	}
	return Condition{Type: "Policy", Status: value, Reason: "PolicyReport", Message: fmt.Sprintf("%d/%d failing results", failures, total)}
}

func objectCondition(kind string, object *unstructured.Unstructured, successReason string) Condition {
	conditions, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
	if len(conditions) == 0 {
		return unknown(kind, "Pending", kind+" has no reported condition")
	}
	condition, _ := conditions[len(conditions)-1].(map[string]any)
	statusValue := fmt.Sprint(condition["status"])
	reason := fmt.Sprint(condition["reason"])
	if reason == "<nil>" || reason == "" {
		reason = successReason
	}
	return Condition{Type: kind, Status: statusValue, Reason: reason, Message: bounded(fmt.Sprint(condition["message"]))}
}
func serviceSelector(id onboarding.ServiceIdentity) string {
	return "platform.chigaji.dev/team=" + id.Team + ",platform.chigaji.dev/service=" + id.Service
}
func unknown(kind, reason, message string) Condition {
	return Condition{Type: kind, Status: "Unknown", Reason: reason, Message: message}
}
func normalizeStatus(value, success string) string {
	if value == success {
		return "True"
	}
	if value == "" || value == "Unknown" || value == "Progressing" || value == "Suspended" {
		return "Unknown"
	}
	return "False"
}
func bounded(value string) string {
	if value == "<nil>" {
		return ""
	}
	if len(value) > 256 {
		return value[:256]
	}
	return value
}
func podReady(pod *corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}
