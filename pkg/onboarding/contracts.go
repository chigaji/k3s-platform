package onboarding

import (
	"context"
	"time"

	"github.com/chigaji/platform-cli/pkg/components"
)

// Lease is a renewable exclusive claim on one onboarding identity.
type Lease interface {
	Renew(ctx context.Context) error
	Release(ctx context.Context) error
	Lost() <-chan struct{}
}

// LeaseManager coordinates mutating service operations across machines.
type LeaseManager interface {
	Acquire(ctx context.Context, id ServiceIdentity, holder string, duration time.Duration) (Lease, error)
}

// StateStore persists progress after every individual step. Implementations use
// Kubernetes ConfigMaps with resource-version compare-and-swap semantics.
type StateStore interface {
	CreateState(ctx context.Context, svc ServiceSpec, clusterUID, specDigest string) (*OnboardingState, error)
	UpdateMutableSpec(ctx context.Context, svc ServiceSpec) (*OnboardingState, error)
	MarkStepRunning(ctx context.Context, svc ServiceSpec, step, operationID string) (*OnboardingState, error)
	SaveStep(ctx context.Context, svc ServiceSpec, step string, result StepResult) (*OnboardingState, error)
	FailStep(ctx context.Context, svc ServiceSpec, step string, stateErr StateError) (*OnboardingState, error)
	LoadState(ctx context.Context, id ServiceIdentity) (*OnboardingState, error)
	DeleteState(ctx context.Context, id ServiceIdentity) error
}

// ReadinessGate blocks onboarding until required admission guardrails are ready.
type ReadinessGate interface {
	CheckOnboarding(ctx context.Context) error
}

// InstallCoordinator preserves the Stage 3 combined orchestrator contract.
type InstallCoordinator interface {
	InstallAll(ctx context.Context, opts components.InstallOptions) ([]components.InstallResult, error)
}

// ServiceIndex atomically reserves globally unique service names.
type ServiceIndex interface {
	Reserve(ctx context.Context, id ServiceIdentity, clusterUID string) error
	Lookup(ctx context.Context, service string) (ServiceIdentity, bool, error)
	Release(ctx context.Context, id ServiceIdentity) error
}

// Completion is the result of checking an onboarding step against live state.
type Completion struct {
	Complete bool
	Exists   bool
	Conflict bool
	Result   StepResult
	Reason   string
}

// OnboardingStep is independently mockable and reconciles exactly one bounded
// external-system responsibility.
type OnboardingStep interface {
	Name() string
	Apply(ctx context.Context, svc ServiceSpec, state *OnboardingState) (StepResult, error)
	IsComplete(ctx context.Context, svc ServiceSpec, state *OnboardingState) (Completion, error)
	Rollback(ctx context.Context, svc ServiceSpec, state *OnboardingState) error
}

// OnboardOptions controls safe reconciliation behavior.
type OnboardOptions struct {
	DryRun bool
	Adopt  bool
	Resume bool
	Holder string
}

// Orchestrator coordinates component installation and durable service
// onboarding without implementing any underlying platform product.
type Orchestrator interface {
	InstallAll(ctx context.Context, opts components.InstallOptions) ([]components.InstallResult, error)
	Onboard(ctx context.Context, svc ServiceSpec, opts OnboardOptions) (*OnboardingState, error)
	Resume(ctx context.Context, id ServiceIdentity, opts OnboardOptions) (*OnboardingState, error)
}
