package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// one unit of background work on one instance
type Operation struct {
	ID           string     `json:"id"`
	InstanceID   string     `json:"instance_id"`
	OrgID        string     `json:"org_id"`
	Type         OpType     `json:"type"`
	State        OpState    `json:"state"`
	CurrentStep  string     `json:"current_step,omitempty"`
	Attempts     int        `json:"attempts"`
	LastError    string     `json:"last_error,omitempty"`
	ClaimedUntil *time.Time `json:"-"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type OpType string

const (
	OpCreate OpType = "create"
	OpDelete OpType = "delete"
	OpReboot OpType = "reboot"
)

type OpState string

const (
	OpPending   OpState = "pending"
	OpRunning   OpState = "running"
	OpSucceeded OpState = "succeeded"
	OpFailed    OpState = "failed"
)

type OperationStore interface {
	CreateOperation(ctx context.Context, op Operation) (Operation, error)
	// returns nil, nil when no operation is claimable
	ClaimOperation(ctx context.Context, lease time.Duration) (*Operation, error)
	// extends the lease of a running operation
	RenewLease(ctx context.Context, id string, lease time.Duration) error
	SaveProgress(ctx context.Context, id, step string, attempts int, lastErr string) error
	FinishOperation(ctx context.Context, id string, state OpState, lastErr string) error
	GetOperation(ctx context.Context, org, id string) (Operation, error)
	// returns the pending or running operation of this type for an instance, or nil
	FindActiveOperation(ctx context.Context, instanceID string, t OpType) (*Operation, error)
}

const operationColumns = `id, instance_id, org_id, type, state, current_step, attempts, last_error,
	claimed_until, created_at, updated_at`

func scanOperation(row pgx.Row) (Operation, error) {
	var op Operation
	err := row.Scan(&op.ID, &op.InstanceID, &op.OrgID, &op.Type, &op.State, &op.CurrentStep,
		&op.Attempts, &op.LastError, &op.ClaimedUntil, &op.CreatedAt, &op.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	return op, err
}

func (p *Postgres) CreateOperation(ctx context.Context, op Operation) (Operation, error) {
	return scanOperation(p.pool.QueryRow(ctx, `insert into operations
		(id, instance_id, org_id, type, state)
		values ($1, $2, $3, $4, $5)
		returning `+operationColumns,
		op.ID, op.InstanceID, op.OrgID, op.Type, OpPending))
}

// takes the oldest claimable operation and leases it in one statement
// skip locked lets concurrent workers each receive a different row
func (p *Postgres) ClaimOperation(ctx context.Context, lease time.Duration) (*Operation, error) {
	op, err := scanOperation(p.pool.QueryRow(ctx, `update operations
		set state = $1, claimed_until = now() + $2, updated_at = now()
		where id = (
			select id from operations
			where state in ($3, $1) and (claimed_until is null or claimed_until < now())
			order by created_at
			limit 1
			for update skip locked
		)
		returning `+operationColumns,
		OpRunning, lease, OpPending))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &op, nil
}

func (p *Postgres) RenewLease(ctx context.Context, id string, lease time.Duration) error {
	_, err := p.pool.Exec(ctx, `update operations set claimed_until = now() + $2, updated_at = now() where id = $1`, id, lease)
	return err
}

func (p *Postgres) SaveProgress(ctx context.Context, id, step string, attempts int, lastErr string) error {
	_, err := p.pool.Exec(ctx, `update operations
		set current_step = $2, attempts = $3, last_error = $4, updated_at = now()
		where id = $1`, id, step, attempts, lastErr)
	return err
}

func (p *Postgres) FinishOperation(ctx context.Context, id string, state OpState, lastErr string) error {
	_, err := p.pool.Exec(ctx, `update operations
		set state = $2, last_error = $3, claimed_until = null, updated_at = now()
		where id = $1`, id, state, lastErr)
	return err
}

func (p *Postgres) GetOperation(ctx context.Context, org, id string) (Operation, error) {
	return scanOperation(p.pool.QueryRow(ctx,
		`select `+operationColumns+` from operations where org_id=$1 and id=$2`, org, id))
}

func (p *Postgres) FindActiveOperation(ctx context.Context, instanceID string, t OpType) (*Operation, error) {
	op, err := scanOperation(p.pool.QueryRow(ctx, `select `+operationColumns+` from operations
		where instance_id=$1 and type=$2 and state in ($3, $4)
		order by created_at desc limit 1`, instanceID, t, OpPending, OpRunning))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &op, nil
}
