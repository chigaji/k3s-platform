package rollout

import (
	"context"
	"errors"
	"testing"

	"github.com/chigaji/platform-cli/pkg/onboarding"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func rolloutState() *onboarding.OnboardingState {
	return &onboarding.OnboardingState{
		Identity: onboarding.ServiceIdentity{Team: "payments", Service: "ledger"},
		Phase:    onboarding.PhaseComplete,
		Spec: onboarding.ServiceSpec{Deployment: onboarding.DeploymentSettings{
			Namespace: "payments-ledger",
		}},
	}
}

func rolloutObject() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Rollout",
		"metadata": map[string]any{
			"name": "ledger", "namespace": "payments-ledger",
		},
		"spec": map[string]any{"strategy": map[string]any{"canary": map[string]any{
			"steps": []any{map[string]any{"pause": map[string]any{}}, map[string]any{"setWeight": int64(100)}},
		}}},
		"status": map[string]any{
			"currentStepIndex": int64(0),
			"pauseConditions":  []any{map[string]any{"reason": "CanaryPauseStep"}},
			"controllerPause":  true,
			"canary": map[string]any{"currentStepAnalysisRunStatus": map[string]any{
				"status": "Inconclusive",
			}},
		},
	}}
}

func TestPromoteClearsPauseAndAdvancesStep(t *testing.T) {
	dynamicClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), rolloutObject())
	client, err := New(dynamicClient)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Execute(context.Background(), rolloutState(), Promote, false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed {
		t.Fatal("promote did not report a change")
	}
	got, err := dynamicClient.Resource(gvr).Namespace("payments-ledger").Get(context.Background(), "ledger", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pauses, _, _ := unstructured.NestedSlice(got.Object, "status", "pauseConditions")
	step, _, _ := unstructured.NestedInt64(got.Object, "status", "currentStepIndex")
	if pauses != nil || step != 1 {
		t.Fatalf("promoted status pauseConditions=%#v currentStepIndex=%d", pauses, step)
	}
}

func TestAbortIsIdempotentAndDryRunDoesNotPatch(t *testing.T) {
	object := rolloutObject()
	dynamicClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), object)
	client, _ := New(dynamicClient)
	result, err := client.Execute(context.Background(), rolloutState(), Abort, true)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || !result.DryRun {
		t.Fatalf("dry-run result = %#v", result)
	}
	got, _ := dynamicClient.Resource(gvr).Namespace("payments-ledger").Get(context.Background(), "ledger", metav1.GetOptions{})
	if aborted, _, _ := unstructured.NestedBool(got.Object, "status", "abort"); aborted {
		t.Fatal("dry-run mutated rollout")
	}
	result, err = client.Execute(context.Background(), rolloutState(), Abort, false)
	if err != nil || !result.Changed {
		t.Fatalf("abort result=%#v err=%v", result, err)
	}
	result, err = client.Execute(context.Background(), rolloutState(), Abort, false)
	if err != nil || result.Changed {
		t.Fatalf("second abort result=%#v err=%v", result, err)
	}
}

func TestPromoteRejectsUnpausedRollout(t *testing.T) {
	object := rolloutObject()
	_ = unstructured.SetNestedSlice(object.Object, []any{}, "status", "pauseConditions")
	_ = unstructured.SetNestedField(object.Object, int64(2), "status", "currentStepIndex")
	dynamicClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), object)
	client, _ := New(dynamicClient)
	_, err := client.Execute(context.Background(), rolloutState(), Promote, false)
	if !errors.Is(err, ErrNotPaused) {
		t.Fatalf("promote error = %v, want ErrNotPaused", err)
	}
}
