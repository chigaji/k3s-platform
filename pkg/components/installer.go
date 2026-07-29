// Package components defines the common lifecycle contract implemented by each
// Helm- or upstream-operator-backed platform component.
package components

import (
	"context"
	"time"
)

// Name is a stable component identifier accepted by `install <component>`.
type Name string

const (
	Gitea          Name = "gitea"
	Harbor         Name = "harbor"
	Vault          Name = "vault"
	ArgoCD         Name = "argocd"
	Tekton         Name = "tekton"
	ExternalSecret Name = "external-secrets"
	Kyverno        Name = "kyverno"
	ArgoRollouts   Name = "argorollouts"
	Policies       Name = "policies"
)

// FailurePolicy controls DAG scheduling after one component fails.
type FailurePolicy string

const (
	ContinueIndependent FailurePolicy = "continue-independent"
	FailFast            FailurePolicy = "fail-fast"
)

// ValuesSource is one non-secret Helm values layer.
type ValuesSource struct {
	Name   string
	Path   string
	Values map[string]any
}

// InstallOptions controls one idempotent install or upgrade operation.
type InstallOptions struct {
	Namespace     string
	DryRun        bool
	Wait          bool
	Atomic        bool
	Timeout       time.Duration
	FailurePolicy FailurePolicy
	Values        []ValuesSource
	Set           map[string]string
}

// InstallResult describes a verified, non-sensitive component outcome.
type InstallResult struct {
	Name       Name      `json:"name" yaml:"name"`
	Changed    bool      `json:"changed" yaml:"changed"`
	Version    string    `json:"version" yaml:"version"`
	Revision   int       `json:"revision" yaml:"revision"`
	Namespace  string    `json:"namespace" yaml:"namespace"`
	Ready      bool      `json:"ready" yaml:"ready"`
	ObservedAt time.Time `json:"observedAt" yaml:"observedAt"`
}

// Status describes the live installation and readiness state.
type Status struct {
	Name       Name      `json:"name" yaml:"name"`
	Installed  bool      `json:"installed" yaml:"installed"`
	Version    string    `json:"version" yaml:"version"`
	Revision   int       `json:"revision" yaml:"revision"`
	Ready      bool      `json:"ready" yaml:"ready"`
	Reason     string    `json:"reason,omitempty" yaml:"reason,omitempty"`
	ObservedAt time.Time `json:"observedAt" yaml:"observedAt"`
}

// UninstallOptions makes destructive lifecycle intent explicit.
type UninstallOptions struct {
	KeepHistory bool
	Timeout     time.Duration
}

// ComponentInstaller is implemented independently for every component.
type ComponentInstaller interface {
	Name() Name
	Dependencies() []Name
	Install(ctx context.Context, opts InstallOptions) (InstallResult, error)
	Status(ctx context.Context) (Status, error)
	Uninstall(ctx context.Context, opts UninstallOptions) error
}

// Registry resolves installers without coupling orchestration to constructors.
type Registry interface {
	Get(name Name) (ComponentInstaller, bool)
	All() []ComponentInstaller
}
