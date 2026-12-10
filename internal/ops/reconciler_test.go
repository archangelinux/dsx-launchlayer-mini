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
	mu          sync.Mutex
	fail        map[string][]error // method name -> errors to return before succeeding
	statuses    []string           // what GetInstance reports on successive calls
	terminating bool               // a deleted instance reports Terminating instead of 404
	created     []string           // NICo instance ids created
	userData    map[string]string  // NICo instance id -> user data sent with the create
	deleted     []string
	rebooted    []string
}

func newFakeNICo() *fakeNICo {
	return &fakeNICo{fail: map[string][]error{}, statuses: []string{nico.InstanceReady}, userData: map[string]string{}}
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
	f.userData[id] = req.UserData
	return nico.Instance{ID: id, Name: req.Name, Status: "Pending"}, nil
}

func (f *fakeNICo) GetInstance(_ context.Context, id string) (nico.Instance, error) {
	if err := f.next("GetInstance"); err != nil {
		return nico.Instance{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deleted {
		if d == id {
			if f.terminating {
				return nico.Instance{ID: id, Status: nico.InstanceTerminating}, nil
			}
			return nico.Instance{}, &nico.Error{Status: 404, Message: "not found"}
		}
	}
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
	goneErr     = &nico.Error{Status: 404, Message: "not found"}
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
	mem  *storetest.Memory
	nico *fakeNICo
	vms  *fakeVMs
	rec  *Reconciler
}

func newHarness() *harness {
	mem := storetest.NewMemory(org)
	n := newFakeNICo()
	v := newFakeVMs()
	r := &Reconciler{Store: mem, NICo: n, VMs: v, Config: Config{
		SiteID: "site-1", VPCType: "FLAT",
		InstanceTypes:    map[string]string{"bm-gpu-8x": "it-1"},
		OperatingSystems: map[string]string{"ubuntu-24.04": "os-1"},
		VMImages:         map[string]string{"ubuntu-24.04": "quay.io/containerdisks/ubuntu:24.04"},
		VMMemory:         map[string]string{"vm-small": "512Mi", "vm-medium": "1Gi"},
		Poll:             time.Millisecond, ReadyTimeout: time.Hour,
	}}
	return &harness{mem: mem, nico: n, vms: v, rec: r}
}

func (h *harness) create(t *testing.T, provType store.ProvType) (store.Instance, store.Operation) {
	t.Helper()
	label, itype := "demo", "bm-gpu-8x"
	if provType == store.VM {
		label, itype = "v", "vm-small"
	}
	in, op, err := h.mem.CreateInstance(context.Background(), store.Instance{
		ID: store.NewID(), OrgID: org.ID, Label: label, ProvType: provType,
		InstanceType: itype, OSProfile: "ubuntu-24.04", Status: store.StatusPending, IdempotencyKey: store.NewID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return in, op
}

func (h *harness) tick(t *testing.T) {
	t.Helper()
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) ticks(t *testing.T, n int) {
	for i := 0; i < n; i++ {
		h.tick(t)
	}
}

func (h *harness) instance(t *testing.T, id string) store.Instance {
	t.Helper()
	in, ok := h.mem.Instance(id)
	if !ok {
		t.Fatalf("instance %s is gone", id)
	}
	return in
}

func (h *harness) operation(t *testing.T, id string) store.Operation {
	t.Helper()
	op, ok := h.mem.Operation(id)
	if !ok {
		t.Fatalf("operation %s is gone", id)
	}
	return op
}

// the first tick sends the create to NICo, the second observes Ready
func TestCreateReachesReadyAcrossTicks(t *testing.T) {
	h := newHarness()
	in, op := h.create(t, store.BareMetal)

	h.tick(t)
	got := h.instance(t, in.ID)
	if got.Status != store.StatusProvisioning || got.NICoInstanceID != "nico-"+in.ID || got.NICoVPCID != "vpc-org-1" {
		t.Fatalf("after first tick: %+v", got)
	}
	if o := h.operation(t, op.ID); o.State != store.OpPending || o.CurrentStep != "wait_ready" {
		t.Fatalf("operation after first tick: %+v", o)
	}

	h.tick(t)
	got = h.instance(t, in.ID)
	if got.Status != store.StatusReady || got.IP != "10.0.0.5" || got.ConsoleURL == "" {
		t.Fatalf("after second tick: %+v", got)
	}
	if o := h.operation(t, op.ID); o.State != store.OpSucceeded || o.CurrentStep != "done" {
		t.Fatalf("operation after second tick: %+v", o)
	}
}

// a retryable create error leaves the row Pending and the next tick tries again
func TestRetryableCreateFailureRetriesNextTick(t *testing.T) {
	h := newHarness()
	h.nico.fail["CreateInstance"] = []error{retryErr, retryErr}
	in, op := h.create(t, store.BareMetal)

	h.tick(t)
	if got := h.instance(t, in.ID); got.Status != store.StatusPending {
		t.Fatalf("after a retryable failure: %+v", got)
	}
	if o := h.operation(t, op.ID); o.Attempts != 1 || o.LastError == "" {
		t.Fatalf("operation must record the attempt: %+v", o)
	}

	h.ticks(t, 2)
	if got := h.instance(t, in.ID); got.Status != store.StatusProvisioning {
		t.Fatalf("after retries: %+v", got)
	}
	if len(h.nico.created) != 1 {
		t.Fatalf("expected exactly one NICo instance, got %d", len(h.nico.created))
	}
}

func TestCreateRetriesExhaustedFails(t *testing.T) {
	h := newHarness()
	h.nico.fail["CreateInstance"] = []error{retryErr, retryErr, retryErr}
	in, op := h.create(t, store.BareMetal)

	h.ticks(t, MaxAttempts)

	if got := h.instance(t, in.ID); got.Status != store.StatusFailed || got.StatusReason == "" {
		t.Fatalf("instance %+v", got)
	}
	if o := h.operation(t, op.ID); o.State != store.OpFailed || o.Attempts != MaxAttempts {
		t.Fatalf("operation %+v", o)
	}
	if len(h.nico.deleted) != 0 {
		t.Fatalf("nothing was created, so nothing should be released: %v", h.nico.deleted)
	}
}

func TestPermanentCreateFailureFailsImmediately(t *testing.T) {
	h := newHarness()
	h.nico.fail["CreateInstance"] = []error{permanentEr}
	in, op := h.create(t, store.BareMetal)

	h.tick(t)

	if got := h.instance(t, in.ID); got.Status != store.StatusFailed {
		t.Fatalf("instance %+v", got)
	}
	if o := h.operation(t, op.ID); o.State != store.OpFailed || o.Attempts != 1 {
		t.Fatalf("permanent errors must not be retried: %+v", o)
	}
}

// NICo reporting Error while provisioning fails the instance and releases the machine
func TestErrorDuringProvisioningReleasesAndFails(t *testing.T) {
	h := newHarness()
	h.nico.statuses = []string{nico.InstanceError}
	in, op := h.create(t, store.BareMetal)

	h.ticks(t, 2)

	got := h.instance(t, in.ID)
	if got.Status != store.StatusFailed || !strings.Contains(got.StatusReason, "Error") {
		t.Fatalf("instance %+v", got)
	}
	if o := h.operation(t, op.ID); o.State != store.OpFailed {
		t.Fatalf("operation %+v", o)
	}
	if len(h.nico.deleted) != 1 || h.nico.deleted[0] != "nico-"+in.ID {
		t.Fatalf("the NICo instance must be released: deleted=%v", h.nico.deleted)
	}
}

// a release that keeps failing flags the instance for a person
func TestReleaseFailureFlags(t *testing.T) {
	h := newHarness()
	h.nico.statuses = []string{nico.InstanceError}
	h.nico.fail["DeleteInstance"] = []error{retryErr, retryErr, retryErr}
	in, _ := h.create(t, store.BareMetal)

	h.ticks(t, 1+MaxAttempts)

	if got := h.instance(t, in.ID); got.Status != store.StatusFlagged {
		t.Fatalf("expected Flagged when the release keeps failing, got %+v", got)
	}
}

// an unreachable NICo during the wait records the error and changes nothing
func TestObservationErrorDoesNotFailInstance(t *testing.T) {
	h := newHarness()
	h.nico.fail["GetInstance"] = []error{retryErr}
	in, op := h.create(t, store.BareMetal)

	h.ticks(t, 2)

	if got := h.instance(t, in.ID); got.Status != store.StatusProvisioning {
		t.Fatalf("instance %+v", got)
	}
	if o := h.operation(t, op.ID); o.State != store.OpPending || o.LastError == "" {
		t.Fatalf("operation %+v", o)
	}

	h.tick(t)
	if got := h.instance(t, in.ID); got.Status != store.StatusReady {
		t.Fatalf("instance after NICo recovers: %+v", got)
	}
}

// the readiness timeout is the only thing that fails a wait on its own
func TestReadyTimeoutFailsAndReleases(t *testing.T) {
	h := newHarness()
	h.nico.statuses = []string{"Pending"}
	in, _ := h.create(t, store.BareMetal)
	h.tick(t)

	h.rec.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	h.tick(t)

	got := h.instance(t, in.ID)
	if got.Status != store.StatusFailed || !strings.Contains(got.StatusReason, "not Ready after") {
		t.Fatalf("instance %+v", got)
	}
	if len(h.nico.deleted) != 1 {
		t.Fatalf("deleted=%v", h.nico.deleted)
	}
}

// a crash after NICo created the instance but before the row left Pending must not create a second one
func TestRecordedIDIsNotCreatedTwice(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)
	h.mem.SetInstanceNICo(context.Background(), in.ID, "nico-"+in.ID, "vpc-org-1", "", "")

	h.ticks(t, 2)

	if len(h.nico.created) != 0 {
		t.Fatalf("must not create a second NICo instance: %v", h.nico.created)
	}
	if got := h.instance(t, in.ID); got.Status != store.StatusReady {
		t.Fatalf("instance %+v", got)
	}
}

// a Ready instance that NICo later reports in Error is failed and released on the next tick
func TestDriftReadyToError(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)
	h.ticks(t, 2)
	if got := h.instance(t, in.ID); got.Status != store.StatusReady {
		t.Fatalf("precondition: %+v", got)
	}

	h.nico.statuses = []string{nico.InstanceError}
	h.tick(t)

	got := h.instance(t, in.ID)
	if got.Status != store.StatusFailed || len(h.nico.deleted) != 1 {
		t.Fatalf("instance %+v deleted=%v", got, h.nico.deleted)
	}
}

// a Ready instance that NICo no longer knows is failed with that reason, and nothing is released
func TestDriftReadyDisappears(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)
	h.ticks(t, 2)

	h.nico.fail["GetInstance"] = []error{goneErr}
	h.tick(t)

	got := h.instance(t, in.ID)
	if got.Status != store.StatusFailed || !strings.Contains(got.StatusReason, "no longer exists") || len(h.nico.deleted) != 0 {
		t.Fatalf("instance %+v deleted=%v", got, h.nico.deleted)
	}
}

func (h *harness) requestDelete(t *testing.T, in store.Instance) store.Operation {
	t.Helper()
	h.mem.SetInstanceStatus(context.Background(), in.ID, store.StatusDeleting, "")
	op, _ := h.mem.CreateOperation(context.Background(), store.Operation{ID: store.NewID(), InstanceID: in.ID, OrgID: org.ID, Type: store.OpDelete})
	return op
}

// delete sends the release and removes the row once NICo no longer has the instance
func TestDeleteReleasesAndRemovesRow(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)
	h.ticks(t, 2)
	op := h.requestDelete(t, in)

	h.tick(t)

	if _, ok := h.mem.Instance(in.ID); ok {
		t.Fatal("row should be removed after delete")
	}
	if o := h.operation(t, op.ID); o.State != store.OpSucceeded {
		t.Fatalf("operation %+v", o)
	}
	if len(h.nico.deleted) != 1 {
		t.Fatalf("deleted=%v", h.nico.deleted)
	}
}

// the row stays while NICo still reports the instance Terminating
func TestDeleteWaitsWhileTerminating(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)
	h.ticks(t, 2)
	op := h.requestDelete(t, in)
	h.nico.terminating = true

	h.tick(t)
	if got := h.instance(t, in.ID); got.Status != store.StatusDeleting {
		t.Fatalf("instance %+v", got)
	}
	if len(h.nico.deleted) != 1 {
		t.Fatalf("the release must be sent once: %v", h.nico.deleted)
	}

	h.nico.terminating = false
	h.tick(t)
	if _, ok := h.mem.Instance(in.ID); ok {
		t.Fatal("row should be removed once NICo answers 404")
	}
	if o := h.operation(t, op.ID); o.State != store.OpSucceeded {
		t.Fatalf("operation %+v", o)
	}
}

// deleting a Failed instance that never reached NICo just removes the row
func TestDeleteWithoutNICoInstanceRemovesRow(t *testing.T) {
	h := newHarness()
	h.nico.fail["CreateInstance"] = []error{permanentEr}
	in, _ := h.create(t, store.BareMetal)
	h.tick(t)
	h.requestDelete(t, in)

	h.tick(t)

	if _, ok := h.mem.Instance(in.ID); ok {
		t.Fatal("row should be removed")
	}
	if len(h.nico.deleted) != 0 {
		t.Fatalf("nothing to release: %v", h.nico.deleted)
	}
}

func (h *harness) requestReboot(t *testing.T, in store.Instance) store.Operation {
	t.Helper()
	op, _ := h.mem.CreateOperation(context.Background(), store.Operation{ID: store.NewID(), InstanceID: in.ID, OrgID: org.ID, Type: store.OpReboot})
	return op
}

func TestRebootRunsOnNextTick(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)
	h.ticks(t, 2)
	op := h.requestReboot(t, in)

	h.tick(t)

	if o := h.operation(t, op.ID); o.State != store.OpSucceeded || len(h.nico.rebooted) != 1 {
		t.Fatalf("reboot: %+v rebooted=%v", o, h.nico.rebooted)
	}
	if got := h.instance(t, in.ID); got.Status != store.StatusReady {
		t.Fatalf("a reboot must not change the instance: %+v", got)
	}
}

func TestRebootRetriesThenFails(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)
	h.ticks(t, 2)

	h.nico.fail["RebootInstance"] = []error{retryErr}
	op := h.requestReboot(t, in)
	h.tick(t)
	if o := h.operation(t, op.ID); o.State != store.OpPending || o.Attempts != 1 {
		t.Fatalf("after a retryable failure: %+v", o)
	}
	h.tick(t)
	if o := h.operation(t, op.ID); o.State != store.OpSucceeded {
		t.Fatalf("after retry: %+v", o)
	}

	h.nico.fail["RebootInstance"] = []error{permanentEr}
	op = h.requestReboot(t, in)
	h.tick(t)
	if o := h.operation(t, op.ID); o.State != store.OpFailed {
		t.Fatalf("permanent failure: %+v", o)
	}
}

// a row another reconciler holds is skipped, not waited for
func TestLockedInstanceIsSkipped(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.BareMetal)

	err := h.mem.WithInstanceLock(context.Background(), in.ID, func(ctx context.Context, _ store.Locked, _ store.Instance) error {
		return h.rec.Tick(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.instance(t, in.ID); got.Status != store.StatusPending || len(h.nico.created) != 0 {
		t.Fatalf("a held row must not be touched: %+v created=%v", got, h.nico.created)
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	h := newHarness()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.rec.Run(ctx)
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

// the vm fake needs two polls, so Ready takes three ticks: create, Scheduling, Running
func TestVMCreateReachesReady(t *testing.T) {
	h := newHarness()
	in, op := h.create(t, store.VM)

	h.ticks(t, 3)

	got := h.instance(t, in.ID)
	ns := kubevirt.NamespaceFor(org.ID)
	if got.Status != store.StatusReady || got.IP != "10.244.0.8" || !strings.Contains(got.ConsoleURL, "virtctl console -n "+ns) {
		t.Fatalf("instance %+v", got)
	}
	if o := h.operation(t, op.ID); o.State != store.OpSucceeded {
		t.Fatalf("operation %+v", o)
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

// a VM that disappears from the cluster while Ready is failed on the next tick
func TestVMDriftDisappears(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.VM)
	h.ticks(t, 3)

	h.vms.mu.Lock()
	delete(h.vms.vms, kubevirt.NamespaceFor(org.ID)+"/"+in.ID)
	h.vms.mu.Unlock()
	h.tick(t)

	if got := h.instance(t, in.ID); got.Status != store.StatusFailed {
		t.Fatalf("instance %+v", got)
	}
}

func TestVMDeleteAndReboot(t *testing.T) {
	h := newHarness()
	in, _ := h.create(t, store.VM)
	h.ticks(t, 3)

	op := h.requestReboot(t, in)
	h.tick(t)
	if o := h.operation(t, op.ID); o.State != store.OpSucceeded || len(h.vms.restarted) != 1 {
		t.Fatalf("reboot: %+v restarted=%v", o, h.vms.restarted)
	}

	op = h.requestDelete(t, in)
	h.tick(t)
	if o := h.operation(t, op.ID); o.State != store.OpSucceeded {
		t.Fatalf("delete: %+v", o)
	}
	if _, ok := h.mem.Instance(in.ID); ok || len(h.vms.deleted) != 1 {
		t.Fatalf("row and VM must both be gone; deleted=%v", h.vms.deleted)
	}
}

func TestVMCreateFailsClearlyWithoutCluster(t *testing.T) {
	h := newHarness()
	h.rec.VMs = nil
	in, op := h.create(t, store.VM)

	h.tick(t)

	got := h.instance(t, in.ID)
	if o := h.operation(t, op.ID); o.State != store.OpFailed || got.Status != store.StatusFailed || !strings.Contains(got.StatusReason, "KubeVirt") {
		t.Fatalf("op %+v instance %+v", o, got)
	}

	h.requestDelete(t, in)
	h.tick(t)
	if _, ok := h.mem.Instance(in.ID); ok {
		t.Fatal("a vm row with no cluster is removed on delete")
	}
}

// the join script a controller supplies travels to the provider as first-boot data
func TestUserDataReachesTheProvider(t *testing.T) {
	h := newHarness()
	in, _, err := h.mem.CreateInstance(context.Background(), store.Instance{
		ID: store.NewID(), OrgID: org.ID, Label: "demo", ProvType: store.BareMetal, InstanceType: "bm-gpu-8x",
		OSProfile: "ubuntu-24.04", Status: store.StatusPending, IdempotencyKey: store.NewID(), UserData: "#cloud-config bare",
	})
	if err != nil {
		t.Fatal(err)
	}
	vm, _, err := h.mem.CreateInstance(context.Background(), store.Instance{
		ID: store.NewID(), OrgID: org.ID, Label: "v", ProvType: store.VM, InstanceType: "vm-small",
		OSProfile: "ubuntu-24.04", Status: store.StatusPending, IdempotencyKey: store.NewID(), UserData: "#cloud-config vm",
	})
	if err != nil {
		t.Fatal(err)
	}

	h.tick(t)

	if got := h.nico.userData["nico-"+in.ID]; got != "#cloud-config bare" {
		t.Fatalf("NICo request user data = %q", got)
	}
	if spec := h.vms.vms[kubevirt.NamespaceFor(org.ID)+"/"+vm.ID]; spec.UserData != "#cloud-config vm" {
		t.Fatalf("VM spec user data = %q", spec.UserData)
	}
}
