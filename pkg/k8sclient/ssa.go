package k8sclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

var ErrApplyConflict = errors.New("Kubernetes server-side apply ownership conflict")

type ManagedObject struct {
	GVR    schema.GroupVersionResource
	Object *unstructured.Unstructured
}
type ObjectInspection struct {
	Complete, Exists, Conflict bool
	Reason                     string
}
type ObjectApplier interface {
	Inspect(context.Context, []ManagedObject) (ObjectInspection, error)
	Apply(context.Context, []ManagedObject) error
	Delete(context.Context, []ManagedObject) error
}
type SSAApplier struct {
	client       dynamic.Interface
	fieldManager string
}

func NewSSAApplier(client dynamic.Interface, fieldManager string) (*SSAApplier, error) {
	if client == nil || fieldManager == "" {
		return nil, fmt.Errorf("SSA client and field manager are required")
	}
	return &SSAApplier{client: client, fieldManager: fieldManager}, nil
}
func (a *SSAApplier) resource(o ManagedObject) dynamic.ResourceInterface {
	r := a.client.Resource(o.GVR)
	if ns := o.Object.GetNamespace(); ns != "" {
		return r.Namespace(ns)
	}
	return r
}
func (a *SSAApplier) Inspect(ctx context.Context, objects []ManagedObject) (ObjectInspection, error) {
	out := ObjectInspection{Complete: true}
	for _, want := range objects {
		live, err := a.resource(want).Get(ctx, want.Object.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			out.Complete = false
			continue
		}
		if err != nil {
			return ObjectInspection{}, fmt.Errorf("inspect Kubernetes %s %q", want.Object.GetKind(), want.Object.GetName())
		}
		out.Exists = true
		if !ownedBy(want.Object, live) {
			return ObjectInspection{Exists: true, Conflict: true, Reason: fmt.Sprintf("%s %q has different ownership labels", want.Object.GetKind(), want.Object.GetName())}, nil
		}
		desired := ownedProjection(want.Object)
		actual := ownedProjection(live)
		if !equality.Semantic.DeepDerivative(desired, actual) {
			out.Complete = false
		}
	}
	return out, nil
}
func (a *SSAApplier) Apply(ctx context.Context, objects []ManagedObject) error {
	for _, o := range objects {
		data, err := json.Marshal(o.Object)
		if err != nil {
			return fmt.Errorf("encode Kubernetes %s", o.Object.GetKind())
		}
		force := false
		if _, err := a.resource(o).Patch(ctx, o.Object.GetName(), types.ApplyPatchType, data, metav1.PatchOptions{FieldManager: a.fieldManager, Force: &force}); err != nil {
			if apierrors.IsConflict(err) {
				return fmt.Errorf("%w: %s %q", ErrApplyConflict, o.Object.GetKind(), o.Object.GetName())
			}
			return fmt.Errorf("apply Kubernetes %s %q", o.Object.GetKind(), o.Object.GetName())
		}
	}
	return nil
}
func (a *SSAApplier) Delete(ctx context.Context, objects []ManagedObject) error {
	for i := len(objects) - 1; i >= 0; i-- {
		o := objects[i]
		live, err := a.resource(o).Get(ctx, o.Object.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect Kubernetes %s before deletion", o.Object.GetKind())
		}
		if !ownedBy(o.Object, live) {
			return fmt.Errorf("refusing to delete Kubernetes %s %q with different ownership", o.Object.GetKind(), o.Object.GetName())
		}
		if err := a.resource(o).Delete(ctx, o.Object.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: uidPtr(live.GetUID())}}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete Kubernetes %s %q", o.Object.GetKind(), o.Object.GetName())
		}
	}
	return nil
}
func ownedBy(want, live *unstructured.Unstructured) bool {
	wl, ll := want.GetLabels(), live.GetLabels()
	for _, k := range []string{"app.kubernetes.io/managed-by", "platform.chigaji.dev/team", "platform.chigaji.dev/service", "platform.chigaji.dev/cluster-uid"} {
		if wl[k] == "" || ll[k] != wl[k] {
			return false
		}
	}
	return true
}
func ownedProjection(o *unstructured.Unstructured) map[string]any {
	return map[string]any{"apiVersion": o.GetAPIVersion(), "kind": o.GetKind(), "metadata": map[string]any{"name": o.GetName(), "namespace": o.GetNamespace(), "labels": stringMapAny(o.GetLabels()), "annotations": stringMapAny(o.GetAnnotations())}, "spec": o.Object["spec"], "data": o.Object["data"], "stringData": o.Object["stringData"], "type": o.Object["type"]}
}
func stringMapAny(in map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
func uidPtr(uid types.UID) *types.UID { return &uid }

var _ ObjectApplier = (*SSAApplier)(nil)
