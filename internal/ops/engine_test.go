package ops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/clients/kubevirt"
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

// KubeVirt fake: VMs become Ready on the second poll unless told to fail
type fakeVMs struct {
	mu         sync.Mutex
	fail       map[string][]error
	namespaces []string
	vms        map[string]kubevirt.VMSpec
	polls      map[string]int
	deleted    []string
	restarted  []string
}

func newFakeVMs() *fakeVMs {
	return &fakeVMs{fail: map[string][]error{}, vms: map[string]kubevirt.VMSpec{}, polls: map[string]int{}}
}

func (f *fakeVMs) next(method string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := f.fail[method]
	if len(q) == 0 {
		return nil
	}
	f.fail[method] = q[1:]
	return q[0]
}

func (f *fakeVMs) EnsureNamespace(_ context.Context, name string) error {
	if err := f.next("EnsureNamespace"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.namespaces = append(f.namespaces, name)
	return nil
}

func (f *fakeVMs) CreateVM(_ context.Context, spec kubevirt.VMSpec) error {
	if err := f.next("CreateVM"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vms[spec.Namespace+"/"+spec.Name] = spec
	return nil
}

func (f *fakeVMs) GetVM(_ context.Context, ns, name string) (kubevirt.Status, error) {
	if err := f.next("GetVM"); err != nil {
		return kubevirt.Status{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := ns + "/" + name
	if _, ok := f.vms[key]; !ok {
		return kubevirt.Status{}, nil
	}
	f.polls[key]++
	if f.polls[key] < 2 {
		return kubevirt.Status{Exists: true, Phase: "Scheduling"}, nil
	}
	return kubevirt.Status{Exists: true, Ready: true, Phase: "Running", IP: "10.244.0.8"}, nil
}

func (f *fakeVMs) DeleteVM(_ context.Context, ns, name string) error {
	if err := f.next("DeleteVM"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.vms, ns+"/"+name)
	f.deleted = append(f.deleted, name)
	return nil
}

func (f *fakeVMs) RestartVM(_ context.Context, ns, name string) error {
	if err := f.next("RestartVM"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarted = append(f.restarted, name)
	return nil
}

type harness struct {
	mem    *storetest.Memory
	nico   *fakeNICo
	vms    *fakeVMs
	engine *Engine
}

func newHarness() *harness {
	mem := storetest.NewMemory(org)
	n := newFakeNICo()
	v := newFakeVMs()
	steps := &Steps{Instances: mem, NICo: n, VMs: v, Config: Config{
		SiteID: "site-1", VPCType: "FLAT",
		InstanceTypes:    map[string]string{"bm-gpu-8x": "it-1"},
		OperatingSystems: map[string]string{"ubuntu-24.04": "os-1"},
		VMImages:         map[string]string{"ubuntu-24.04": "quay.io/containerdisks/ubuntu:24.04"},
		VMMemory:         map[string]string{"vm-small": "512Mi", "vm-medium": "1Gi"},
		Poll:             time.Millisecond, ReadyTimeout: time.Second,
	}}
	e := &Engine{Ops: mem, Instances: mem, Orgs: mem, Steps: steps,
		Lease: time.Minute, Poll: time.Millisecond,
		Sleep: func(context.Context, time.Duration) {}, // no real backoff waits in tests
	}
	return &harness{mem: mem, nico: n, vms: v, engine: e}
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

func (h *harness) createVM(t *testing.T) (store.Instance, store.Operation) {
	t.Helper()
	in, op, err := h.mem.CreateInstance(context.Background(), store.Instance{
		ID: store.NewID(), OrgID: org.ID, Label: "v", ProvType: "vm",
		InstanceType: "vm-small", OSProfile: "ubuntu-24.04", Status: store.StatusPending, IdempotencyKey: store.NewID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return in, op
}

func TestVMCreateSucceeds(t *testing.T) {
	h := newHarness()
	in, _ := h.createVM(t)

	op := h.runOne(t)

	if op.State != store.OpSucceeded {
		t.Fatalf("operation %+v", op)
	}
	got, _ := h.mem.Instance(in.ID)
	ns := kubevirt.NamespaceFor(org.ID)
	if got.Status != store.StatusReady || got.IP != "10.244.0.8" || !strings.Contains(got.ConsoleURL, "virtctl console -n "+ns) {
		t.Fatalf("instance %+v", got)
	}
	if len(h.vms.namespaces) != 1 || h.vms.namespaces[0] != ns {
		t.Fatalf("namespace must be ensured first: %v", h.vms.namespaces)
	}
	if spec := h.vms.vms[ns+"/"+in.ID]; spec.Image != "quay.io/containerdisks/ubuntu:24.04" || spec.Memory != "512Mi" {
		t.Fatalf("vm spec %+v", spec)
	}
	if len(h.nico.created) != 0 {
		t.Fatal("a vm create must not touch NICo")
	}
}

func TestVMCreateFailureUndoesTheVM(t *testing.T) {
	h := newHarness()
	h.vms.fail["GetVM"] = []error{permanentEr}
	in, _ := h.createVM(t)

	op := h.runOne(t)

	if op.State != store.OpFailed {
		t.Fatalf("operation %+v", op)
	}
	if got, _ := h.mem.Instance(in.ID); got.Status != store.StatusFailed {
		t.Fatalf("instance %+v", got)
	}
	if len(h.vms.deleted) != 1 || h.vms.deleted[0] != in.ID {
		t.Fatalf("the VM must be deleted on failure: %v", h.vms.deleted)
	}
}

func TestVMDeleteAndReboot(t *testing.T) {
	h := newHarness()
	in, _ := h.createVM(t)
	h.runOne(t)

	h.mem.CreateOperation(context.Background(), store.Operation{ID: store.NewID(), InstanceID: in.ID, OrgID: org.ID, Type: store.OpReboot})
	if op := h.runOne(t); op.State != store.OpSucceeded || len(h.vms.restarted) != 1 {
		t.Fatalf("reboot: %+v restarted=%v", op, h.vms.restarted)
	}

	h.mem.SetInstanceStatus(context.Background(), in.ID, store.StatusDeleting, "")
	h.mem.CreateOperation(context.Background(), store.Operation{ID: store.NewID(), InstanceID: in.ID, OrgID: org.ID, Type: store.OpDelete})
	if op := h.runOne(t); op.State != store.OpSucceeded {
		t.Fatalf("delete: %+v", op)
	}
	if _, ok := h.mem.Instance(in.ID); ok || len(h.vms.deleted) != 1 {
		t.Fatalf("row and VM must both be gone; deleted=%v", h.vms.deleted)
	}
}

func TestVMCreateFailsClearlyWithoutCluster(t *testing.T) {
	h := newHarness()
	h.engine.Steps.VMs = nil
	in, _ := h.createVM(t)

	op := h.runOne(t)
	got, _ := h.mem.Instance(in.ID)
	if op.State != store.OpFailed || got.Status != store.StatusFailed || !strings.Contains(got.StatusReason, "KubeVirt") {
		t.Fatalf("op %+v instance %+v", op, got)
	}
}
