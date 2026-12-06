package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type Organization struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ClientID string `json:"client_id"`
	BMQuota  int    `json:"bm_quota"`
	VMQuota  int    `json:"vm_quota"`
	// NICo tenant this organization provisions under
	NICoTenantID string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

func (o Organization) Quota(t ProvType) int {
	switch t {
	case BareMetal:
		return o.BMQuota
	case VM:
		return o.VMQuota
	}
	return 0
}

type OrganizationStore interface {
	GetOrgByClientID(ctx context.Context, clientID string) (Organization, error)
	GetOrg(ctx context.Context, id string) (Organization, error)
}

const orgColumns = `id, name, client_id, bm_quota, vm_quota, nico_tenant_id, created_at`

func scanOrg(row pgx.Row) (Organization, error) {
	var o Organization
	err := row.Scan(&o.ID, &o.Name, &o.ClientID, &o.BMQuota, &o.VMQuota, &o.NICoTenantID, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Organization{}, ErrNotFound
	}
	return o, err
}

func (p *Postgres) GetOrgByClientID(ctx context.Context, clientID string) (Organization, error) {
	return scanOrg(p.pool.QueryRow(ctx,
		`select `+orgColumns+` from organizations where client_id=$1`, clientID))
}

func (p *Postgres) GetOrg(ctx context.Context, id string) (Organization, error) {
	return scanOrg(p.pool.QueryRow(ctx, `select `+orgColumns+` from organizations where id=$1`, id))
}
