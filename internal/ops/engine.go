package ops

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/clients/nico"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

// step name recorded once every step has run, so a reclaim after a crash does not start over
const stepDone = "done"

type Engine struct {
	Ops       store.OperationStore
	Instances store.InstanceStore
	Orgs      store.OrganizationStore
	Steps     *Steps
	Lease     time.Duration                              // how long a claim lasts before another worker may take over
	Poll      time.Duration                              // how long an idle worker sleeps between claim attempts
	Sleep     func(ctx context.Context, d time.Duration) // overridable so tests do not wait for backoff
}

// runs workers until ctx is cancelled and returns once they have all stopped
func (e *Engine) Run(ctx context.Context, workers int) {
	if e.Sleep == nil {
		e.Sleep = sleep
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1) //increment counter
		go func() {
			defer wg.Done() //decrement counter when worker returns
			e.worker(ctx)
		}()
	}
	wg.Wait() //blocks until the counter reaches 0 
}

func (e *Engine) worker(ctx context.Context) {
	for ctx.Err() == nil {
		op, err := e.Ops.ClaimOperation(ctx, e.Lease)
		if err != nil {
			log.Printf("claim: %v", err)
		}
		if op == nil {
			e.Sleep(ctx, e.Poll)
			continue
		}
		e.process(ctx, *op)
	}
}

// runs one claimed operation from its saved step to the end, or to failure
func (e *Engine) process(ctx context.Context, op store.Operation) {
	in, err := e.Instances.GetInstance(ctx, op.OrgID, op.InstanceID)
	if err != nil {
		e.Ops.FinishOperation(ctx, op.ID, store.OpFailed, "instance: "+err.Error())
		return
	}
	org, err := e.Orgs.GetOrg(ctx, op.OrgID)
	if err != nil {
		e.Ops.FinishOperation(ctx, op.ID, store.OpFailed, "organization: "+err.Error())
		return
	}
	env := Env{Org: org, Renew: func(ctx context.Context) { e.Ops.RenewLease(ctx, op.ID, e.Lease) }}
	steps := e.Steps.For(op.Type, in.ProvType)

	start := 0
	if op.CurrentStep == stepDone {
		start = len(steps)
	}
	for i, s := range steps {
		if s.Name == op.CurrentStep {
			start = i
		}
	}

	attempts := op.Attempts
	for i := start; i < len(steps); i++ {
		step := steps[i]
		for {
			err := step.Run(ctx, &in, env)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return // shutting down: the lease expires and another worker resumes from current_step
			}
			attempts++
			e.Ops.SaveProgress(ctx, op.ID, step.Name, attempts, err.Error())
			if !retryable(err) || attempts >= MaxAttempts {
				e.fail(ctx, op, &in, env, steps[:i], err)
				return
			}
			e.Sleep(ctx, delay(attempts))
		}
		attempts = 0
		next := stepDone
		if i+1 < len(steps) {
			next = steps[i+1].Name
		}
		e.Ops.SaveProgress(ctx, op.ID, next, 0, "")
	}
	e.Ops.FinishOperation(ctx, op.ID, store.OpSucceeded, "")
}

// undoes the completed steps in reverse and records the outcome on the instance
func (e *Engine) fail(ctx context.Context, op store.Operation, in *store.Instance, env Env, completed []Step, cause error) {
	switch op.Type {
	case store.OpCreate:
		if err := e.undo(ctx, in, env, completed); err != nil {
			e.flag(ctx, op, in, "undo failed after "+cause.Error()+": "+err.Error())
			return
		}
		e.Instances.SetInstanceStatus(ctx, in.ID, store.StatusFailed, cause.Error())
	case store.OpDelete:
		e.flag(ctx, op, in, cause.Error())
		return
	case store.OpReboot:
		// the instance is unchanged; only the operation records the failure
	}
	e.Ops.FinishOperation(ctx, op.ID, store.OpFailed, cause.Error())
}

func (e *Engine) undo(ctx context.Context, in *store.Instance, env Env, completed []Step) error {
	for i := len(completed) - 1; i >= 0; i-- {
		if completed[i].Undo == nil {
			continue
		}
		var err error
		for attempt := 1; attempt <= MaxAttempts; attempt++ {
			if err = completed[i].Undo(ctx, in, env); err == nil || !retryable(err) {
				break
			}
			e.Sleep(ctx, delay(attempt))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// something may remain allocated in NICo that a person must release
func (e *Engine) flag(ctx context.Context, op store.Operation, in *store.Instance, reason string) {
	e.Instances.SetInstanceStatus(ctx, in.ID, store.StatusFlagged, reason)
	e.Ops.FinishOperation(ctx, op.ID, store.OpFailed, reason)
}

func retryable(err error) bool {
	return nico.IsRetryable(err) || errors.Is(err, ErrRetry)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
