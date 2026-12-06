package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// locks the organization row so concurrent creates and plans for one org run one at a time
func lockOrg(ctx context.Context, tx pgx.Tx, org string) (Organization, error) {
	return scanOrg(tx.QueryRow(ctx, `select `+orgColumns+` from organizations where id=$1 for update`, org))
}

// instances that hold capacity plus plans that hold a slot while they are live
// a plan is live until it is executed or expires, so expiry releases the slot with no sweeper
// exceptPlan is the plan being executed, so it is not counted against its own create
func usedQuota(ctx context.Context, tx pgx.Tx, org string, t ProvType, exceptPlan string) (int, error) {
	var used int
	err := tx.QueryRow(ctx, `select
		(select count(*) from instances where org_id=$1 and prov_type=$2 and status <> $3)
		+ (select count(*) from plans where org_id=$1 and prov_type=$2
			and executed_at is null and expires_at > now() and id <> $4)`,
		org, t, StatusFailed, exceptPlan).Scan(&used)
	return used, err
}
