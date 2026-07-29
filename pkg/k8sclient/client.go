// Package k8sclient constructs Kubernetes clients and performs the mandatory
// reachable-cluster preflight. It never provisions a cluster.
package k8sclient

import (
	"context"
	"time"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Options selects an existing kubeconfig context and client-side limits.
type Options struct {
	Kubeconfig string
	Context    string
	QPS        float32
	Burst      int
	Timeout    time.Duration
}

// Clients groups the typed, dynamic, discovery, and REST clients built from
// exactly one resolved cluster configuration.
type Clients struct {
	Typed      kubernetes.Interface
	Dynamic    dynamic.Interface
	Discovery  discovery.DiscoveryInterface
	RESTConfig *rest.Config
}

// ClusterInfo contains non-sensitive identity and compatibility information.
type ClusterInfo struct {
	UID               string
	ServerVersion     string
	CurrentContext    string
	DefaultStorage    string
	SchedulableNodes  int
	KubernetesAPIHost string
}

// Factory constructs clients for a pre-existing reachable cluster.
type Factory interface {
	Build(ctx context.Context, opts Options) (*Clients, error)
	Preflight(ctx context.Context, clients *Clients) (ClusterInfo, error)
}
