package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// a validated create request an agent may execute once within its lifetime
type Plan struct {
	ID        string          `json:"plan_id"`
	OrgID     string          `json:"-"`
	Request   json.RawMessage `json:"request"`
	ExpiresAt time.Time       `json:"expires_at"`
}

type PlanStore interface {
	CreatePlan(ctx context.Context, p Plan) (Plan, error)
	// ErrNotFound for another organization's plan or an expired one
	GetPlan(ctx context.Context, org, id string) (Plan, error)
}

func (p *Postgres) CreatePlan(ctx context.Context, plan Plan) (Plan, error) {
	err := p.pool.QueryRow(ctx, `insert into plans (id, org_id, request, expires_at)
		values ($1, $2, $3, $4) returning id, org_id, request, expires_at`,
		plan.ID, plan.OrgID, plan.Request, plan.ExpiresAt).
		Scan(&plan.ID, &plan.OrgID, &plan.Request, &plan.ExpiresAt)
	return plan, err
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
