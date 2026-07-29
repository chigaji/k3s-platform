package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/chigaji/platform-cli/pkg/onboarding"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const indexName = "platform-cli-service-index"

type Clock interface{ Now() time.Time }
type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }

// KubernetesStore implements onboarding state, global service indexing, and leases.
type KubernetesStore struct {
	client    kubernetes.Interface
	namespace string
	clock     Clock
}

func New(client kubernetes.Interface, namespace string) *KubernetesStore {
	return NewWithClock(client, namespace, realClock{})
}
func NewWithClock(client kubernetes.Interface, namespace string, clock Clock) *KubernetesStore {
	if clock == nil {
		clock = realClock{}
	}
	return &KubernetesStore{client: client, namespace: namespace, clock: clock}
}

func objectName(id onboarding.ServiceIdentity) string {
	sum := sha256.Sum256([]byte(id.Team + "/" + id.Service))
	return "platform-cli-onboarding-" + hex.EncodeToString(sum[:8])
}
func labels(id onboarding.ServiceIdentity) map[string]string {
	return map[string]string{"app.kubernetes.io/managed-by": "platform-cli", "platform.chigaji.dev/type": "onboarding", "platform.chigaji.dev/team": id.Team, "platform.chigaji.dev/service": id.Service, "platform.chigaji.dev/state-version": strconv.Itoa(onboarding.CurrentSchemaVersion)}
}
func initialState(s onboarding.ServiceSpec, uid, digest string, now time.Time) *onboarding.OnboardingState {
	steps := make([]onboarding.StepState, len(onboarding.OrderedStepNames))
	for i, name := range onboarding.OrderedStepNames {
		steps[i] = onboarding.StepState{Name: name, Status: onboarding.StepPending}
	}
	return &onboarding.OnboardingState{SchemaVersion: onboarding.CurrentSchemaVersion, ClusterUID: uid, Identity: s.Identity, Spec: s, SpecDigest: digest, Generation: 1, Phase: onboarding.PhasePending, StartedAt: now, UpdatedAt: now, Steps: steps}
}
func encode(s *onboarding.OnboardingState) (string, error) {
	copy := *s
	copy.ResourceVersion = ""
	b, err := json.Marshal(&copy)
	if err != nil {
		return "", fmt.Errorf("encode onboarding state: %w", err)
	}
	return string(b), nil
}
func decode(cm *corev1.ConfigMap) (*onboarding.OnboardingState, error) {
	raw := cm.Data["state.json"]
	if raw == "" {
		return nil, fmt.Errorf("onboarding state ConfigMap has no state.json")
	}
	var s onboarding.OnboardingState
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, fmt.Errorf("decode onboarding state")
	}
	if s.SchemaVersion != onboarding.CurrentSchemaVersion {
		return nil, fmt.Errorf("unsupported onboarding state schema %d", s.SchemaVersion)
	}
	s.ResourceVersion = cm.ResourceVersion
	return &s, nil
}

func (s *KubernetesStore) CreateState(ctx context.Context, svc onboarding.ServiceSpec, uid, digest string) (*onboarding.OnboardingState, error) {
	if uid == "" || digest == "" {
		return nil, fmt.Errorf("cluster UID and spec digest are required")
	}
	now := s.clock.Now()
	state := initialState(onboarding.CanonicalizeMutable(svc), uid, digest, now)
	raw, err := encode(state)
	if err != nil {
		return nil, err
	}
	cm, err := s.client.CoreV1().ConfigMaps(s.namespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: objectName(svc.Identity), Namespace: s.namespace, Labels: labels(svc.Identity)}, Data: map[string]string{"state.json": raw}}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil, onboarding.ErrStateExists
	}
	if err != nil {
		return nil, fmt.Errorf("create onboarding state")
	}
	state.ResourceVersion = cm.ResourceVersion
	return state, nil
}
func (s *KubernetesStore) LoadState(ctx context.Context, id onboarding.ServiceIdentity) (*onboarding.OnboardingState, error) {
	cm, err := s.client.CoreV1().ConfigMaps(s.namespace).Get(ctx, objectName(id), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, onboarding.ErrStateNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load onboarding state")
	}
	state, err := decode(cm)
	if err != nil {
		return nil, err
	}
	if state.Identity != id {
		return nil, fmt.Errorf("onboarding state identity does not match its object name")
	}
	return state, nil
}

// ListStates returns every platform-managed onboarding state in stable
// team/service order. It never discovers services from workload namespaces.
func (s *KubernetesStore) ListStates(ctx context.Context) ([]*onboarding.OnboardingState, error) {
	items, err := s.client.CoreV1().ConfigMaps(s.namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/managed-by=platform-cli,platform.chigaji.dev/type=onboarding"})
	if err != nil {
		return nil, fmt.Errorf("list onboarding states")
	}
	out := make([]*onboarding.OnboardingState, 0, len(items.Items))
	for index := range items.Items {
		current, decodeErr := decode(&items.Items[index])
		if decodeErr != nil {
			return nil, decodeErr
		}
		out = append(out, current)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Identity.Team == out[j].Identity.Team {
			return out[i].Identity.Service < out[j].Identity.Service
		}
		return out[i].Identity.Team < out[j].Identity.Team
	})
	return out, nil
}
func (s *KubernetesStore) UpdateMutableSpec(ctx context.Context, svc onboarding.ServiceSpec) (*onboarding.OnboardingState, error) {
	svc = onboarding.CanonicalizeMutable(svc)
	return s.mutate(ctx, svc, func(st *onboarding.OnboardingState) error {
		st.Spec.Members = append([]string(nil), svc.Members...)
		st.Spec.Annotations = map[string]string{}
		for k, v := range svc.Annotations {
			st.Spec.Annotations[k] = v
		}
		return nil
	})
}
func (s *KubernetesStore) mutate(ctx context.Context, svc onboarding.ServiceSpec, fn func(*onboarding.OnboardingState) error) (*onboarding.OnboardingState, error) {
	cm, err := s.client.CoreV1().ConfigMaps(s.namespace).Get(ctx, objectName(svc.Identity), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, onboarding.ErrStateNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load onboarding state for update")
	}
	state, err := decode(cm)
	if err != nil {
		return nil, err
	}
	if state.SpecDigest == "" || state.Identity != svc.Identity {
		return nil, onboarding.ErrStateConflict
	}
	if err := fn(state); err != nil {
		return nil, err
	}
	state.Generation++
	state.UpdatedAt = s.clock.Now()
	raw, err := encode(state)
	if err != nil {
		return nil, err
	}
	cm.Data["state.json"] = raw
	updated, err := s.client.CoreV1().ConfigMaps(s.namespace).Update(ctx, cm, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) {
		return nil, onboarding.ErrStateConflict
	}
	if err != nil {
		return nil, fmt.Errorf("update onboarding state")
	}
	state.ResourceVersion = updated.ResourceVersion
	return state, nil
}
func findStep(s *onboarding.OnboardingState, name string) (*onboarding.StepState, error) {
	for i := range s.Steps {
		if s.Steps[i].Name == name {
			return &s.Steps[i], nil
		}
	}
	return nil, fmt.Errorf("unknown onboarding step %q", name)
}
func (s *KubernetesStore) MarkStepRunning(ctx context.Context, svc onboarding.ServiceSpec, step, op string) (*onboarding.OnboardingState, error) {
	return s.mutate(ctx, svc, func(st *onboarding.OnboardingState) error {
		x, err := findStep(st, step)
		if err != nil {
			return err
		}
		now := s.clock.Now()
		x.Status = onboarding.StepRunning
		x.Attempts++
		x.OperationID = op
		x.StartedAt = &now
		x.CompletedAt = nil
		st.Phase = onboarding.PhaseRunning
		st.LastError = nil
		return nil
	})
}
func (s *KubernetesStore) SaveStep(ctx context.Context, svc onboarding.ServiceSpec, step string, result onboarding.StepResult) (*onboarding.OnboardingState, error) {
	return s.mutate(ctx, svc, func(st *onboarding.OnboardingState) error {
		x, err := findStep(st, step)
		if err != nil {
			return err
		}
		now := s.clock.Now()
		x.Status = onboarding.StepComplete
		x.Result = &result
		x.CompletedAt = &now
		st.LastError = nil
		complete := true
		for i := range st.Steps {
			complete = complete && st.Steps[i].Status == onboarding.StepComplete
		}
		if complete {
			st.Phase = onboarding.PhaseComplete
		} else {
			st.Phase = onboarding.PhaseRunning
		}
		return nil
	})
}
func (s *KubernetesStore) FailStep(ctx context.Context, svc onboarding.ServiceSpec, step string, stateErr onboarding.StateError) (*onboarding.OnboardingState, error) {
	return s.mutate(ctx, svc, func(st *onboarding.OnboardingState) error {
		x, err := findStep(st, step)
		if err != nil {
			return err
		}
		if stateErr.Code == "RESOURCE_OWNERSHIP_CONFLICT" {
			x.Status = onboarding.StepConflict
		} else {
			x.Status = onboarding.StepFailed
		}
		stateErr.Step = step
		st.LastError = &stateErr
		st.Phase = onboarding.PhaseFailed
		return nil
	})
}
func (s *KubernetesStore) DeleteState(ctx context.Context, id onboarding.ServiceIdentity) error {
	err := s.client.CoreV1().ConfigMaps(s.namespace).Delete(ctx, objectName(id), metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete onboarding state")
	}
	return nil
}

type indexValue struct {
	Identity   onboarding.ServiceIdentity `json:"identity"`
	ClusterUID string                     `json:"clusterUID"`
}

func (s *KubernetesStore) Reserve(ctx context.Context, id onboarding.ServiceIdentity, uid string) error {
	for attempt := 0; attempt < 5; attempt++ {
		cm, err := s.client.CoreV1().ConfigMaps(s.namespace).Get(ctx, indexName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: indexName, Namespace: s.namespace, Labels: map[string]string{"app.kubernetes.io/managed-by": "platform-cli", "platform.chigaji.dev/type": "service-index"}}, Data: map[string]string{}}
			cm, err = s.client.CoreV1().ConfigMaps(s.namespace).Create(ctx, cm, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("load service index")
		}
		if raw, ok := cm.Data[id.Service]; ok {
			var existing indexValue
			if json.Unmarshal([]byte(raw), &existing) != nil {
				return fmt.Errorf("service index entry is invalid")
			}
			if existing.Identity == id && existing.ClusterUID == uid {
				return nil
			}
			return fmt.Errorf("%w: service name %q is reserved for %s/%s", onboarding.ErrOwnershipConflict, id.Service, existing.Identity.Team, existing.Identity.Service)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		b, _ := json.Marshal(indexValue{id, uid})
		cm.Data[id.Service] = string(b)
		_, err = s.client.CoreV1().ConfigMaps(s.namespace).Update(ctx, cm, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reserve service name")
		}
		return nil
	}
	return onboarding.ErrStateConflict
}
func (s *KubernetesStore) Lookup(ctx context.Context, service string) (onboarding.ServiceIdentity, bool, error) {
	cm, err := s.client.CoreV1().ConfigMaps(s.namespace).Get(ctx, indexName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return onboarding.ServiceIdentity{}, false, nil
	}
	if err != nil {
		return onboarding.ServiceIdentity{}, false, fmt.Errorf("load service index")
	}
	raw, ok := cm.Data[service]
	if !ok {
		return onboarding.ServiceIdentity{}, false, nil
	}
	var v indexValue
	if json.Unmarshal([]byte(raw), &v) != nil {
		return onboarding.ServiceIdentity{}, false, fmt.Errorf("service index entry is invalid")
	}
	return v.Identity, true, nil
}
func (s *KubernetesStore) Release(ctx context.Context, id onboarding.ServiceIdentity) error {
	for attempt := 0; attempt < 5; attempt++ {
		cm, err := s.client.CoreV1().ConfigMaps(s.namespace).Get(ctx, indexName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("load service index")
		}
		raw, ok := cm.Data[id.Service]
		if !ok {
			return nil
		}
		var v indexValue
		if json.Unmarshal([]byte(raw), &v) != nil || v.Identity != id {
			return onboarding.ErrOwnershipConflict
		}
		delete(cm.Data, id.Service)
		_, err = s.client.CoreV1().ConfigMaps(s.namespace).Update(ctx, cm, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("release service name")
		}
		return nil
	}
	return onboarding.ErrStateConflict
}

func (s *KubernetesStore) Acquire(ctx context.Context, id onboarding.ServiceIdentity, holder string, duration time.Duration) (onboarding.Lease, error) {
	if holder == "" || duration <= 0 {
		return nil, fmt.Errorf("lease holder and positive duration are required")
	}
	name := objectName(id)
	now := metav1.NewMicroTime(s.clock.Now())
	seconds := int32(duration / time.Second)
	api := s.client.CoordinationV1().Leases(s.namespace)
	l, err := api.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		l = &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.namespace, Labels: labels(id)}, Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &seconds, AcquireTime: &now, RenewTime: &now}}
		l, err = api.Create(ctx, l, metav1.CreateOptions{})
	} else if err == nil {
		if !available(l, holder, s.clock.Now()) {
			return nil, onboarding.ErrLeaseHeld
		}
		l.Spec.HolderIdentity = &holder
		l.Spec.LeaseDurationSeconds = &seconds
		l.Spec.RenewTime = &now
		if l.Spec.AcquireTime == nil {
			l.Spec.AcquireTime = &now
		}
		l, err = api.Update(ctx, l, metav1.UpdateOptions{})
	}
	if apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) {
		return nil, onboarding.ErrLeaseHeld
	}
	if err != nil {
		return nil, fmt.Errorf("acquire onboarding lease")
	}
	return &kubeLease{store: s, name: name, holder: holder, duration: duration, lost: make(chan struct{})}, nil
}
func available(l *coordinationv1.Lease, holder string, now time.Time) bool {
	if l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity == "" || *l.Spec.HolderIdentity == holder {
		return true
	}
	base := l.Spec.RenewTime
	if base == nil {
		base = l.Spec.AcquireTime
	}
	if base == nil || l.Spec.LeaseDurationSeconds == nil {
		return false
	}
	return base.Add(time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second).Before(now)
}

type kubeLease struct {
	store        *KubernetesStore
	name, holder string
	duration     time.Duration
	lost         chan struct{}
	once         sync.Once
}

func (l *kubeLease) Lost() <-chan struct{} { return l.lost }
func (l *kubeLease) lose()                 { l.once.Do(func() { close(l.lost) }) }
func (l *kubeLease) Renew(ctx context.Context) error {
	api := l.store.client.CoordinationV1().Leases(l.store.namespace)
	obj, err := api.Get(ctx, l.name, metav1.GetOptions{})
	if err != nil {
		l.lose()
		return onboarding.ErrLeaseLost
	}
	if obj.Spec.HolderIdentity == nil || *obj.Spec.HolderIdentity != l.holder {
		l.lose()
		return onboarding.ErrLeaseLost
	}
	now := metav1.NewMicroTime(l.store.clock.Now())
	seconds := int32(l.duration / time.Second)
	obj.Spec.RenewTime = &now
	obj.Spec.LeaseDurationSeconds = &seconds
	if _, err = api.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		l.lose()
		return onboarding.ErrLeaseLost
	}
	return nil
}
func (l *kubeLease) Release(ctx context.Context) error {
	api := l.store.client.CoordinationV1().Leases(l.store.namespace)
	obj, err := api.Get(ctx, l.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load onboarding lease for release")
	}
	if obj.Spec.HolderIdentity == nil || *obj.Spec.HolderIdentity != l.holder {
		return onboarding.ErrLeaseLost
	}
	err = api.Delete(ctx, l.name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &obj.UID, ResourceVersion: &obj.ResourceVersion}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("release onboarding lease")
	}
	return nil
}

var _ onboarding.StateStore = (*KubernetesStore)(nil)
var _ onboarding.ServiceIndex = (*KubernetesStore)(nil)
var _ onboarding.LeaseManager = (*KubernetesStore)(nil)
