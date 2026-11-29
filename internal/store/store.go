package store

import (
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5/pgxpool"
)


type Postgres struct{ pool *pgxpool.Pool }

// New opens a connection pool at startup
func New(ctx context.Context, url string) (*Postgres, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		return nil, err
	}
	return &Postgres{pool: pool}, nil
}

func (p *Postgres) Close() { p.pool.Close() }

//go:embed schema.sql
var schema string

//creates the tables if they do not exist
func (p *Postgres) ApplySchema(ctx context.Context) error {
	_, err := p.pool.Exec(ctx, schema)
	return err
}
