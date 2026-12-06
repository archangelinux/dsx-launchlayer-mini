package store

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// the pgx calls every query uses; both *pgxpool.Pool and pgx.Tx satisfy it
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// db is the pool, or one transaction inside WithInstanceLock
type Postgres struct {
	pool *pgxpool.Pool
	db   querier
}

// opens a connection pool at startup
func New(ctx context.Context, url string) (*Postgres, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		return nil, err
	}
	return &Postgres{pool: pool, db: pool}, nil
}

func (p *Postgres) Close() { p.pool.Close() }

//go:embed schema.sql
var schema string

// creates the tables if they do not exist
func (p *Postgres) ApplySchema(ctx context.Context) error {
	_, err := p.pool.Exec(ctx, schema)
	return err
}
