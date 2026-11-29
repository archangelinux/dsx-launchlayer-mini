package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type Instance struct {
	ID             string    `json:"id"`
	OrgID          string    `json:"org_id"`
	Label          string    `json:"label"`
	ProvType       string    `json:"prov_type"`
	InstanceType   string    `json:"instance_type"`
	OSProfile      string    `json:"os_profile"`
	Status         Status    `json:"status"`
	StatusReason   string    `json:"status_reason,omitempty"`
	IdempotencyKey string    `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}

type InstanceStore interface {
	CreateInstance(ctx context.Context, in Instance) (Instance, error)
	GetInstance(ctx context.Context, org, id string) (Instance, error)
	GetInstanceByKey(ctx context.Context, org, key string) (Instance, error)
	ListInstances(ctx context.Context, org string) ([]Instance, error)
	DeleteInstance(ctx context.Context, org, id string) error
}

const instanceColumns = `id, org_id, label, prov_type, instance_type, os_profile,
	status, status_reason, idempotency_key, created_at`

func scanInstance(row pgx.Row) (Instance, error) {
	var in Instance
	err := row.Scan(&in.ID, &in.OrgID, &in.Label, &in.ProvType, &in.InstanceType,
		&in.OSProfile, &in.Status, &in.StatusReason, &in.IdempotencyKey, &in.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Instance{}, ErrNotFound
	}
	return in, err
}

func (p *Postgres) CreateInstance(ctx context.Context, in Instance) (Instance, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Instance{}, err
	}
	defer tx.Rollback(ctx)

	// lock the organization row so concurrent creates for the same org run one at a time
	var bmQuota, vmQuota int
	err = tx.QueryRow(ctx, `select bm_quota, vm_quota from organizations where id=$1 for update`,
		in.OrgID).Scan(&bmQuota, &vmQuota)
	if errors.Is(err, pgx.ErrNoRows) {
		return Instance{}, ErrNotFound
	}
	if err != nil {
		return Instance{}, err
	}

	// a retried request must return the original instance even when the org is at quota
	var exists bool
	err = tx.QueryRow(ctx, `select exists (select 1 from instances where org_id=$1 and idempotency_key=$2)`,
		in.OrgID, in.IdempotencyKey).Scan(&exists)
	if err != nil {
		return Instance{}, err
	}
	if exists {
		return Instance{}, ErrDuplicateKey
	}

	quota := vmQuota
	if in.ProvType == "bare_metal" {
		quota = bmQuota
	}
	var used int
	err = tx.QueryRow(ctx, `select count(*) from instances where org_id=$1 and prov_type=$2 and status <> $3`,
		in.OrgID, in.ProvType, StatusFailed).Scan(&used)
	if err != nil {
		return Instance{}, err
	}
	if used >= quota {
		return Instance{}, ErrQuotaExceeded
	}

	created, err := scanInstance(tx.QueryRow(ctx, `insert into instances
		(id, org_id, label, prov_type, instance_type, os_profile, status, idempotency_key)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		returning `+instanceColumns,
		in.ID, in.OrgID, in.Label, in.ProvType, in.InstanceType, in.OSProfile, in.Status, in.IdempotencyKey))
	if err != nil {
		return Instance{}, err
	}
	return created, tx.Commit(ctx)
}

func (p *Postgres) GetInstance(ctx context.Context, org, id string) (Instance, error) {
	return scanInstance(p.pool.QueryRow(ctx,
		`select `+instanceColumns+` from instances where org_id=$1 and id=$2`, org, id))
}

// called by the create handler after ErrDuplicateKey to return the instance the earlier request created
func (p *Postgres) GetInstanceByKey(ctx context.Context, org, key string) (Instance, error) {
	return scanInstance(p.pool.QueryRow(ctx,
		`select `+instanceColumns+` from instances where org_id=$1 and idempotency_key=$2`, org, key))
}

func (p *Postgres) ListInstances(ctx context.Context, org string) ([]Instance, error) {
	rows, err := p.pool.Query(ctx,
		`select `+instanceColumns+` from instances where org_id=$1 order by created_at`, org)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Instance{}
	for rows.Next() {
		in, err := scanInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

func (p *Postgres) DeleteInstance(ctx context.Context, org, id string) error {
	tag, err := p.pool.Exec(ctx, `delete from instances where org_id=$1 and id=$2`, org, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// empties the instances table for integration tests
func (p *Postgres) TruncateInstances(ctx context.Context) error {
	_, err := p.pool.Exec(ctx, `truncate instances`)
	return err
}
