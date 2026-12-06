package ops

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

// retryable provider errors are tried once per tick up to this many times
const MaxAttempts = 3

// what the reconciler needs from the store
type Store interface {
	store.Locker
	store.Locked
}

// moves every instance toward what its row asks for by reading the provider's state on a timer
// NICo and KubeVirt own the long-running work, so a tick is a few short idempotent calls
type Reconciler struct {
	Store  Store
	NICo   BareMetal
	VMs    VirtualMachines // nil when no cluster is configured
	Config Config
	Now    func() time.Time // overridable so tests can pass the readiness timeout
}

// ticks until ctx is cancelled; ticks never overlap because one loop runs them
func (r *Reconciler) Run(ctx context.Context) {
	t := time.NewTicker(r.Config.Poll)
	defer t.Stop()
	for {
		if err := r.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("reconcile: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// one pass over every instance the provider may have changed and every pending reboot
// a row another replica holds is skipped and seen again next tick
func (r *Reconciler) Tick(ctx context.Context) error {
	ins, err := r.Store.ListInstancesInStatus(ctx, store.StatusPending, store.StatusProvisioning, store.StatusReady, store.StatusDeleting)
	if err != nil {
		return err
	}
	for _, in := range ins {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := r.Store.WithInstanceLock(ctx, in.ID, r.reconcile)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Printf("reconcile %s: %v", in.ID, err)
		}
	}
	reboots, err := r.Store.ListPendingOperations(ctx, store.OpReboot)
	if err != nil {
		return err
	}
	for _, op := range reboots {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := r.Store.WithInstanceLock(ctx, op.InstanceID, func(ctx context.Context, s store.Locked, in store.Instance) error {
			return r.reboot(ctx, s, in, op.ID)
		})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Printf("reboot %s: %v", op.InstanceID, err)
		}
	}
	return nil
}

func (r *Reconciler) backend(t store.ProvType) backend {
	if t == store.VM {
		if r.VMs == nil {
			return noCluster{}
		}
		return virtualMachines{vms: r.VMs, config: r.Config}
	}
	return bareMetal{nico: r.NICo, config: r.Config}
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) reconcile(ctx context.Context, s store.Locked, in store.Instance) error {
	org, err := s.GetOrg(ctx, in.OrgID)
	if err != nil {
		return err
	}
	switch in.Status {
	case store.StatusPending:
		return r.create(ctx, s, org, in)
	case store.StatusProvisioning:
		return r.observe(ctx, s, org, in)
	case store.StatusReady:
		return r.checkDrift(ctx, s, org, in)
	case store.StatusDeleting:
		return r.release(ctx, s, org, in)
	}
	return nil
}

// Pending: send the create; the provider's own workflow takes it from there
func (r *Reconciler) create(ctx context.Context, s store.Locked, org store.Organization, in store.Instance) error {
	op, err := s.FindActiveOperation(ctx, in.ID, store.OpCreate)
	if err != nil {
		return err
	}
	cerr := r.backend(in.ProvType).create(ctx, org, &in)
	// whatever the provider assigned is recorded before anything else, so a retry never creates twice
	if err := s.SetInstanceNICo(ctx, in.ID, in.NICoInstanceID, in.NICoVPCID, in.IP, in.ConsoleURL); err != nil {
		return err
	}
	if cerr != nil {
		attempts := attemptsAfter(op)
		if retryable(cerr) && attempts < MaxAttempts {
			return progress(ctx, s, op, "create", attempts, cerr)
		}
		return r.fail(ctx, s, org, in, op, attempts, cerr)
	}
	if err := s.SetInstanceStatus(ctx, in.ID, store.StatusProvisioning, ""); err != nil {
		return err
	}
	return progress(ctx, s, op, "wait_ready", 0, nil)
}

// Provisioning: a definitive state from the provider or the timeout moves the row; errors only wait
func (r *Reconciler) observe(ctx context.Context, s store.Locked, org store.Organization, in store.Instance) error {
	op, err := s.FindActiveOperation(ctx, in.ID, store.OpCreate)
	if err != nil {
		return err
	}
	obs, err := r.backend(in.ProvType).observe(ctx, org, in)
	if err != nil {
		return progress(ctx, s, op, "wait_ready", attemptsOf(op), err)
	}
	switch {
	case obs.Ready:
		if err := s.SetInstanceNICo(ctx, in.ID, in.NICoInstanceID, in.NICoVPCID, obs.IP, obs.Console); err != nil {
			return err
		}
		if err := s.SetInstanceStatus(ctx, in.ID, store.StatusReady, ""); err != nil {
			return err
		}
		return finish(ctx, s, op, attemptsOf(op), store.OpSucceeded, "")
	case obs.Failed != "":
		return r.fail(ctx, s, org, in, op, attemptsOf(op), errors.New(obs.Failed))
	case obs.Gone:
		return r.failWithoutRelease(ctx, s, in, op, attemptsOf(op), "instance "+in.NICoInstanceID+" no longer exists at the provider")
	}
	if r.now().After(in.CreatedAt.Add(r.Config.ReadyTimeout)) {
		return r.fail(ctx, s, org, in, op, attemptsOf(op),
			fmt.Errorf("instance not Ready after %s", r.Config.ReadyTimeout))
	}
	return nil
}

// Ready: the provider is re-read so a machine that breaks or vanishes later is noticed
func (r *Reconciler) checkDrift(ctx context.Context, s store.Locked, org store.Organization, in store.Instance) error {
	obs, err := r.backend(in.ProvType).observe(ctx, org, in)
	if err != nil {
		return nil // a provider that cannot be reached says nothing about the machine
	}
	switch {
	case obs.Failed != "":
		return r.fail(ctx, s, org, in, nil, 0, errors.New(obs.Failed))
	case obs.Gone:
		return r.failWithoutRelease(ctx, s, in, nil, 0, "instance no longer exists at the provider")
	}
	return nil
}

// Deleting: send the release, then remove the row once the provider no longer has the instance
func (r *Reconciler) release(ctx context.Context, s store.Locked, org store.Organization, in store.Instance) error {
	op, err := s.FindActiveOperation(ctx, in.ID, store.OpDelete)
	if err != nil {
		return err
	}
	b := r.backend(in.ProvType)
	if err := b.release(ctx, org, in); err != nil {
		attempts := attemptsAfter(op)
		if retryable(err) && attempts < MaxAttempts {
			return progress(ctx, s, op, "release", attempts, err)
		}
		return r.flag(ctx, s, in, op, attempts, "release failed: "+err.Error())
	}
	obs, err := b.observe(ctx, org, in)
	if err != nil {
		return progress(ctx, s, op, "wait_gone", attemptsOf(op), err)
	}
	if !obs.Gone {
		return progress(ctx, s, op, "wait_gone", attemptsOf(op), nil)
	}
	if err := s.RemoveInstance(ctx, in.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return finish(ctx, s, op, attemptsOf(op), store.OpSucceeded, "")
}

// a reboot is the one imperative command; it runs once per tick until it succeeds or gives up
func (r *Reconciler) reboot(ctx context.Context, s store.Locked, in store.Instance, opID string) error {
	op, err := s.GetOperation(ctx, in.OrgID, opID)
	if err != nil {
		return err
	}
	if op.State != store.OpPending {
		return nil
	}
	org, err := s.GetOrg(ctx, in.OrgID)
	if err != nil {
		return err
	}
	if err := r.backend(in.ProvType).reboot(ctx, org, in); err != nil {
		attempts := op.Attempts + 1
		if retryable(err) && attempts < MaxAttempts {
			return progress(ctx, s, &op, "reboot", attempts, err)
		}
		return finish(ctx, s, &op, attempts, store.OpFailed, err.Error())
	}
	return finish(ctx, s, &op, op.Attempts, store.OpSucceeded, "")
}

// releases whatever the provider holds, then marks the instance Failed with the cause
// a release that keeps failing flags the instance instead, since a machine may remain allocated
func (r *Reconciler) fail(ctx context.Context, s store.Locked, org store.Organization, in store.Instance, op *store.Operation, attempts int, cause error) error {
	if err := r.backend(in.ProvType).release(ctx, org, in); err != nil {
		attempts++
		if retryable(err) && attempts < MaxAttempts {
			return progress(ctx, s, op, "release", attempts, fmt.Errorf("%v; release failed: %v", cause, err))
		}
		return r.flag(ctx, s, in, op, attempts, fmt.Sprintf("release failed after %v: %v", cause, err))
	}
	if err := s.SetInstanceStatus(ctx, in.ID, store.StatusFailed, cause.Error()); err != nil {
		return err
	}
	return finish(ctx, s, op, attempts, store.OpFailed, cause.Error())
}

func (r *Reconciler) failWithoutRelease(ctx context.Context, s store.Locked, in store.Instance, op *store.Operation, attempts int, reason string) error {
	if err := s.SetInstanceStatus(ctx, in.ID, store.StatusFailed, reason); err != nil {
		return err
	}
	return finish(ctx, s, op, attempts, store.OpFailed, reason)
}

// something may remain allocated at the provider that a person must release
func (r *Reconciler) flag(ctx context.Context, s store.Locked, in store.Instance, op *store.Operation, attempts int, reason string) error {
	if err := s.SetInstanceStatus(ctx, in.ID, store.StatusFlagged, reason); err != nil {
		return err
	}
	return finish(ctx, s, op, attempts, store.OpFailed, reason)
}

func attemptsOf(op *store.Operation) int {
	if op == nil {
		return 0
	}
	return op.Attempts
}

func attemptsAfter(op *store.Operation) int { return attemptsOf(op) + 1 }

// records where an operation is and why it last failed; a nil op has nothing to record on
func progress(ctx context.Context, s store.Locked, op *store.Operation, step string, attempts int, err error) error {
	if op == nil {
		return nil
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	return s.SaveProgress(ctx, op.ID, step, attempts, msg)
}

func finish(ctx context.Context, s store.Locked, op *store.Operation, attempts int, state store.OpState, lastErr string) error {
	if op == nil {
		return nil
	}
	if err := s.SaveProgress(ctx, op.ID, "done", attempts, lastErr); err != nil {
		return err
	}
	return s.FinishOperation(ctx, op.ID, state, lastErr)
}
