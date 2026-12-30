// Package store owns PostgreSQL access and AES-GCM credential encryption for
// byz-notifications.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrNotFound is returned when a requested row does not exist or is soft-deleted.
var ErrNotFound = errors.New("not found")

// DBTX is satisfied by both *sql.DB and *sql.Tx so store methods compose inside
// transactions without duplicating SQL.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store wraps the Postgres pool and credential cipher.
type Store struct {
	db     *sql.DB
	cipher *Cipher
}

// New builds a Store using the shared pool and AES-GCM credential cipher.
func New(db *sql.DB, cipher *Cipher) *Store {
	return &Store{db: db, cipher: cipher}
}

// DB exposes the underlying pool for health checks and the read-only admin DB viewer.
func (s *Store) DB() *sql.DB { return s.db }

// WithTx executes fn inside a database transaction, rolling back on error.
func (s *Store) WithTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// ProcessedEventExists reports whether a Kafka event_id was already handled.
func ProcessedEventExists(ctx context.Context, q DBTX, eventID string) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM notifications.processed_events WHERE event_id = $1)`,
		eventID,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check processed_events: %w", err)
	}
	return exists, nil
}

// MarkEventProcessed records event_id inside the caller's transaction.
func MarkEventProcessed(ctx context.Context, q DBTX, eventID, eventType string) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO notifications.processed_events (event_id, event_type)
		VALUES ($1, $2)
		ON CONFLICT (event_id) DO NOTHING`,
		eventID, eventType,
	)
	if err != nil {
		return fmt.Errorf("insert processed_events: %w", err)
	}
	return nil
}
