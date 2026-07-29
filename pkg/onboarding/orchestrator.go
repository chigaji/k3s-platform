package onboarding

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/chigaji/platform-cli/pkg/components"
)

type EngineConfig struct {
	ClusterUID    string
	Store         StateStore
	Index         ServiceIndex
	Leases        LeaseManager
	Gate          ReadinessGate
	Installer     InstallCoordinator
	Steps         []OnboardingStep
	LeaseDuration time.Duration
}
type Engine struct {
	config EngineConfig
	steps  map[string]OnboardingStep
}

func NewEngine(config EngineConfig) (*Engine, error) {
	if config.ClusterUID == "" || config.Store == nil || config.Index == nil || config.Leases == nil || config.Gate == nil {
		return nil, fmt.Errorf("onboarding engine requires cluster identity, state, index, lease, and readiness dependencies")
	}
	if config.LeaseDuration <= 0 {
		config.LeaseDuration = 30 * time.Second
	}
	if len(config.Steps) != len(OrderedStepNames) {
		return nil, fmt.Errorf("onboarding engine requires exactly five steps")
	}
	m := map[string]OnboardingStep{}
	for i, want := range OrderedStepNames {
		s := config.Steps[i]
		if s == nil || s.Name() != want {
			return nil, fmt.Errorf("onboarding step %d must be %q", i, want)
		}
		if _, ok := m[want]; ok {
			return nil, fmt.Errorf("duplicate onboarding step %q", want)
		}
		m[want] = s
	}
	return &Engine{config: config, steps: m}, nil
}
func (e *Engine) InstallAll(ctx context.Context, opts components.InstallOptions) ([]components.InstallResult, error) {
	if e.config.Installer == nil {
		return nil, fmt.Errorf("component install coordinator is not configured")
	}
	return e.config.Installer.InstallAll(ctx, opts)
}

func (e *Engine) Onboard(ctx context.Context, svc ServiceSpec, opts OnboardOptions) (*OnboardingState, error) {
	svc = CanonicalizeMutable(svc)
	digest, err := SpecDigest(svc)
	if err != nil {
		return nil, err
	}
	if err := e.config.Gate.CheckOnboarding(ctx); err != nil {
		return nil, fmt.Errorf("onboarding precondition failed: %w", err)
	}
	if opts.DryRun {
		return e.dryRun(ctx, svc, digest)
	}
	return e.reconcile(ctx, svc, digest, opts, false)
}
func (e *Engine) Resume(ctx context.Context, id ServiceIdentity, opts OnboardOptions) (*OnboardingState, error) {
	if err := validateIdentityName("team", id.Team); err != nil {
		return nil, err
	}
	if err := validateIdentityName("service", id.Service); err != nil {
		return nil, err
	}
	state, err := e.config.Store.LoadState(ctx, id)
	if err != nil {
		return nil, err
	}
	digest, err := SpecDigest(state.Spec)
	if err != nil {
		return nil, err
	}
	if digest != state.SpecDigest {
		return nil, fmt.Errorf("%w: persisted service specification digest is invalid", ErrStateConflict)
	}
	if state.ClusterUID != e.config.ClusterUID {
		return nil, fmt.Errorf("%w: state belongs to another cluster", ErrStateConflict)
	}
	if err := e.config.Gate.CheckOnboarding(ctx); err != nil {
		return nil, fmt.Errorf("onboarding precondition failed: %w", err)
	}
	opts.Resume = true
	if opts.DryRun {
		return e.dryRunExisting(ctx, state)
	}
	return e.reconcile(ctx, state.Spec, digest, opts, true)
}

func (e *Engine) dryRun(ctx context.Context, svc ServiceSpec, digest string) (*OnboardingState, error) {
	state := initialPreview(svc, e.config.ClusterUID, digest)
	for i, name := range OrderedStepNames {
		check, err := e.steps[name].IsComplete(ctx, svc, state)
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", name, err)
		}
		if check.Conflict {
			return nil, fmt.Errorf("%w: %s", ErrOwnershipConflict, check.Reason)
		}
		if check.Complete {
			state.Steps[i].Status = StepComplete
			result := check.Result
			state.Steps[i].Result = &result
		}
	}
	return state, nil
}
func (e *Engine) dryRunExisting(ctx context.Context, state *OnboardingState) (*OnboardingState, error) {
	copy := *state
	copy.Steps = append([]StepState(nil), state.Steps...)
	for i, name := range OrderedStepNames {
		check, err := e.steps[name].IsComplete(ctx, state.Spec, &copy)
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", name, err)
		}
		if check.Conflict {
			return nil, fmt.Errorf("%w: %s", ErrOwnershipConflict, check.Reason)
		}
		if check.Complete {
			copy.Steps[i].Status = StepComplete
		}
	}
	return &copy, nil
}
func initialPreview(svc ServiceSpec, uid, digest string) *OnboardingState {
	now := time.Now().UTC()
	steps := make([]StepState, len(OrderedStepNames))
	for i, n := range OrderedStepNames {
		steps[i] = StepState{Name: n, Status: StepPending}
	}
	return &OnboardingState{SchemaVersion: CurrentSchemaVersion, ClusterUID: uid, Identity: svc.Identity, Spec: svc, SpecDigest: digest, Generation: 1, Phase: PhasePending, StartedAt: now, UpdatedAt: now, Steps: steps}
}

func (e *Engine) reconcile(parent context.Context, svc ServiceSpec, digest string, opts OnboardOptions, resumeLoaded bool) (result *OnboardingState, retErr error) {
	holder := opts.Holder
	if holder == "" {
		holder = "platform-cli-" + operationID()
	}
	lease, err := e.config.Leases.Acquire(parent, svc.Identity, holder, e.config.LeaseDuration)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan struct{})
	go e.renew(ctx, lease, e.config.LeaseDuration, done, cancel)
	defer func() {
		cancel()
		<-done
		if releaseErr := lease.Release(context.Background()); retErr == nil && releaseErr != nil {
			retErr = releaseErr
		}
	}()
	if err := e.config.Index.Reserve(ctx, svc.Identity, e.config.ClusterUID); err != nil {
		return nil, err
	}
	state, err := e.config.Store.LoadState(ctx, svc.Identity)
	created := false
	if errors.Is(err, ErrStateNotFound) {
		if opts.Resume || resumeLoaded {
			return nil, ErrStateNotFound
		}
		state, err = e.config.Store.CreateState(ctx, svc, e.config.ClusterUID, digest)
		created = err == nil
	}
	if err != nil {
		return nil, err
	}
	if state.ClusterUID != e.config.ClusterUID || state.SpecDigest != digest {
		return state, fmt.Errorf("%w: immutable service specification or cluster identity changed", ErrStateConflict)
	}
	if !created && !resumeLoaded {
		state, err = e.config.Store.UpdateMutableSpec(ctx, svc)
		if err != nil {
			return state, err
		}
		svc = state.Spec
	}
	for _, name := range OrderedStepNames {
		select {
		case <-ctx.Done():
			return state, leaseContextError(parent, lease)
		default:
		}
		step := e.steps[name]
		persisted := stepState(state, name)
		check, checkErr := step.IsComplete(ctx, svc, state)
		if checkErr != nil {
			return e.failAndReturn(ctx, svc, state, name, checkErr)
		}
		if check.Conflict {
			conflict := fmt.Errorf("%w: %s", ErrOwnershipConflict, check.Reason)
			return e.failAndReturn(ctx, svc, state, name, conflict)
		}
		if created && persisted.Status == StepPending && check.Exists && !opts.Adopt {
			conflict := fmt.Errorf("%w: %s resources predate onboarding state; rerun with --adopt after verification", ErrOwnershipConflict, name)
			return e.failAndReturn(ctx, svc, state, name, conflict)
		}
		if check.Complete {
			if ((created && persisted.Status == StepPending) || persisted.Status == StepConflict) && !opts.Adopt {
				conflict := fmt.Errorf("%w: %s exists before state creation; rerun with --adopt after verification", ErrOwnershipConflict, name)
				return e.failAndReturn(ctx, svc, state, name, conflict)
			}
			state, err = e.config.Store.SaveStep(ctx, svc, name, check.Result)
			if err != nil {
				return state, err
			}
			continue
		}
		state, err = e.config.Store.MarkStepRunning(ctx, svc, name, operationID())
		if err != nil {
			return state, err
		}
		applied, applyErr := step.Apply(ctx, svc, state)
		if applyErr != nil {
			return e.failAndReturn(ctx, svc, state, name, applyErr)
		}
		check, checkErr = step.IsComplete(ctx, svc, state)
		if checkErr != nil {
			return e.failAndReturn(ctx, svc, state, name, checkErr)
		}
		if check.Conflict || !check.Complete {
			failure := fmt.Errorf("onboarding step %q did not converge", name)
			if check.Conflict {
				failure = fmt.Errorf("%w: %s", ErrOwnershipConflict, check.Reason)
			}
			return e.failAndReturn(ctx, svc, state, name, failure)
		}
		if len(check.Result.Resources) == 0 && len(check.Result.Metadata) == 0 {
			check.Result = applied
		}
		state, err = e.config.Store.SaveStep(ctx, svc, name, check.Result)
		if err != nil {
			return state, err
		}
	}
	return state, nil
}
func (e *Engine) renew(ctx context.Context, lease Lease, d time.Duration, done chan<- struct{}, cancel context.CancelFunc) {
	defer close(done)
	interval := d / 3
	if interval < time.Second {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-lease.Lost():
			cancel()
			return
		case <-ticker.C:
			if lease.Renew(ctx) != nil {
				cancel()
				return
			}
		}
	}
}
func leaseContextError(parent context.Context, lease Lease) error {
	select {
	case <-lease.Lost():
		return ErrLeaseLost
	default:
	}
	if err := parent.Err(); err != nil {
		return err
	}
	return ErrLeaseLost
}
func stepState(s *OnboardingState, name string) StepState {
	for _, x := range s.Steps {
		if x.Name == name {
			return x
		}
	}
	return StepState{Name: name, Status: StepPending}
}
func (e *Engine) fail(ctx context.Context, svc ServiceSpec, state *OnboardingState, step string, cause error) (*OnboardingState, error) {
	code := "STEP_FAILED"
	retry := true
	action := "fix the reported dependency and rerun onboarding with --resume"
	if errors.Is(cause, ErrOwnershipConflict) {
		code = "RESOURCE_OWNERSHIP_CONFLICT"
		retry = false
		action = "resolve the ownership conflict or use --adopt only for exactly matching marked resources"
	}
	message := "onboarding step failed; sensitive API details were suppressed"
	next, err := e.config.Store.FailStep(ctx, svc, step, StateError{Code: code, Message: message, Retryable: retry, Action: action})
	if err != nil {
		return state, err
	}
	return next, nil
}
func (e *Engine) failAndReturn(ctx context.Context, svc ServiceSpec, state *OnboardingState, step string, cause error) (*OnboardingState, error) {
	next, err := e.fail(ctx, svc, state, step, cause)
	if err != nil {
		return next, errors.Join(cause, err)
	}
	return next, cause
}
func operationID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

var _ Orchestrator = (*Engine)(nil)
