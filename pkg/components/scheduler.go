package components

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

type Phase string

const (
	PhasePending Phase = "Pending"
	PhaseRunning Phase = "Running"
	PhaseReady   Phase = "Ready"
	PhaseFailed  Phase = "Failed"
	PhaseBlocked Phase = "Blocked"
)

type ComponentReport struct {
	Name      Name           `json:"name" yaml:"name"`
	Phase     Phase          `json:"phase" yaml:"phase"`
	Result    *InstallResult `json:"result,omitempty" yaml:"result,omitempty"`
	Reason    string         `json:"reason,omitempty" yaml:"reason,omitempty"`
	UpdatedAt time.Time      `json:"updatedAt" yaml:"updatedAt"`
}

type InstallReport struct {
	ClusterUID string            `json:"clusterUID" yaml:"clusterUID"`
	DryRun     bool              `json:"dryRun" yaml:"dryRun"`
	Components []ComponentReport `json:"components" yaml:"components"`
	Complete   bool              `json:"complete" yaml:"complete"`
}

type StatusStore interface {
	Save(context.Context, string, ComponentReport) error
}

type Scheduler struct {
	registry    Registry
	store       StatusStore
	concurrency int
}

func NewScheduler(registry Registry, store StatusStore, concurrency int) (*Scheduler, error) {
	if registry == nil || concurrency < 1 {
		return nil, fmt.Errorf("scheduler requires a registry and positive concurrency")
	}
	return &Scheduler{registry: registry, store: store, concurrency: concurrency}, nil
}

func (s *Scheduler) Run(ctx context.Context, clusterUID string, names []Name, opts InstallOptions) (InstallReport, error) {
	selected := make(map[Name]ComponentInstaller, len(names))
	for _, name := range names {
		item, ok := s.registry.Get(name)
		if !ok {
			return InstallReport{}, fmt.Errorf("unknown component %q", name)
		}
		selected[name] = item
	}
	states := make(map[Name]ComponentReport, len(selected))
	var firstErr error
	for name := range selected {
		state := ComponentReport{Name: name, Phase: PhasePending, UpdatedAt: time.Now().UTC()}
		for _, dependency := range selected[name].Dependencies() {
			if _, included := selected[dependency]; included {
				continue
			}
			dependencyInstaller, ok := s.registry.Get(dependency)
			if !ok {
				return InstallReport{}, fmt.Errorf("component %s declares unknown dependency %s", name, dependency)
			}
			status, statusErr := dependencyInstaller.Status(ctx)
			if statusErr != nil || !status.Ready {
				state.Phase, state.Reason = PhaseBlocked, "required component "+string(dependency)+" is not ready"
				if firstErr == nil {
					firstErr = fmt.Errorf("install %s: %s", name, state.Reason)
				}
				break
			}
		}
		states[name] = state
		if state.Phase == PhaseBlocked {
			if err := s.save(ctx, clusterUID, state); err != nil {
				return report(clusterUID, opts.DryRun, states), err
			}
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return report(clusterUID, opts.DryRun, states), err
		}
		changed := false
		for name, item := range selected {
			state := states[name]
			if state.Phase != PhasePending {
				continue
			}
			for _, dependency := range item.Dependencies() {
				dependencyState, included := states[dependency]
				if included && (dependencyState.Phase == PhaseFailed || dependencyState.Phase == PhaseBlocked) {
					state.Phase, state.Reason, state.UpdatedAt = PhaseBlocked, "dependency "+string(dependency)+" did not become ready", time.Now().UTC()
					states[name] = state
					_ = s.save(ctx, clusterUID, state)
					changed = true
					break
				}
			}
		}
		ready := make([]Name, 0)
		for name, item := range selected {
			if states[name].Phase != PhasePending {
				continue
			}
			dependenciesReady := true
			for _, dependency := range item.Dependencies() {
				if dependencyState, included := states[dependency]; included && dependencyState.Phase != PhaseReady {
					dependenciesReady = false
				}
			}
			if dependenciesReady {
				ready = append(ready, name)
			}
		}
		if len(ready) == 0 {
			if !changed {
				break
			}
			continue
		}
		sort.Slice(ready, func(a, b int) bool { return ready[a] < ready[b] })
		if len(ready) > s.concurrency {
			ready = ready[:s.concurrency]
		}
		if opts.FailurePolicy == FailFast && firstErr != nil {
			for _, name := range ready {
				state := states[name]
				state.Phase, state.Reason, state.UpdatedAt = PhaseBlocked, "fail-fast stopped new work", time.Now().UTC()
				states[name] = state
				_ = s.save(ctx, clusterUID, state)
			}
			continue
		}
		var mu sync.Mutex
		group, groupCtx := errgroup.WithContext(ctx)
		for _, name := range ready {
			name, item := name, selected[name]
			state := states[name]
			state.Phase, state.UpdatedAt = PhaseRunning, time.Now().UTC()
			states[name] = state
			if err := s.save(ctx, clusterUID, state); err != nil {
				return report(clusterUID, opts.DryRun, states), err
			}
			group.Go(func() error {
				result, err := item.Install(groupCtx, opts)
				completed := ComponentReport{Name: name, UpdatedAt: time.Now().UTC()}
				if err != nil {
					completed.Phase, completed.Reason = PhaseFailed, sanitizeInstallError(err)
				} else if !result.Ready && !opts.DryRun {
					completed.Phase, completed.Reason = PhaseFailed, "component did not report ready after reconciliation"
					err = errors.New(completed.Reason)
				} else {
					completed.Phase, completed.Result = PhaseReady, &result
				}
				mu.Lock()
				states[name] = completed
				if err != nil && firstErr == nil {
					firstErr = fmt.Errorf("install %s: %s", name, completed.Reason)
				}
				mu.Unlock()
				if saveErr := s.save(context.WithoutCancel(ctx), clusterUID, completed); saveErr != nil {
					return saveErr
				}
				// Component failures are aggregate results, not errgroup cancellation.
				return nil
			})
		}
		if err := group.Wait(); err != nil {
			return report(clusterUID, opts.DryRun, states), err
		}
	}
	result := report(clusterUID, opts.DryRun, states)
	if firstErr != nil {
		return result, firstErr
	}
	return result, nil
}

func (s *Scheduler) save(ctx context.Context, clusterUID string, state ComponentReport) error {
	if s.store == nil {
		return nil
	}
	return s.store.Save(ctx, clusterUID, state)
}

func report(clusterUID string, dryRun bool, states map[Name]ComponentReport) InstallReport {
	items := make([]ComponentReport, 0, len(states))
	complete := true
	for _, state := range states {
		items = append(items, state)
		complete = complete && state.Phase == PhaseReady
	}
	sort.Slice(items, func(a, b int) bool { return items[a].Name < items[b].Name })
	return InstallReport{ClusterUID: clusterUID, DryRun: dryRun, Components: items, Complete: complete}
}

func sanitizeInstallError(err error) string {
	if err == nil {
		return ""
	}
	return "component reconciliation failed; inspect Kubernetes events and the component release status"
}
