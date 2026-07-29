package onboarding

import (
	"context"
	"errors"
	"testing"
	"time"
)

func validSpec() ServiceSpec {
	return ServiceSpec{SchemaVersion: 1, Identity: ServiceIdentity{Team: "payments", Service: "ledger"}, Members: []string{"zoe", "amy", "amy"}, Repositories: RepositorySettings{AppName: "app-ledger", ManifestsName: "manifests-ledger", DefaultBranch: "main"}, Registry: RegistrySettings{Project: "payments-ledger", Host: "harbor.test"}, Deployment: DeploymentSettings{Namespace: "payments-ledger", ManifestPath: "overlays/prod", Revision: "main", Automated: true, Prune: true, SelfHeal: true}, Secrets: SecretSettings{DataPath: "kv/data/teams/payments/services/ledger/*", MetadataPath: "kv/metadata/teams/payments/services/ledger/*", PolicyName: "svc-payments-ledger-eso", RoleName: "svc-payments-ledger-eso", SecretStore: "vault", ServiceAccount: "external-secrets"}, TemplateVersion: "v1"}
}
func TestSpecDigestExcludesMutableFields(t *testing.T) {
	a := validSpec()
	b := a
	b.Members = []string{"other"}
	b.Annotations = map[string]string{"platform.chigaji.dev/owner": "x"}
	da, err := SpecDigest(a)
	if err != nil {
		t.Fatal(err)
	}
	db, err := SpecDigest(b)
	if err != nil {
		t.Fatal(err)
	}
	if da != db {
		t.Fatalf("mutable fields changed digest: %s != %s", da, db)
	}
	b.Registry.Project = "foreign"
	if _, err := SpecDigest(b); err == nil {
		t.Fatal("wanted topology validation failure")
	}
}

type fakeStore struct {
	state     *OnboardingState
	events    *[]string
	saveErrAt int
	saves     int
}

func (f *fakeStore) CreateState(_ context.Context, svc ServiceSpec, uid, digest string) (*OnboardingState, error) {
	*f.events = append(*f.events, "create")
	if f.state != nil {
		return nil, ErrStateExists
	}
	f.state = initialPreview(svc, uid, digest)
	return f.state, nil
}
func (f *fakeStore) UpdateMutableSpec(_ context.Context, svc ServiceSpec) (*OnboardingState, error) {
	f.state.Spec.Members = svc.Members
	return f.state, nil
}
func (f *fakeStore) MarkStepRunning(_ context.Context, _ ServiceSpec, step, op string) (*OnboardingState, error) {
	*f.events = append(*f.events, "mark:"+step)
	x := stateStep(f.state, step)
	x.Status = StepRunning
	x.OperationID = op
	x.Attempts++
	return f.state, nil
}
func (f *fakeStore) SaveStep(_ context.Context, _ ServiceSpec, step string, result StepResult) (*OnboardingState, error) {
	f.saves++
	*f.events = append(*f.events, "save:"+step)
	if f.saveErrAt == f.saves {
		return nil, errors.New("save failed")
	}
	x := stateStep(f.state, step)
	x.Status = StepComplete
	x.Result = &result
	complete := true
	for _, v := range f.state.Steps {
		complete = complete && v.Status == StepComplete
	}
	if complete {
		f.state.Phase = PhaseComplete
	}
	return f.state, nil
}
func (f *fakeStore) FailStep(_ context.Context, _ ServiceSpec, step string, e StateError) (*OnboardingState, error) {
	*f.events = append(*f.events, "fail:"+step)
	x := stateStep(f.state, step)
	if e.Code == "RESOURCE_OWNERSHIP_CONFLICT" {
		x.Status = StepConflict
	} else {
		x.Status = StepFailed
	}
	f.state.LastError = &e
	f.state.Phase = PhaseFailed
	return f.state, nil
}
func (f *fakeStore) LoadState(context.Context, ServiceIdentity) (*OnboardingState, error) {
	if f.state == nil {
		return nil, ErrStateNotFound
	}
	return f.state, nil
}
func (f *fakeStore) DeleteState(context.Context, ServiceIdentity) error { return nil }
func stateStep(s *OnboardingState, name string) *StepState {
	for i := range s.Steps {
		if s.Steps[i].Name == name {
			return &s.Steps[i]
		}
	}
	panic(name)
}

type fakeIndex struct{ events *[]string }

func (f fakeIndex) Reserve(context.Context, ServiceIdentity, string) error {
	*f.events = append(*f.events, "reserve")
	return nil
}
func (fakeIndex) Lookup(context.Context, string) (ServiceIdentity, bool, error) {
	return ServiceIdentity{}, false, nil
}
func (fakeIndex) Release(context.Context, ServiceIdentity) error { return nil }

type fakeLeaseManager struct{ events *[]string }

func (f fakeLeaseManager) Acquire(context.Context, ServiceIdentity, string, time.Duration) (Lease, error) {
	*f.events = append(*f.events, "lease")
	return &fakeLease{lost: make(chan struct{}), events: f.events}, nil
}

type fakeLease struct {
	lost   chan struct{}
	events *[]string
}

func (*fakeLease) Renew(context.Context) error { return nil }
func (f *fakeLease) Release(context.Context) error {
	*f.events = append(*f.events, "release")
	return nil
}
func (f *fakeLease) Lost() <-chan struct{} { return f.lost }

type fakeGate struct{ calls int }

func (g *fakeGate) CheckOnboarding(context.Context) error { g.calls++; return nil }

type fakeStep struct {
	name       string
	complete   bool
	exists     bool
	conflict   bool
	applyCalls int
	events     *[]string
}

func (s *fakeStep) Name() string { return s.name }
func (s *fakeStep) Apply(context.Context, ServiceSpec, *OnboardingState) (StepResult, error) {
	s.applyCalls++
	*s.events = append(*s.events, "apply:"+s.name)
	s.complete = true
	return StepResult{Metadata: map[string]string{"step": s.name}}, nil
}
func (s *fakeStep) IsComplete(context.Context, ServiceSpec, *OnboardingState) (Completion, error) {
	*s.events = append(*s.events, "check:"+s.name)
	return Completion{Complete: s.complete, Exists: s.exists, Conflict: s.conflict, Reason: "conflict", Result: StepResult{Metadata: map[string]string{"step": s.name}}}, nil
}
func (*fakeStep) Rollback(context.Context, ServiceSpec, *OnboardingState) error { return nil }
func engineFor(t *testing.T, store *fakeStore, events *[]string) (*Engine, []*fakeStep, *fakeGate) {
	t.Helper()
	steps := make([]*fakeStep, len(OrderedStepNames))
	interfaces := make([]OnboardingStep, len(steps))
	for i, n := range OrderedStepNames {
		steps[i] = &fakeStep{name: n, events: events}
		interfaces[i] = steps[i]
	}
	gate := &fakeGate{}
	engine, err := NewEngine(EngineConfig{ClusterUID: "cluster-1", Store: store, Index: fakeIndex{events}, Leases: fakeLeaseManager{events}, Gate: gate, Steps: interfaces, LeaseDuration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return engine, steps, gate
}
func TestOrchestratorPersistsAfterEveryApply(t *testing.T) {
	events := []string{}
	store := &fakeStore{events: &events}
	engine, steps, _ := engineFor(t, store, &events)
	state, err := engine.Onboard(context.Background(), validSpec(), OnboardOptions{Holder: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != PhaseComplete {
		t.Fatalf("phase=%s", state.Phase)
	}
	for _, s := range steps {
		if s.applyCalls != 1 {
			t.Fatalf("%s apply calls=%d", s.name, s.applyCalls)
		}
	}
	for _, name := range OrderedStepNames {
		mark, index := indexOf(events, "mark:"+name), indexOf(events, "apply:"+name)
		save := indexOf(events, "save:"+name)
		if mark < 0 || index < mark || save < index {
			t.Fatalf("invalid event order for %s: %v", name, events)
		}
	}
}
func TestPersistenceFailureStopsLaterSteps(t *testing.T) {
	events := []string{}
	store := &fakeStore{events: &events, saveErrAt: 1}
	engine, steps, _ := engineFor(t, store, &events)
	_, err := engine.Onboard(context.Background(), validSpec(), OnboardOptions{Holder: "test"})
	if err == nil {
		t.Fatal("wanted save error")
	}
	if steps[1].applyCalls != 0 {
		t.Fatalf("later step ran: %v", events)
	}
}
func TestResumeCommitsAmbiguousCompletedWriteWithoutReapply(t *testing.T) {
	events := []string{}
	spec := validSpec()
	digest, _ := SpecDigest(spec)
	state := initialPreview(spec, "cluster-1", digest)
	stateStep(state, OrderedStepNames[0]).Status = StepRunning
	store := &fakeStore{events: &events, state: state}
	engine, steps, _ := engineFor(t, store, &events)
	for _, s := range steps {
		s.complete = true
	}
	got, err := engine.Resume(context.Background(), spec.Identity, OnboardOptions{Holder: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].applyCalls != 0 || stateStep(got, OrderedStepNames[0]).Status != StepComplete {
		t.Fatalf("ambiguous write was reapplied or unsaved: %v", events)
	}
}
func TestValidationRunsBeforeGateOrLease(t *testing.T) {
	events := []string{}
	store := &fakeStore{events: &events}
	engine, _, gate := engineFor(t, store, &events)
	spec := validSpec()
	spec.Identity.Service = "Bad_Name"
	if _, err := engine.Onboard(context.Background(), spec, OnboardOptions{}); err == nil {
		t.Fatal("wanted validation error")
	}
	if gate.calls != 0 || len(events) != 0 {
		t.Fatalf("side effects before validation: gate=%d events=%v", gate.calls, events)
	}
}
func TestExistingResourcesRequireExplicitAdoption(t *testing.T) {
	events := []string{}
	store := &fakeStore{events: &events}
	engine, steps, _ := engineFor(t, store, &events)
	steps[0].exists = true
	steps[0].complete = true
	if _, err := engine.Onboard(context.Background(), validSpec(), OnboardOptions{Holder: "test"}); !errors.Is(err, ErrOwnershipConflict) {
		t.Fatalf("wanted ownership conflict, got %v", err)
	}
	if steps[0].applyCalls != 0 {
		t.Fatal("pre-existing resource was mutated")
	}
	got, err := engine.Onboard(context.Background(), validSpec(), OnboardOptions{Holder: "test", Adopt: true})
	if err != nil {
		t.Fatal(err)
	}
	if stateStep(got, StepGitea).Status != StepComplete {
		t.Fatalf("resource was not adopted: %#v", got)
	}
}
func indexOf(v []string, want string) int {
	for i, x := range v {
		if x == want {
			return i
		}
	}
	return -1
}
