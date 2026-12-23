package migrations_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"

	"go.miloapis.com/ipam/internal/testdb"
)

// Migration 010's foreign key locks ipam_objects against writers. Behind an
// open writer, the migration stops at its lock_timeout, so later writers do not
// queue behind it. A second run after the writer ends applies it.
func TestMigration010StopsBehindAnOpenWriter(t *testing.T) {
	pool := testdb.Pool(t, testdb.MaxConns(4))
	ctx := context.Background()
	db := openAtVersion(t, pool, 9)

	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin writer: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `LOCK TABLE ipam_objects IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatalf("writer lock: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- goose.UpByOne(db, ".") }()
	select {
	case err := <-done:
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("010 behind an open writer returned %v, want lock_not_available (55P03)", err)
		}
	case <-time.After(30 * time.Second):
		_ = writer.Rollback(ctx)
		t.Fatalf("010 still waited behind an open writer after 30s, then returned %v: it sets no lock_timeout", <-done)
	}

	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("end writer: %v", err)
	}
	if err := goose.UpByOne(db, "."); err != nil {
		t.Fatalf("010 after the writer ended: %v", err)
	}
}
