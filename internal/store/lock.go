package store

import "context"

// what a reconcile pass may do while it holds an instance row
type Locked interface {
	InstanceStore
	OperationStore
	OrganizationStore
}

type Locker interface {
	// runs fn with the instance row locked against other reconcilers and commits what fn wrote
	// ErrNotFound when the row is gone or another holder has it, so the caller skips it
	WithInstanceLock(ctx context.Context, id string, fn func(ctx context.Context, s Locked, in Instance) error) error
}

// skip locked turns a row another replica holds into no row, which the caller treats as not found
func (p *Postgres) WithInstanceLock(ctx context.Context, id string, fn func(ctx context.Context, s Locked, in Instance) error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	in, err := scanInstance(tx.QueryRow(ctx,
		`select `+instanceColumns+` from instances where id=$1 for update skip locked`, id))
	if err != nil {
		return err
	}
	if err := fn(ctx, &Postgres{pool: p.pool, db: tx}, in); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
