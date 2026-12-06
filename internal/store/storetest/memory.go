package storetest

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

// in-memory implementation of every store interface, shared by the api and ops tests
type Memory struct {
	mu        sync.Mutex
	orgs      map[string]store.Organization
	instances map[string]store.Instance
	ops       map[string]store.Operation
	plans     map[string]store.Plan
	held      map[string]bool // instance ids a WithInstanceLock caller currently holds
	Audit     []store.AuditEntry
	now       func() time.Time
}

func NewMemory(orgs ...store.Organization) *Memory {
	m := &Memory{
		orgs:      map[string]store.Organization{},
		instances: map[string]store.Instance{},
		ops:       map[string]store.Operation{},
		plans:     map[string]store.Plan{},
		held:      map[string]bool{},
		now:       time.Now,
	}
	for _, o := range orgs {
		m.orgs[o.ID] = o
	}
	return m
}

// lets a test move the clock, for lease and plan expiry
func (m *Memory) SetNow(now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = now
}

// ---- organizations ----

func (m *Memory) GetOrgByClientID(_ context.Context, clientID string) (store.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.orgs {
		if o.ClientID == clientID {
			return o, nil
		}
	}
	return store.Organization{}, store.ErrNotFound
}

func (m *Memory) GetOrg(_ context.Context, id string) (store.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.orgs[id]
	if !ok {
		return store.Organization{}, store.ErrNotFound
	}
	return o, nil
}

// ---- instances ----

func (m *Memory) CreateInstance(_ context.Context, in store.Instance) (store.Instance, store.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	org, ok := m.orgs[in.OrgID]
	if !ok {
		return store.Instance{}, store.Operation{}, store.ErrNotFound
	}
	for _, existing := range m.instances {
		if existing.OrgID == in.OrgID && existing.IdempotencyKey == in.IdempotencyKey {
			return store.Instance{}, store.Operation{}, store.ErrDuplicateKey
		}
	}
	if m.used(in.OrgID, in.ProvType, in.IdempotencyKey) >= org.Quota(in.ProvType) {
		return store.Instance{}, store.Operation{}, store.ErrQuotaExceeded
	}
	in.CreatedAt = m.now()
	m.instances[in.ID] = in
	if plan, ok := m.plans[in.IdempotencyKey]; ok && plan.OrgID == in.OrgID {
		now := m.now()
		plan.ExecutedAt = &now
		m.plans[plan.ID] = plan
	}
	op := store.Operation{ID: store.NewID(), InstanceID: in.ID, OrgID: in.OrgID, Type: store.OpCreate, State: store.OpPending,
		CreatedAt: m.now(), UpdatedAt: m.now()}
	m.ops[op.ID] = op
	return in, op, nil
}

func (m *Memory) GetInstance(_ context.Context, org, id string) (store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.instances[id]
	if !ok || in.OrgID != org {
		return store.Instance{}, store.ErrNotFound
	}
	return in, nil
}

func (m *Memory) GetInstanceByKey(_ context.Context, org, key string) (store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, in := range m.instances {
		if in.OrgID == org && in.IdempotencyKey == key {
			return in, nil
		}
	}
	return store.Instance{}, store.ErrNotFound
}

func (m *Memory) ListInstances(_ context.Context, org string) ([]store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.Instance{}
	for _, in := range m.instances {
		if in.OrgID == org {
			out = append(out, in)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// instances holding capacity plus live plans, excluding the plan being executed; caller holds the lock
func (m *Memory) used(orgID string, provType store.ProvType, exceptPlan string) int {
	used := 0
	for _, in := range m.instances {
		if in.OrgID == orgID && in.ProvType == provType && in.Status != store.StatusFailed {
			used++
		}
	}
	for _, p := range m.plans {
		if p.OrgID == orgID && p.ProvType == provType && p.ID != exceptPlan &&
			p.ExecutedAt == nil && p.ExpiresAt.After(m.now()) {
			used++
		}
	}
	return used
}

func (m *Memory) ListInstancesInStatus(_ context.Context, statuses ...store.Status) ([]store.Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.Instance{}
	for _, in := range m.instances {
		for _, s := range statuses {
			if in.Status == s {
				out = append(out, in)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// the lock is released when fn returns; fn's own calls take the mutex as usual
func (m *Memory) WithInstanceLock(ctx context.Context, id string, fn func(context.Context, store.Locked, store.Instance) error) error {
	m.mu.Lock()
	in, ok := m.instances[id]
	if !ok || m.held[id] {
		m.mu.Unlock()
		return store.ErrNotFound
	}
	m.held[id] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.held, id)
		m.mu.Unlock()
	}()
	return fn(ctx, m, in)
}

func (m *Memory) SetInstanceStatus(_ context.Context, id string, status store.Status, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.instances[id]
	if !ok {
		return store.ErrNotFound
	}
	in.Status, in.StatusReason = status, reason
	m.instances[id] = in
	return nil
}

func (m *Memory) SetInstanceNICo(_ context.Context, id, nicoInstanceID, nicoVPCID, ip, consoleURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.instances[id]
	if !ok {
		return store.ErrNotFound
	}
	in.NICoInstanceID, in.NICoVPCID, in.IP, in.ConsoleURL = nicoInstanceID, nicoVPCID, ip, consoleURL
	m.instances[id] = in
	return nil
}

func (m *Memory) RemoveInstance(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.instances[id]; !ok {
		return store.ErrNotFound
	}
	delete(m.instances, id)
	return nil
}

// ---- operations ----

func (m *Memory) CreateOperation(_ context.Context, op store.Operation) (store.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op.State = store.OpPending
	op.CreatedAt, op.UpdatedAt = m.now(), m.now()
	m.ops[op.ID] = op
	return op, nil
}

func (m *Memory) ListPendingOperations(_ context.Context, t store.OpType) ([]store.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.Operation{}
	for _, op := range m.ops {
		if op.Type == t && op.State == store.OpPending {
			out = append(out, op)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *Memory) SaveProgress(_ context.Context, id, step string, attempts int, lastErr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	op, ok := m.ops[id]
	if !ok {
		return store.ErrNotFound
	}
	op.CurrentStep, op.Attempts, op.LastError, op.UpdatedAt = step, attempts, lastErr, m.now()
	m.ops[id] = op
	return nil
}

func (m *Memory) FinishOperation(_ context.Context, id string, state store.OpState, lastErr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	op, ok := m.ops[id]
	if !ok {
		return store.ErrNotFound
	}
	op.State, op.LastError, op.UpdatedAt = state, lastErr, m.now()
	m.ops[id] = op
	return nil
}

func (m *Memory) GetOperation(_ context.Context, org, id string) (store.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op, ok := m.ops[id]
	if !ok || op.OrgID != org {
		return store.Operation{}, store.ErrNotFound
	}
	return op, nil
}

func (m *Memory) FindActiveOperation(_ context.Context, instanceID string, t store.OpType) (*store.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.ops {
		op := m.ops[id]
		if op.InstanceID == instanceID && op.Type == t && (op.State == store.OpPending || op.State == store.OpRunning) {
			return &op, nil
		}
	}
	return nil, nil
}

// ---- test helpers ----

// returns the instance regardless of organization
func (m *Memory) Instance(id string) (store.Instance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.instances[id]
	return in, ok
}

func (m *Memory) Operation(id string) (store.Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op, ok := m.ops[id]
	return op, ok
}

// ---- plans and audit ----

func (m *Memory) ReservePlan(_ context.Context, p store.Plan) (store.Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	org, ok := m.orgs[p.OrgID]
	if !ok {
		return store.Plan{}, store.ErrNotFound
	}
	if m.used(p.OrgID, p.ProvType, "") >= org.Quota(p.ProvType) {
		return store.Plan{}, store.ErrQuotaExceeded
	}
	m.plans[p.ID] = p
	return p, nil
}

func (m *Memory) GetPlan(_ context.Context, org, id string) (store.Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.plans[id]
	if !ok || p.OrgID != org || !p.ExpiresAt.After(m.now()) {
		return store.Plan{}, store.ErrNotFound
	}
	return p, nil
}

func (m *Memory) WriteAudit(_ context.Context, e store.AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Audit = append(m.Audit, e)
	return nil
}
