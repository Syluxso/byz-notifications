package schema

import (
	"context"
	"os"
	"testing"

	"github.com/Syluxso/byz-platform/migrate"
	pstore "github.com/Syluxso/byz-platform/store"
)

func TestFreshAndFlywayBaseline(t *testing.T) {
	dsn := os.Getenv("TEST_DB_URL")
	if dsn == "" {
		t.Skip("TEST_DB_URL not set")
	}
	ctx := context.Background()
	db, err := pstore.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	// 1. Fresh DB: no flyway_schema_history -> migrate.Run applies V1..V6.
	if _, err := db.ExecContext(ctx, `DROP SCHEMA IF EXISTS notifications CASCADE`); err != nil {
		t.Fatalf("drop schema: %v", err)
	}
	migs, err := Migrations()
	if err != nil {
		t.Fatalf("Migrations: %v", err)
	}
	if len(migs) != 6 {
		t.Fatalf("expected 6 migrations, got %d", len(migs))
	}
	if n, err := BaselineFlyway(ctx, db, migs, nil); err != nil || n != 0 {
		t.Fatalf("fresh baseline: n=%d err=%v, want 0 nil", n, err)
	}
	if err := migrate.Run(ctx, db, migrate.Options{Schema: Name, Migrations: migs}); err != nil {
		t.Fatalf("migrate fresh: %v", err)
	}

	// 2. Flyway-seeded DB: simulate existing prod DB with flyway_schema_history and no schema_migrations.
	if _, err := db.ExecContext(ctx, `DROP TABLE notifications.schema_migrations`); err != nil {
		t.Fatalf("drop schema_migrations: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE notifications.flyway_schema_history (
			installed_rank INT PRIMARY KEY,
			script TEXT NOT NULL,
			success BOOLEAN NOT NULL
		)`); err != nil {
		t.Fatalf("create flyway table: %v", err)
	}
	for i, m := range migs {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO notifications.flyway_schema_history (installed_rank, script, success) VALUES ($1, $2, true)`,
			i+1, m.Name+".sql"); err != nil {
			t.Fatalf("insert flyway row: %v", err)
		}
	}

	baselined, err := BaselineFlyway(ctx, db, migs, nil)
	if err != nil || baselined != 6 {
		t.Fatalf("flyway baseline: n=%d err=%v, want 6 nil", baselined, err)
	}
	// Running migrate.Run afterwards must be a no-op (would fail if V1 re-ran without IF NOT EXISTS).
	if err := migrate.Run(ctx, db, migrate.Options{Schema: Name, Migrations: migs}); err != nil {
		t.Fatalf("migrate after baseline must be no-op: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications.schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if count != 6 {
		t.Fatalf("schema_migrations count=%d, want 6", count)
	}
}
