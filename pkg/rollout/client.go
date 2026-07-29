// Package rollout implements the narrow Argo Rollouts day-2 action boundary.
package rollout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/chigaji/platform-cli/pkg/onboarding"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

var ErrNotPaused = errors.New("Argo Rollout is not paused at a promotable step")
var gvr = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}

type Action string

const (
	Promote Action = "promote"
	Abort   Action = "abort"
)

type Result struct {
	Action          Action `json:"action" yaml:"action"`
	Team            string `json:"team" yaml:"team"`
	Service         string `json:"service" yaml:"service"`
	Namespace       string `json:"namespace" yaml:"namespace"`
	Changed         bool   `json:"changed" yaml:"changed"`
	DryRun          bool   `json:"dryRun" yaml:"dryRun"`
	ResourceVersion string `json:"resourceVersion,omitempty" yaml:"resourceVersion,omitempty"`
}

type Client struct{ dynamic dynamic.Interface }

func New(client dynamic.Interface) (*Client, error) {
	if client == nil {
		return nil, fmt.Errorf("Argo Rollouts dynamic client is required")
	}
	return &Client{dynamic: client}, nil
}

func (c *Client) Execute(ctx context.Context, state *onboarding.OnboardingState, action Action, dryRun bool) (Result, error) {
	if state == nil || state.Phase != onboarding.PhaseComplete {
		return Result{}, fmt.Errorf("service onboarding must be complete before rollout actions")
	}
	if action != Promote && action != Abort {
		return Result{}, fmt.Errorf("unsupported rollout action %q", action)
	}
	resource := c.dynamic.Resource(gvr).Namespace(state.Spec.Deployment.Namespace)
	ro, err := resource.Get(ctx, state.Identity.Service, metav1.GetOptions{})
	if err != nil {
		return Result{}, fmt.Errorf("read Argo Rollout %q: %w", state.Identity.Service, err)
	}
	result := Result{Action: action, Team: state.Identity.Team, Service: state.Identity.Service, Namespace: state.Spec.Deployment.Namespace, ResourceVersion: ro.GetResourceVersion(), DryRun: dryRun}
	var specPatch, statusPatch map[string]any
	switch action {
	case Abort:
		aborted, _, _ := unstructured.NestedBool(ro.Object, "status", "abort")
		if aborted {
			return result, nil
		}
		statusPatch = map[string]any{"status": map[string]any{"abort": true}}
	case Promote:
		specPatch, statusPatch = promotionPatches(ro)
		if specPatch == nil && statusPatch == nil {
			return result, ErrNotPaused
		}
	}
	result.Changed = true
	if dryRun {
		return result, nil
	}
	if statusPatch != nil {
		data, _ := json.Marshal(statusPatch)
		updated, patchErr := resource.Patch(ctx, ro.GetName(), types.MergePatchType, data, metav1.PatchOptions{}, "status")
		if patchErr != nil {
			if !apierrors.IsNotFound(patchErr) {
				return Result{}, fmt.Errorf("patch Argo Rollout status")
			}
			// Compatibility fallback for old CRDs without a status subresource.
			merged := mergePatch(specPatch, statusPatch)
			data, _ = json.Marshal(merged)
			updated, patchErr = resource.Patch(ctx, ro.GetName(), types.MergePatchType, data, metav1.PatchOptions{})
			specPatch = nil
		}
		if patchErr != nil {
			return Result{}, fmt.Errorf("patch Argo Rollout")
		}
		result.ResourceVersion = updated.GetResourceVersion()
	}
	if specPatch != nil {
		data, _ := json.Marshal(specPatch)
		updated, patchErr := resource.Patch(ctx, ro.GetName(), types.MergePatchType, data, metav1.PatchOptions{})
		if patchErr != nil {
			return Result{}, fmt.Errorf("unpause Argo Rollout")
		}
		result.ResourceVersion = updated.GetResourceVersion()
	}
	return result, nil
}

func promotionPatches(ro *unstructured.Unstructured) (map[string]any, map[string]any) {
	var specPatch, statusPatch map[string]any
	paused, _, _ := unstructured.NestedBool(ro.Object, "spec", "paused")
	if paused {
		specPatch = map[string]any{"spec": map[string]any{"paused": false}}
	}
	pauses, _, _ := unstructured.NestedSlice(ro.Object, "status", "pauseConditions")
	controllerPause, _, _ := unstructured.NestedBool(ro.Object, "status", "controllerPause")
	if len(pauses) > 0 {
		status := map[string]any{"pauseConditions": nil}
		if controllerPause && isInconclusive(ro) {
			status["controllerPause"] = false
			if next, ok := nextCanaryStep(ro); ok {
				status["currentStepIndex"] = next
			}
		}
		statusPatch = map[string]any{"status": status}
	} else if next, ok := nextCanaryStep(ro); ok {
		statusPatch = map[string]any{"status": map[string]any{"currentStepIndex": next}}
	}
	return specPatch, statusPatch
}

func isInconclusive(ro *unstructured.Unstructured) bool {
	status, _, _ := unstructured.NestedString(ro.Object, "status", "canary", "currentStepAnalysisRunStatus", "status")
	return status == "Inconclusive"
}

func nextCanaryStep(ro *unstructured.Unstructured) (int64, bool) {
	steps, found, _ := unstructured.NestedSlice(ro.Object, "spec", "strategy", "canary", "steps")
	if !found || len(steps) == 0 {
		return 0, false
	}
	index, found, _ := unstructured.NestedInt64(ro.Object, "status", "currentStepIndex")
	if !found {
		index = 0
	}
	if index >= int64(len(steps)) {
		return 0, false
	}
	return index + 1, true
}
func mergePatch(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
