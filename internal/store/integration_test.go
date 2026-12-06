//go:build integration

// checks against Postgres for the row lock the reconciler relies on; run with: make integration
package store_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

func setup(t *testing.T) *store.Postgres {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL not set; run with make integration")
	}
	ctx := context.Background()
	db, err := store.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.TruncateInstances(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.TruncateInstances(context.Background())
		db.Close()
	})
	return db
}

func createPending(t *testing.T, db *store.Postgres) store.Instance {
	t.Helper()
	org, err := db.GetOrgByClientID(context.Background(), "orange-org")
	if err != nil {
		t.Fatal(err)
	}
	in, _, err := db.CreateInstance(context.Background(), store.Instance{
		ID: store.NewID(), OrgID: org.ID, Label: "demo", ProvType: store.BareMetal,
		InstanceType: "bm-gpu-8x", OSProfile: "ubuntu-24.04", Status: store.StatusPending, IdempotencyKey: store.NewID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// a second holder sees the row as not found rather than waiting, and writes inside the lock land on commit
func TestInstanceLockExcludesAndCommits(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	in := createPending(t, db)

	err := db.WithInstanceLock(ctx, in.ID, func(ctx context.Context, s store.Locked, got store.Instance) error {
		if got.ID != in.ID || got.Status != store.StatusPending {
			t.Fatalf("locked row %+v", got)
		}
		if err := db.WithInstanceLock(ctx, in.ID, func(context.Context, store.Locked, store.Instance) error {
			t.Fatal("the row must not be handed out twice")
			return nil
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("second holder: %v, want ErrNotFound", err)
		}
		return s.SetInstanceStatus(ctx, in.ID, store.StatusProvisioning, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetInstance(ctx, in.OrgID, in.ID); got.Status != store.StatusProvisioning {
		t.Fatalf("write inside the lock did not commit: %+v", got)
	}
	if err := db.WithInstanceLock(ctx, "missing", func(context.Context, store.Locked, store.Instance) error { return nil }); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing row: %v, want ErrNotFound", err)
	}
}

// an error from fn rolls the transaction back
func TestInstanceLockRollsBackOnError(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	in := createPending(t, db)

	err := db.WithInstanceLock(ctx, in.ID, func(ctx context.Context, s store.Locked, _ store.Instance) error {
		s.SetInstanceStatus(ctx, in.ID, store.StatusProvisioning, "")
		return errors.New("provider unreachable")
	})
	if err == nil {
		t.Fatal("fn's error must be returned")
	}
	if got, _ := db.GetInstance(ctx, in.OrgID, in.ID); got.Status != store.StatusPending {
		t.Fatalf("rolled-back write is visible: %+v", got)
	}
}

func TestListInstancesInStatus(t *testing.T) {
	db := setup(t)
	ctx := context.Background()
	a := createPending(t, db)
	b := createPending(t, db)
	db.SetInstanceStatus(ctx, b.ID, store.StatusReady, "")

	got, err := db.ListInstancesInStatus(ctx, store.StatusPending, store.StatusProvisioning)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("got %+v", got)
	}
	pending, _ := db.ListPendingOperations(ctx, store.OpCreate)
	if len(pending) != 2 {
		t.Fatalf("expected two pending create operations, got %d", len(pending))
	}
}
