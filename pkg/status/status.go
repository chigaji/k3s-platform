// Package status defines cross-layer health aggregation without coupling output
// formatting to Kubernetes or vendor clients.
package status

import (
	"context"
	"time"

	"github.com/chigaji/platform-cli/pkg/components"
	"github.com/chigaji/platform-cli/pkg/onboarding"
)

// Condition is one normalized health observation.
type Condition struct {
	Type               string    `json:"type" yaml:"type"`
	Status             string    `json:"status" yaml:"status"`
	Reason             string    `json:"reason,omitempty" yaml:"reason,omitempty"`
	Message            string    `json:"message,omitempty" yaml:"message,omitempty"`
	LastTransitionTime time.Time `json:"lastTransitionTime,omitempty" yaml:"lastTransitionTime,omitempty"`
}

// ServiceStatus combines durable progress with live build/deploy/runtime state.
type ServiceStatus struct {
	Identity   onboarding.ServiceIdentity `json:"identity" yaml:"identity"`
	Phase      onboarding.Phase           `json:"phase" yaml:"phase"`
	Build      []Condition                `json:"build" yaml:"build"`
	GitOps     []Condition                `json:"gitOps" yaml:"gitOps"`
	Rollout    []Condition                `json:"rollout" yaml:"rollout"`
	Runtime    []Condition                `json:"runtime" yaml:"runtime"`
	Policy     []Condition                `json:"policy" yaml:"policy"`
	ObservedAt time.Time                  `json:"observedAt" yaml:"observedAt"`
}

// PlatformStatus is the formatter-neutral result of `platform-cli status`.
type PlatformStatus struct {
	ClusterUID string              `json:"clusterUID" yaml:"clusterUID"`
	Components []components.Status `json:"components" yaml:"components"`
	Services   []ServiceStatus     `json:"services" yaml:"services"`
	ObservedAt time.Time           `json:"observedAt" yaml:"observedAt"`
}

// Reader supplies one independently testable status slice.
type Reader interface {
	Name() string
	Read(ctx context.Context) ([]Condition, error)
}

// Aggregator builds cross-component and per-service status reports.
type Aggregator interface {
	Platform(ctx context.Context) (PlatformStatus, error)
	Service(ctx context.Context, id onboarding.ServiceIdentity) (ServiceStatus, error)
}
