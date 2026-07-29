package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chigaji/platform-cli/pkg/onboarding"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }
func stateSpec() onboarding.ServiceSpec {
	return onboarding.ServiceSpec{SchemaVersion: 1, Identity: onboarding.ServiceIdentity{Team: "payments", Service: "ledger"}, Repositories: onboarding.RepositorySettings{AppName: "app-ledger", ManifestsName: "manifests-ledger", DefaultBranch: "main"}, Registry: onboarding.RegistrySettings{Project: "payments-ledger", Host: "harbor.test"}, Deployment: onboarding.DeploymentSettings{Namespace: "payments-ledger", ManifestPath: "overlays/prod", Revision: "main"}, Secrets: onboarding.SecretSettings{DataPath: "kv/data/teams/payments/services/ledger/*", MetadataPath: "kv/metadata/teams/payments/services/ledger/*", PolicyName: "svc-payments-ledger-eso", RoleName: "svc-payments-ledger-eso", SecretStore: "vault", ServiceAccount: "external-secrets"}, TemplateVersion: "v1"}
}
func TestStateWritesEachTransition(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	clock := fixedClock{time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	store := NewWithClock(client, "platform-system", clock)
	spec := stateSpec()
	digest, _ := onboarding.SpecDigest(spec)
	s, err := store.CreateState(ctx, spec, "cluster", digest)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Steps) != 5 || s.Phase != onboarding.PhasePending {
		t.Fatalf("unexpected initial state %#v", s)
	}
	s, err = store.MarkStepRunning(ctx, spec, onboarding.StepGitea, "op")
	if err != nil {
		t.Fatal(err)
	}
	if s.Steps[0].Status != onboarding.StepRunning || s.Steps[0].Attempts != 1 {
		t.Fatalf("running state %#v", s.Steps[0])
	}
	s, err = store.SaveStep(ctx, spec, onboarding.StepGitea, onboarding.StepResult{Metadata: map[string]string{"safe": "yes"}})
	if err != nil {
		t.Fatal(err)
	}
	if s.Steps[0].Status != onboarding.StepComplete || s.Steps[0].Result.Metadata["safe"] != "yes" {
		t.Fatalf("complete state %#v", s.Steps[0])
	}
	s, err = store.FailStep(ctx, spec, onboarding.StepHarbor, onboarding.StateError{Code: "RESOURCE_OWNERSHIP_CONFLICT"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Steps[1].Status != onboarding.StepConflict || s.Phase != onboarding.PhaseFailed {
		t.Fatalf("failed state %#v", s)
	}
}
func TestServiceIndexEnforcesGlobalServiceName(t *testing.T) {
	ctx := context.Background()
	store := New(fake.NewSimpleClientset(), "platform-system")
	id := onboarding.ServiceIdentity{Team: "payments", Service: "ledger"}
	if err := store.Reserve(ctx, id, "cluster"); err != nil {
		t.Fatal(err)
	}
	if err := store.Reserve(ctx, id, "cluster"); err != nil {
		t.Fatal(err)
	}
	other := onboarding.ServiceIdentity{Team: "other", Service: "ledger"}
	if err := store.Reserve(ctx, other, "cluster"); !errors.Is(err, onboarding.ErrOwnershipConflict) {
		t.Fatalf("wanted conflict, got %v", err)
	}
	got, ok, err := store.Lookup(ctx, "ledger")
	if err != nil || !ok || got != id {
		t.Fatalf("lookup=%#v ok=%v err=%v", got, ok, err)
	}
}

func TestServiceIndexInitializesNilDataFromAPIServer(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: indexName, Namespace: "platform-system"}})
	store := New(client, "platform-system")
	id := onboarding.ServiceIdentity{Team: "payments", Service: "ledger"}
	if err := store.Reserve(ctx, id, "cluster"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.Lookup(ctx, "ledger")
	if err != nil || !ok || got != id {
		t.Fatalf("lookup=%#v ok=%v err=%v", got, ok, err)
	}
}
func TestLeaseExclusionRenewAndRelease(t *testing.T) {
	ctx := context.Background()
	store := New(fake.NewSimpleClientset(), "platform-system")
	id := onboarding.ServiceIdentity{Team: "payments", Service: "ledger"}
	lease, err := store.Acquire(ctx, id, "one", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Acquire(ctx, id, "two", time.Minute); !errors.Is(err, onboarding.ErrLeaseHeld) {
		t.Fatalf("wanted held error, got %v", err)
	}
	if err := lease.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Acquire(ctx, id, "two", time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestListStatesUsesManagedObjectsAndStableOrder(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	store := New(client, "platform-system")
	for _, id := range []onboarding.ServiceIdentity{
		{Team: "zeta", Service: "api"},
		{Team: "alpha", Service: "worker"},
		{Team: "alpha", Service: "api"},
	} {
		spec := stateSpec()
		spec.Identity = id
		if _, err := store.CreateState(ctx, spec, "cluster", "digest"); err != nil {
			t.Fatal(err)
		}
	}
	states, err := store.ListStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []onboarding.ServiceIdentity{
		{Team: "alpha", Service: "api"},
		{Team: "alpha", Service: "worker"},
		{Team: "zeta", Service: "api"},
	}
	if len(states) != len(want) {
		t.Fatalf("ListStates() returned %d states, want %d", len(states), len(want))
	}
	for index := range want {
		if states[index].Identity != want[index] {
			t.Fatalf("ListStates()[%d] = %#v, want %#v", index, states[index].Identity, want[index])
		}
	}
}
