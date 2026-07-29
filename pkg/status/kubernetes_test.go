package status

import (
	"context"
	"testing"
	"time"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
)

func statusObject(apiVersion, kind, namespace, name string, object map[string]any) *unstructured.Unstructured {
	item := &unstructured.Unstructured{Object: object}
	item.SetAPIVersion(apiVersion)
	item.SetKind(kind)
	item.SetNamespace(namespace)
	item.SetName(name)
	return item
}

func statusState() *onboarding.OnboardingState {
	return &onboarding.OnboardingState{
		Identity: onboarding.ServiceIdentity{Team: "payments", Service: "ledger"},
		Phase:    onboarding.PhaseComplete,
		Spec: onboarding.ServiceSpec{Deployment: onboarding.DeploymentSettings{
			Namespace: "payments-ledger",
		}},
	}
}

func TestServiceAggregatesControllerAndRuntimeHealth(t *testing.T) {
	labels := map[string]string{"platform.chigaji.dev/team": "payments", "platform.chigaji.dev/service": "ledger"}
	pipeline := statusObject("tekton.dev/v1", "PipelineRun", "payments-ledger", "build-1", map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"platform.chigaji.dev/team": "payments", "platform.chigaji.dev/service": "ledger"}},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Succeeded", "status": "True", "reason": "Succeeded"}}},
	})
	pipeline.SetLabels(labels)
	pipeline.SetCreationTimestamp(metav1.NewTime(time.Date(2026, 7, 27, 1, 0, 0, 0, time.UTC)))
	application := statusObject("argoproj.io/v1alpha1", "Application", "argocd", "payments-ledger", map[string]any{
		"status": map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "Synced"}},
	})
	rollout := statusObject("argoproj.io/v1alpha1", "Rollout", "payments-ledger", "ledger", map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Healthy", "status": "True", "reason": "Available"}}},
	})
	report := statusObject("wgpolicyk8s.io/v1alpha2", "PolicyReport", "payments-ledger", "report", map[string]any{
		"results": []any{map[string]any{"policy": "platform-require-signed-images", "result": "pass"}},
	})
	listKinds := map[schema.GroupVersionResource]string{
		pipelineRunsGVR:  "PipelineRunList",
		applicationsGVR:  "ApplicationList",
		rolloutsGVR:      "RolloutList",
		policyReportsGVR: "PolicyReportList",
	}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, pipeline, application, rollout, report)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ledger-1", Namespace: "payments-ledger"}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	reader, err := NewKubernetesReader(&k8sclient.Clients{Typed: kubernetesfake.NewSimpleClientset(pod), Dynamic: dynamicClient}, "argocd")
	if err != nil {
		t.Fatal(err)
	}
	reader.now = func() time.Time { return time.Date(2026, 7, 27, 2, 0, 0, 0, time.UTC) }
	got := reader.Service(context.Background(), statusState())
	for name, conditions := range map[string][]Condition{
		"build": got.Build, "gitops": got.GitOps, "rollout": got.Rollout, "runtime": got.Runtime, "policy": got.Policy,
	} {
		for _, condition := range conditions {
			if condition.Status != "True" {
				t.Errorf("%s condition = %#v, want True", name, condition)
			}
		}
	}
	if !got.ObservedAt.Equal(reader.now()) {
		t.Fatalf("ObservedAt = %v", got.ObservedAt)
	}
}

func TestServiceReportsMissingOptionalResourcesAsUnknown(t *testing.T) {
	listKinds := map[schema.GroupVersionResource]string{
		pipelineRunsGVR: "PipelineRunList", policyReportsGVR: "PolicyReportList",
	}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	reader, _ := NewKubernetesReader(&k8sclient.Clients{Typed: kubernetesfake.NewSimpleClientset(), Dynamic: dynamicClient}, "argocd")
	got := reader.Service(context.Background(), statusState())
	if got.Build[0].Status != "Unknown" || got.GitOps[0].Status != "Unknown" || got.Rollout[0].Status != "Unknown" || got.Runtime[0].Status != "Unknown" || got.Policy[0].Status != "Unknown" {
		t.Fatalf("missing resources should be Unknown: %#v", got)
	}
}
