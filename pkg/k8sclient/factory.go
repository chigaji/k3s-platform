package k8sclient

import (
	"context"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// ClientFactory loads an existing kubeconfig. It has no provisioning fallback.
type ClientFactory struct{}

// NewFactory returns the production Kubernetes client factory.
func NewFactory() Factory { return &ClientFactory{} }

func (f *ClientFactory) Build(_ context.Context, opts Options) (*Clients, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.Kubeconfig != "" {
		rules.ExplicitPath = opts.Kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: opts.Context}
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("no reachable kubeconfig found; point --kubeconfig at a valid cluster config: %w", err)
	}
	if opts.QPS > 0 {
		config.QPS = opts.QPS
	}
	if opts.Burst > 0 {
		config.Burst = opts.Burst
	}
	if opts.Timeout > 0 {
		config.Timeout = opts.Timeout
	}
	typed, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("construct typed Kubernetes client: %w", err)
	}
	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("construct dynamic Kubernetes client: %w", err)
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("construct Kubernetes discovery client: %w", err)
	}
	return &Clients{Typed: typed, Dynamic: dynamicClient, Discovery: discoveryClient, RESTConfig: config}, nil
}

func (f *ClientFactory) Preflight(ctx context.Context, clients *Clients) (ClusterInfo, error) {
	if clients == nil || clients.Typed == nil || clients.Discovery == nil || clients.RESTConfig == nil {
		return ClusterInfo{}, fmt.Errorf("Kubernetes clients are incomplete")
	}
	version, err := clients.Discovery.ServerVersion()
	if err != nil {
		return ClusterInfo{}, fmt.Errorf("no reachable kubeconfig found; point --kubeconfig at a valid cluster config: Kubernetes discovery failed: %w", err)
	}
	ready, err := clients.Discovery.RESTClient().Get().AbsPath("/readyz").DoRaw(ctx)
	if err != nil || strings.TrimSpace(string(ready)) != "ok" {
		return ClusterInfo{}, fmt.Errorf("Kubernetes API is not ready; verify the selected kubeconfig context")
	}
	systemNamespace, err := clients.Typed.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return ClusterInfo{}, fmt.Errorf("read kube-system cluster identity: %w", err)
	}
	nodes, err := clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return ClusterInfo{}, fmt.Errorf("list Kubernetes nodes: %w", err)
	}
	schedulable := 0
	for _, node := range nodes.Items {
		if !node.Spec.Unschedulable {
			schedulable++
		}
	}
	storageClasses, err := clients.Typed.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return ClusterInfo{}, fmt.Errorf("list Kubernetes storage classes: %w", err)
	}
	defaultStorage := ""
	for _, storageClass := range storageClasses.Items {
		if storageClass.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" || storageClass.Annotations["storageclass.beta.kubernetes.io/is-default-class"] == "true" {
			defaultStorage = storageClass.Name
			break
		}
	}
	return ClusterInfo{
		UID: string(systemNamespace.UID), ServerVersion: version.GitVersion,
		DefaultStorage: defaultStorage, SchedulableNodes: schedulable,
		KubernetesAPIHost: clients.RESTConfig.Host,
	}, nil
}
