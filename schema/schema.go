// Package schema embeds byz-notifications' SQL migrations and provides the
// one-time Flyway baseline bridge for existing Java-managed databases.
package schema

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"log/slog"

	"github.com/Syluxso/byz-platform/migrate"
)

//go:embed V*.sql
var files embed.FS

// Name is the Postgres schema owned by byz-notifications.
const Name = "notifications"

// Migrations returns the embedded SQL migrations in order.
func Migrations() ([]migrate.Migration, error) {
	return migrate.FromFS(files, ".")
}

// BaselineFlyway records existing successful Flyway migrations (V1..V6) as
// already applied in notifications.schema_migrations so migrate.Run never
// re-runs DDL against a production database originally migrated by Java.
//
// On a fresh database (no flyway_schema_history table), this is a no-op and
// migrate.Run applies V1..V6 normally.
func BaselineFlyway(ctx context.Context, db *sql.DB, migrations []migrate.Migration, logger *slog.Logger) (int, error) {
	if logger == nil {
		logger = slog.Default()
	}

	var hasFlyway bool
	if err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = $1 AND table_name = 'flyway_schema_history'
		)`, Name).Scan(&hasFlyway); err != nil {
		return 0, fmt.Errorf("schema: check flyway_schema_history: %w", err)
	}
	if !hasFlyway {
		return 0, nil
	}

	if _, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS `+Name); err != nil {
		return 0, fmt.Errorf("schema: create schema %s: %w", Name, err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+Name+`.schema_migrations (
		name       TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		return 0, fmt.Errorf("schema: create schema_migrations: %w", err)
	}

	var existing int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+Name+`.schema_migrations`).Scan(&existing); err != nil {
		return 0, fmt.Errorf("schema: count schema_migrations: %w", err)
	}
	if existing > 0 {
		return 0, nil
	}

	rows, err := db.QueryContext(ctx, `
		SELECT script FROM `+Name+`.flyway_schema_history
		WHERE success = true AND script IS NOT NULL AND script <> ''
		ORDER BY installed_rank`)
	if err != nil {
		return 0, fmt.Errorf("schema: read flyway_schema_history: %w", err)
	}
	defer rows.Close()

	applied := make(map[string]bool)
	for rows.Next() {
		var script string
		if err := rows.Scan(&script); err != nil {
			return 0, fmt.Errorf("schema: scan flyway script: %w", err)
		}
		applied[script] = true
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("schema: iterate flyway scripts: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("schema: begin baseline tx: %w", err)
	}
	defer tx.Rollback()

	baselined := 0
	for _, m := range migrations {
		// Flyway records script with the .sql suffix (e.g. "V1__init.sql");
		// byz-platform/migrate strips ".sql" for schema_migrations.name.
		if !applied[m.Name] && !applied[m.Name+".sql"] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO `+Name+`.schema_migrations (name) VALUES ($1)
			ON CONFLICT (name) DO NOTHING`, m.Name); err != nil {
			return 0, fmt.Errorf("schema: baseline %s: %w", m.Name, err)
		}
		baselined++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("schema: commit baseline tx: %w", err)
	}
	if baselined > 0 {
		logger.Info("baselined flyway migrations", "schema", Name, "count", baselined)
	}
	return baselined, nil
}
