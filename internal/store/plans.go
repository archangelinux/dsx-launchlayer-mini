package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// a validated create request an agent may execute once within its lifetime
// while it is live it holds one quota slot of its prov_type
type Plan struct {
	ID         string          `json:"plan_id"`
	OrgID      string          `json:"-"`
	ProvType   ProvType        `json:"-"`
	Request    json.RawMessage `json:"request"`
	ExpiresAt  time.Time       `json:"expires_at"`
	ExecutedAt *time.Time      `json:"-"`
}

type PlanStore interface {
	// ErrQuotaExceeded when instances and live plans already fill the quota
	ReservePlan(ctx context.Context, p Plan) (Plan, error)
	// ErrNotFound for another organization's plan or an expired one
	GetPlan(ctx context.Context, org, id string) (Plan, error)
}

func (p *Postgres) ReservePlan(ctx context.Context, plan Plan) (Plan, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Plan{}, err
	}
	defer tx.Rollback(ctx)

	org, err := lockOrg(ctx, tx, plan.OrgID)
	if err != nil {
		return Plan{}, err
	}
	used, err := usedQuota(ctx, tx, plan.OrgID, plan.ProvType, "")
	if err != nil {
		return Plan{}, err
	}
	if used >= org.Quota(plan.ProvType) {
		return Plan{}, ErrQuotaExceeded
	}
	err = tx.QueryRow(ctx, `insert into plans (id, org_id, prov_type, request, expires_at)
		values ($1, $2, $3, $4, $5) returning id, org_id, prov_type, request, expires_at`,
		plan.ID, plan.OrgID, plan.ProvType, plan.Request, plan.ExpiresAt).
		Scan(&plan.ID, &plan.OrgID, &plan.ProvType, &plan.Request, &plan.ExpiresAt)
	if err != nil {
		return Plan{}, err
	}
	return plan, tx.Commit(ctx)
}

func (p *Postgres) GetPlan(ctx context.Context, org, id string) (Plan, error) {
	var plan Plan
	err := p.pool.QueryRow(ctx, `select id, org_id, request, expires_at from plans
		where org_id=$1 and id=$2 and expires_at > now()`, org, id).
		Scan(&plan.ID, &plan.OrgID, &plan.Request, &plan.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, ErrNotFound
	}
	return plan, err
}
