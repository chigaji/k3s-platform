package k8sclient

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestSSAApplierInspectOwnershipAndDrift(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	want := managedWidget(gvr, "one", "cluster-a", "value")
	live := want.Object.DeepCopy()
	live.SetUID("uid-1")
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), live)
	applier, err := NewSSAApplier(client, "platform-cli-test")
	if err != nil {
		t.Fatal(err)
	}
	got, err := applier.Inspect(context.Background(), []ManagedObject{want})
	if err != nil || !got.Complete || !got.Exists || got.Conflict {
		t.Fatalf("inspection=%#v err=%v", got, err)
	}
	drifted := want
	drifted.Object = want.Object.DeepCopy()
	_ = unstructured.SetNestedField(drifted.Object.Object, "different", "spec", "setting")
	got, err = applier.Inspect(context.Background(), []ManagedObject{drifted})
	if err != nil || got.Complete || got.Conflict {
		t.Fatalf("drift inspection=%#v err=%v", got, err)
	}
	foreign := want
	foreign.Object = want.Object.DeepCopy()
	labels := foreign.Object.GetLabels()
	labels["platform.chigaji.dev/cluster-uid"] = "cluster-b"
	foreign.Object.SetLabels(labels)
	got, err = applier.Inspect(context.Background(), []ManagedObject{foreign})
	if err != nil || !got.Conflict {
		t.Fatalf("ownership inspection=%#v err=%v", got, err)
	}
	if err := applier.Delete(context.Background(), []ManagedObject{foreign}); err == nil {
		t.Fatal("foreign object deletion should be refused")
	}
}

func managedWidget(gvr schema.GroupVersionResource, name, cluster, value string) ManagedObject {
	o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.io/v1", "kind": "Widget", "metadata": map[string]any{"name": name, "namespace": "default", "labels": map[string]any{"app.kubernetes.io/managed-by": "platform-cli", "platform.chigaji.dev/team": "team", "platform.chigaji.dev/service": "service", "platform.chigaji.dev/cluster-uid": cluster}}, "spec": map[string]any{"setting": value}}}
	o.SetCreationTimestamp(metav1.Time{})
	return ManagedObject{GVR: gvr, Object: o}
}
