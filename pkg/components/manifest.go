package components

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/restmapper"
)

// ManifestEngine manages the official Tekton Operator distribution exception.
type ManifestEngine interface {
	Apply(context.Context, Distribution, InstallOptions) (InstallResult, error)
	Status(context.Context, Distribution) (Status, error)
	Uninstall(context.Context, Distribution, UninstallOptions) error
}

// KubernetesManifestEngine applies checksum-pinned upstream objects with SSA.
type KubernetesManifestEngine struct {
	clients *k8sclient.Clients
	http    *http.Client
}

func NewKubernetesManifestEngine(clients *k8sclient.Clients) (*KubernetesManifestEngine, error) {
	if clients == nil || clients.Typed == nil || clients.Dynamic == nil || clients.Discovery == nil {
		return nil, fmt.Errorf("manifest installer requires complete Kubernetes clients")
	}
	return &KubernetesManifestEngine{clients: clients, http: &http.Client{Timeout: 2 * time.Minute}}, nil
}

func (e *KubernetesManifestEngine) load(ctx context.Context, dist Distribution, opts InstallOptions) ([]byte, error) {
	location := dist.Manifest
	for _, source := range opts.Values {
		if source.Name == string(dist.Name) && source.Path != "" {
			location = source.Path
			break
		}
	}
	var raw []byte
	var err error
	if strings.HasPrefix(location, "https://") {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		response, reqErr := e.http.Do(req)
		if reqErr != nil {
			return nil, fmt.Errorf("download pinned Tekton manifest: %w", reqErr)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("download pinned Tekton manifest: HTTP %d", response.StatusCode)
		}
		raw, err = io.ReadAll(io.LimitReader(response.Body, 8<<20))
	} else {
		raw, err = os.ReadFile(location)
	}
	if err != nil {
		return nil, fmt.Errorf("read pinned Tekton manifest: %w", err)
	}
	actual := fmt.Sprintf("%x", sha256.Sum256(raw))
	if actual != dist.Digest {
		return nil, fmt.Errorf("pinned Tekton manifest digest mismatch")
	}
	return raw, nil
}

func decodeObjects(raw []byte) ([]*unstructured.Unstructured, error) {
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	var objects []*unstructured.Unstructured
	for {
		var value map[string]any
		if err := decoder.Decode(&value); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode upstream manifest: %w", err)
		}
		if len(value) == 0 {
			continue
		}
		objects = append(objects, &unstructured.Unstructured{Object: value})
	}
	return objects, nil
}

func (e *KubernetesManifestEngine) mapper() (meta.RESTMapper, error) {
	resources, err := restmapper.GetAPIGroupResources(e.clients.Discovery)
	if err != nil {
		return nil, fmt.Errorf("discover APIs for Tekton install: %w", err)
	}
	return restmapper.NewDiscoveryRESTMapper(resources), nil
}

func (e *KubernetesManifestEngine) applyObject(ctx context.Context, mapper meta.RESTMapper, object *unstructured.Unstructured, dryRun bool) error {
	mapping, err := mapper.RESTMapping(object.GroupVersionKind().GroupKind(), object.GroupVersionKind().Version)
	if err != nil {
		return fmt.Errorf("map %s %s: %w", object.GetKind(), object.GetName(), err)
	}
	resource := e.clients.Dynamic.Resource(mapping.Resource)
	var target interface {
		Patch(context.Context, string, types.PatchType, []byte, metav1.PatchOptions, ...string) (*unstructured.Unstructured, error)
	}
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		target = resource.Namespace(object.GetNamespace())
	} else {
		target = resource
	}
	payload, err := json.Marshal(object.Object)
	if err != nil {
		return err
	}
	force := true
	patchOpts := metav1.PatchOptions{FieldManager: "platform-cli", Force: &force}
	if dryRun {
		patchOpts.DryRun = []string{metav1.DryRunAll}
	}
	_, err = target.Patch(ctx, object.GetName(), types.ApplyPatchType, payload, patchOpts)
	if err != nil {
		return fmt.Errorf("apply %s %s: %w", object.GetKind(), object.GetName(), err)
	}
	return nil
}

func (e *KubernetesManifestEngine) Apply(ctx context.Context, dist Distribution, opts InstallOptions) (InstallResult, error) {
	raw, err := e.load(ctx, dist, opts)
	if err != nil {
		return InstallResult{}, err
	}
	objects, err := decodeObjects(raw)
	if err != nil {
		return InstallResult{}, err
	}
	for _, object := range objects {
		if err := rewriteImageFields(object.Object, nil); err != nil {
			return InstallResult{}, fmt.Errorf("validate Tekton manifest images: %w", err)
		}
	}
	mapper, err := e.mapper()
	if err != nil {
		return InstallResult{}, err
	}
	// Namespaces and CRDs must exist before namespaced/operator resources.
	for _, object := range objects {
		if object.GetKind() != "Namespace" && object.GetKind() != "CustomResourceDefinition" {
			continue
		}
		if err := e.applyObject(ctx, mapper, object, opts.DryRun); err != nil {
			return InstallResult{}, err
		}
	}
	if !opts.DryRun {
		// Discovery may need a moment to observe newly established CRDs.
		time.Sleep(500 * time.Millisecond)
	}
	mapper, err = e.mapper()
	if err != nil {
		return InstallResult{}, err
	}
	for _, object := range objects {
		if object.GetKind() == "Namespace" || object.GetKind() == "CustomResourceDefinition" {
			continue
		}
		if err := e.applyObject(ctx, mapper, object, opts.DryRun); err != nil {
			return InstallResult{}, err
		}
	}
	if !opts.DryRun {
		profile, err := tektonProfile(opts.Set)
		if err != nil {
			return InstallResult{}, err
		}
		prunerKeep, err := tektonPrunerKeep(opts.Set)
		if err != nil {
			return InstallResult{}, err
		}
		config := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "operator.tekton.dev/v1alpha1", "kind": "TektonConfig",
			"metadata": map[string]any{"name": "config"},
			"spec": map[string]any{
				"profile": profile, "targetNamespace": "tekton-pipelines",
				"pruner": map[string]any{
					"disabled": false, "schedule": "0 8 * * *", "resources": []any{"taskrun", "pipelinerun"},
					"keep": int64(prunerKeep), "prune-per-resource": true,
				},
			},
		}}
		if err := wait.PollUntilContextTimeout(ctx, time.Second, opts.Timeout, true, func(context.Context) (bool, error) {
			mapper, err = e.mapper()
			if err != nil {
				return false, nil
			}
			_, mapErr := mapper.RESTMapping(config.GroupVersionKind().GroupKind(), config.GroupVersionKind().Version)
			return mapErr == nil, nil
		}); err != nil {
			return InstallResult{}, fmt.Errorf("wait for TektonConfig API discovery: %w", err)
		}
		if err := e.applyObject(ctx, mapper, config, false); err != nil {
			return InstallResult{}, err
		}
	}
	ready := opts.DryRun
	if !opts.DryRun {
		waitErr := wait.PollUntilContextTimeout(ctx, 2*time.Second, opts.Timeout, true, func(poll context.Context) (bool, error) {
			status, statusErr := e.Status(poll, dist)
			return status.Ready, statusErr
		})
		if waitErr != nil {
			return InstallResult{}, fmt.Errorf("wait for Tekton Operator readiness: %w", waitErr)
		}
		ready = true
	}
	return InstallResult{Name: dist.Name, Changed: true, Version: dist.Version, Namespace: dist.Namespace,
		Ready: ready, ObservedAt: time.Now().UTC()}, nil
}

func (e *KubernetesManifestEngine) Status(ctx context.Context, dist Distribution) (Status, error) {
	deployment, err := e.clients.Typed.AppsV1().Deployments(dist.Namespace).Get(ctx, "tekton-operator", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return Status{Name: dist.Name, Reason: "Tekton Operator deployment not found", ObservedAt: time.Now().UTC()}, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("inspect Tekton Operator deployment: %w", err)
	}
	operatorReady := deployment.Status.AvailableReplicas > 0 && deployment.Status.AvailableReplicas == deployment.Status.Replicas
	configResource := e.clients.Dynamic.Resource(schema.GroupVersionResource{Group: "operator.tekton.dev", Version: "v1alpha1", Resource: "tektonconfigs"})
	config, configErr := configResource.Get(ctx, "config", metav1.GetOptions{})
	if apierrors.IsNotFound(configErr) {
		return Status{Name: dist.Name, Installed: true, Version: dist.Version, Reason: "TektonConfig not found", ObservedAt: time.Now().UTC()}, nil
	}
	if configErr != nil {
		return Status{}, fmt.Errorf("inspect TektonConfig: %w", configErr)
	}
	configReady := conditionTrue(config.Object, "Ready")
	crdsReady := true
	crdResource := e.clients.Dynamic.Resource(schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"})
	crdNames := []string{"pipelines.tekton.dev", "eventlisteners.triggers.tekton.dev"}
	profile, _, _ := unstructured.NestedString(config.Object, "spec", "profile")
	if profile == "lite" {
		crdNames = crdNames[:1]
	}
	for _, name := range crdNames {
		crd, crdErr := crdResource.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(crdErr) {
			crdsReady = false
			continue
		}
		if crdErr != nil {
			return Status{}, fmt.Errorf("inspect Tekton CRD readiness: %w", crdErr)
		}
		crdsReady = crdsReady && conditionTrue(crd.Object, "Established")
	}
	ready := operatorReady && configReady && crdsReady
	return Status{Name: dist.Name, Installed: true, Version: dist.Version, Ready: ready,
		Reason: fmt.Sprintf("operator=%t config=%t APIs=%t", operatorReady, configReady, crdsReady), ObservedAt: time.Now().UTC()}, nil
}

func tektonProfile(set map[string]string) (string, error) {
	profile := "all"
	if configured := set["tekton.profile"]; configured != "" {
		profile = configured
	}
	switch profile {
	case "all", "basic", "lite":
		return profile, nil
	default:
		return "", fmt.Errorf("unsupported Tekton profile %q; use all, basic, or lite", profile)
	}
}

func tektonPrunerKeep(set map[string]string) (int, error) {
	keep := 10
	if configured := set["tekton.pruner.keep"]; configured != "" {
		parsed, err := strconv.Atoi(configured)
		if err != nil || parsed < 1 {
			return 0, fmt.Errorf("tekton.pruner.keep must be a positive integer")
		}
		keep = parsed
	}
	return keep, nil
}

func conditionTrue(object map[string]any, conditionType string) bool {
	conditions, found, _ := unstructured.NestedSlice(object, "status", "conditions")
	if !found {
		return false
	}
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if ok && condition["type"] == conditionType && condition["status"] == "True" {
			return true
		}
	}
	return false
}

func (e *KubernetesManifestEngine) Uninstall(ctx context.Context, dist Distribution, _ UninstallOptions) error {
	resource := e.clients.Dynamic.Resource(schema.GroupVersionResource{Group: "operator.tekton.dev", Version: "v1alpha1", Resource: "tektonconfigs"})
	err := resource.Delete(ctx, "config", metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete TektonConfig: %w", err)
	}
	raw, err := e.load(ctx, dist, InstallOptions{})
	if err != nil {
		return err
	}
	objects, err := decodeObjects(raw)
	if err != nil {
		return err
	}
	mapper, err := e.mapper()
	if err != nil {
		return err
	}
	for index := len(objects) - 1; index >= 0; index-- {
		object := objects[index]
		mapping, mapErr := mapper.RESTMapping(object.GroupVersionKind().GroupKind(), object.GroupVersionKind().Version)
		if mapErr != nil {
			return fmt.Errorf("map %s %s for uninstall: %w", object.GetKind(), object.GetName(), mapErr)
		}
		resource := e.clients.Dynamic.Resource(mapping.Resource)
		var target interface {
			Delete(context.Context, string, metav1.DeleteOptions, ...string) error
		}
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			target = resource.Namespace(object.GetNamespace())
		} else {
			target = resource
		}
		if deleteErr := target.Delete(ctx, object.GetName(), metav1.DeleteOptions{}); deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			return fmt.Errorf("delete %s %s: %w", object.GetKind(), object.GetName(), deleteErr)
		}
	}
	return nil
}
