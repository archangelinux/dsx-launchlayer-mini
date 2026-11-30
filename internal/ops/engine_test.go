package ops

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/clients/nico"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store/storetest"
)

// NICo fake whose methods fail according to a programmed queue of errors
type fakeNICo struct {
	mu       sync.Mutex
	fail     map[string][]error // method name -> errors to return before succeeding
	statuses []string           // what GetInstance reports on successive calls
	created  []string           // NICo instance ids created
	deleted  []string
	rebooted []string
}

func newFakeNICo() *fakeNICo {
	return &fakeNICo{fail: map[string][]error{}, statuses: []string{nico.InstanceReady}}
}

func (f *fakeNICo) next(method string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := f.fail[method]
	if len(q) == 0 {
		return nil
	}
	f.fail[method] = q[1:]
	return q[0]
}

func (f *fakeNICo) EnsureVPC(_ context.Context, req nico.CreateVPCRequest) (nico.VPC, error) {
	if err := f.next("EnsureVPC"); err != nil {
		return nico.VPC{}, err
	}
	return nico.VPC{ID: "vpc-" + req.Name, Name: req.Name, Status: "Ready"}, nil
}

func (f *fakeNICo) CreateInstance(_ context.Context, req nico.CreateInstanceRequest) (nico.Instance, error) {
	if err := f.next("CreateInstance"); err != nil {
		return nico.Instance{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := "nico-" + req.Name
	f.created = append(f.created, id)
	return nico.Instance{ID: id, Name: req.Name, Status: "Pending"}, nil
}

func (f *fakeNICo) GetInstance(_ context.Context, id string) (nico.Instance, error) {
	if err := f.next("GetInstance"); err != nil {
		return nico.Instance{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	status := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return nico.Instance{ID: id, Status: status, SerialConsoleURL: "ssh://" + id,
		Interfaces: []nico.Interface{{IPAddresses: []string{"10.0.0.5"}, Status: "Ready"}}}, nil
}

func (f *fakeNICo) DeleteInstance(_ context.Context, id string) error {
	if err := f.next("DeleteInstance"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeNICo) RebootInstance(_ context.Context, id string) error {
	if err := f.next("RebootInstance"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rebooted = append(f.rebooted, id)
	return nil
}

var (
	retryErr    = &nico.Error{Status: 503, Message: "core unavailable", Retryable: true}
	permanentEr = &nico.Error{Status: 400, Message: "bad request", Retryable: false}
)

var org = store.Organization{ID: "org-1", ClientID: "orange-org", BMQuota: 5, VMQuota: 5, NICoTenantID: "tenant-1"}

type harness struct {
	mem    *storetest.Memory
	nico   *fakeNICo
	engine *Engine
}

func newHarness() *harness {
	mem := storetest.NewMemory(org)
	n := newFakeNICo()
	steps := &Steps{Instances: mem, NICo: n, Config: Config{
		SiteID: "site-1", VPCType: "FLAT",
		InstanceTypes:    map[string]string{"bm-gpu-8x": "it-1"},
		OperatingSystems: map[string]string{"ubuntu-24.04": "os-1"},
		Poll:             time.Millisecond, ReadyTimeout: time.Second,
	}}
	e := &Engine{Ops: mem, Instances: mem, Orgs: mem, Steps: steps,
		Lease: time.Minute, Poll: time.Millisecond,
		Sleep: func(context.Context, time.Duration) {}, // no real backoff waits in tests
	}
	return &harness{mem: mem, nico: n, engine: e}
}

func (h *harness) createInstance(t *testing.T) (store.Instance, store.Operation) {
	t.Helper()
	in, op, err := h.mem.CreateInstance(context.Background(), store.Instance{
		ID: store.NewID(), OrgID: org.ID, Label: "demo", ProvType: "bare_metal",
		InstanceType: "bm-gpu-8x", OSProfile: "ubuntu-24.04", Status: store.StatusPending, IdempotencyKey: store.NewID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return in, op
}

// claims and processes one operation
func (h *harness) runOne(t *testing.T) store.Operation {
	t.Helper()
	op, err := h.mem.ClaimOperation(context.Background(), time.Minute)
	if err != nil || op == nil {
		t.Fatalf("nothing to claim: %v", err)
	}
	h.engine.process(context.Background(), *op)
	got, _ := h.mem.Operation(op.ID)
	return got
}

func TestCreateSucceeds(t *testing.T) {
	h := newHarness()
	in, _ := h.createInstance(t)

	op := h.runOne(t)

	if op.State != store.OpSucceeded || op.CurrentStep != stepDone {
		t.Fatalf("operation %+v", op)
	}
	got, _ := h.mem.Instance(in.ID)
	if got.Status != store.StatusReady || got.IP != "10.0.0.5" || got.NICoInstanceID != "nico-"+in.ID || got.NICoVPCID != "vpc-org-1" {
		t.Fatalf("instance %+v", got)
	}
}

func TestRetryableFailureRecovers(t *testing.T) {
	h := newHarness()
	h.nico.fail["CreateInstance"] = []error{retryErr, retryErr} // two failures, then success
	in, _ := h.createInstance(t)

	op := h.runOne(t)

	if op.State != store.OpSucceeded {
		t.Fatalf("operation %+v", op)
	}
	if got, _ := h.mem.Instance(in.ID); got.Status != store.StatusReady {
		t.Fatalf("instance %+v", got)
	}
	if len(h.nico.created) != 1 {
		t.Fatalf("expected exactly one NICo instance, got %d", len(h.nico.created))
	}
}

func TestRetriesExhaustedUndoesAndFails(t *testing.T) {
	h := newHarness()
	h.nico.fail["GetInstance"] = []error{retryErr, retryErr, retryErr} // wait_ready never succeeds
	in, _ := h.createInstance(t)

	op := h.runOne(t)

	if op.State != store.OpFailed || op.Attempts != MaxAttempts {
		t.Fatalf("operation %+v", op)
	}
	got, _ := h.mem.Instance(in.ID)
	if got.Status != store.StatusFailed || got.StatusReason == "" {
		t.Fatalf("instance %+v", got)
	}
	if len(h.nico.deleted) != 1 || h.nico.deleted[0] != "nico-"+in.ID {
		t.Fatalf("the created NICo instance must be released on failure; deleted=%v", h.nico.deleted)
	}
}

func TestPermanentFailureFailsImmediately(t *testing.T) {
	h := newHarness()
	h.nico.fail["CreateInstance"] = []error{permanentEr}
	in, _ := h.createInstance(t)

	op := h.runOne(t)

	if op.State != store.OpFailed || op.Attempts != 1 {
		t.Fatalf("permanent errors must not be retried: %+v", op)
	}
	if got, _ := h.mem.Instance(in.ID); got.Status != store.StatusFailed {
		t.Fatalf("instance %+v", got)
	}
	if len(h.nico.deleted) != 0 {
		t.Fatalf("nothing was created, so nothing should be deleted: %v", h.nico.deleted)
	}
}

func TestUndoFailureFlags(t *testing.T) {
	h := newHarness()
	h.nico.statuses = []string{nico.InstanceError}                                  // wait_ready fails permanently
	h.nico.fail["DeleteInstance"] = []error{retryErr, retryErr, retryErr, retryErr} // and the undo cannot release it
	in, _ := h.createInstance(t)

	op := h.runOne(t)

	if op.State != store.OpFailed {
		t.Fatalf("operation %+v", op)
	}
	if got, _ := h.mem.Instance(in.ID); got.Status != store.StatusFlagged {
		t.Fatalf("expected Flagged when the undo keeps failing, got %+v", got)
	}
}

func TestResumesFromSavedStep(t *testing.T) {
	h := newHarness()
	in, op := h.createInstance(t)

	// simulate a worker that completed the first two steps and died before wait_ready
	h.mem.SetInstanceNICo(context.Background(), in.ID, "nico-"+in.ID, "vpc-org-1", "", "")
	h.mem.SaveProgress(context.Background(), op.ID, "wait_ready", 0, "")

	got := h.runOne(t)

	if got.State != store.OpSucceeded {
		t.Fatalf("operation %+v", got)
	}
	if len(h.nico.created) != 0 {
		t.Fatalf("resumed run must not create a second NICo instance: %v", h.nico.created)
	}
	if inst, _ := h.mem.Instance(in.ID); inst.Status != store.StatusReady {
		t.Fatalf("instance %+v", inst)
	}
}

func TestDeleteReleasesAndRemovesRow(t *testing.T) {
	h := newHarness()
	in, _ := h.createInstance(t)
	h.runOne(t) // create

	h.mem.SetInstanceStatus(context.Background(), in.ID, store.StatusDeleting, "")
	h.mem.CreateOperation(context.Background(), store.Operation{ID: store.NewID(), InstanceID: in.ID, OrgID: org.ID, Type: store.OpDelete})

	op := h.runOne(t)

	if op.State != store.OpSucceeded {
		t.Fatalf("operation %+v", op)
	}
	if _, ok := h.mem.Instance(in.ID); ok {
		t.Fatal("row should be removed after delete")
	}
	if len(h.nico.deleted) != 1 {
		t.Fatalf("deleted=%v", h.nico.deleted)
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	h := newHarness()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.engine.Run(ctx, 2)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestNotFoundIsPermanent(t *testing.T) {
	if retryable(&nico.Error{Status: 404}) || retryable(errors.New("plain")) {
		t.Fatal("only retryable NICo errors and ErrRetry should retry")
	}
	if !retryable(ErrRetry) {
		t.Fatal("ErrRetry should retry")
	}
}
