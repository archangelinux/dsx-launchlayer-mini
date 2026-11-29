package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Organization is one row of the organizations table. Organizations are seeded
// by the operator rather than created through the API.
type Organization struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	ClientID  string    `json:"client_id"`
	BMQuota   int       `json:"bm_quota"`
	VMQuota   int       `json:"vm_quota"`
	CreatedAt time.Time `json:"created_at"`
}

// OrganizationStore resolves the organization behind an authenticated client.
type OrganizationStore interface {
	GetOrgByClientID(ctx context.Context, clientID string) (Organization, error)
}

const orgColumns = `id, name, client_id, bm_quota, vm_quota, created_at`

func scanOrg(row pgx.Row) (Organization, error) {
	var o Organization
	err := row.Scan(&o.ID, &o.Name, &o.ClientID, &o.BMQuota, &o.VMQuota, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Organization{}, ErrNotFound
	}
	return o, err
}

func (p *Postgres) GetOrgByClientID(ctx context.Context, clientID string) (Organization, error) {
	return scanOrg(p.pool.QueryRow(ctx,
		`select `+orgColumns+` from organizations where client_id=$1`, clientID))
}
