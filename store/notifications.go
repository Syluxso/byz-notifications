package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// Notification mirrors notifications.notifications and serializes to the exact
// Java NotificationResponse JSON shape (data is a raw JSON string).
type Notification struct {
	ID             string     `json:"id"`
	OrganizationID string     `json:"-"`
	TenantID       *string    `json:"tenantId"`
	UserID         *string    `json:"userId"`
	Channel        string     `json:"channel"`
	Status         string     `json:"status"`
	DeliveryMode   string     `json:"-"`
	Title          string     `json:"title"`
	Message        string     `json:"message"`
	Link           *string    `json:"link"`
	Data           *string    `json:"data"`
	Source         *string    `json:"source"`
	Priority       string     `json:"priority"`
	ReadAt         *time.Time `json:"readAt"`
	CreatedAt      time.Time  `json:"createdAt"`
}

// CreateNotificationParams holds fields required to insert a notification row.
type CreateNotificationParams struct {
	OrganizationID string
	TenantID       *string
	UserID         *string
	Channel        string
	Status         string
	DeliveryMode   string
	Title          string
	Message        string
	Link           *string
	Data           *string
	Source         *string
	Priority       string
}

const notificationCols = `
	id, organization_id, tenant_id, user_id, channel, status, delivery_mode,
	title, message, link, data::text, source, priority, read_at, created_at`

func scanNotification(row interface{ Scan(dest ...any) error }) (Notification, error) {
	var n Notification
	err := row.Scan(
		&n.ID, &n.OrganizationID, &n.TenantID, &n.UserID,
		&n.Channel, &n.Status, &n.DeliveryMode,
		&n.Title, &n.Message, &n.Link, &n.Data,
		&n.Source, &n.Priority, &n.ReadAt, &n.CreatedAt,
	)
	if err == nil {
		n.CreatedAt = n.CreatedAt.UTC()
		if n.ReadAt != nil {
			t := n.ReadAt.UTC()
			n.ReadAt = &t
		}
	}
	return n, err
}

// CreateNotification inserts one notification row inside db or tx.
func CreateNotification(ctx context.Context, q DBTX, p CreateNotificationParams) (Notification, error) {
	if p.Channel == "" {
		p.Channel = "in_app"
	}
	if p.Status == "" {
		p.Status = "unread"
	}
	if p.DeliveryMode == "" {
		p.DeliveryMode = "direct"
	}
	if p.Priority == "" {
		p.Priority = "normal"
	}
	row := q.QueryRowContext(ctx, `
		INSERT INTO notifications.notifications (
			organization_id, tenant_id, user_id, channel, status, delivery_mode,
			title, message, link, data, source, priority
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $12)
		RETURNING `+notificationCols,
		p.OrganizationID, p.TenantID, p.UserID, p.Channel, p.Status, p.DeliveryMode,
		p.Title, p.Message, p.Link, p.Data, p.Source, p.Priority,
	)
	n, err := scanNotification(row)
	if err != nil {
		return Notification{}, fmt.Errorf("insert notification: %w", err)
	}
	return n, nil
}

// UpdateNotificationStatus updates status (and optionally data) on a row.
func UpdateNotificationStatus(ctx context.Context, q DBTX, id, status string, data *string) error {
	var err error
	if data != nil {
		_, err = q.ExecContext(ctx, `
			UPDATE notifications.notifications
			SET status = $2, data = $3::jsonb, updated_at = now()
			WHERE id = $1`, id, status, *data)
	} else {
		_, err = q.ExecContext(ctx, `
			UPDATE notifications.notifications
			SET status = $2, updated_at = now()
			WHERE id = $1`, id, status)
	}
	if err != nil {
		return fmt.Errorf("update notification status: %w", err)
	}
	return nil
}

// ListNotifications returns one 0-based page filtered by user_id (and optional
// status), matching Java's exact read semantics.
func ListNotifications(ctx context.Context, q DBTX, userID, status string, page, size int) ([]Notification, int64, error) {
	if page < 0 {
		page = 0
	}
	if size <= 0 {
		size = 20
	}
	if page > math.MaxInt/size {
		return []Notification{}, 0, fmt.Errorf("page out of range")
	}

	var total int64
	var rows *sql.Rows
	var err error

	if status != "" {
		err = q.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM notifications.notifications
			WHERE user_id = $1 AND status = $2 AND deleted_at IS NULL`,
			userID, status).Scan(&total)
		if err != nil {
			return nil, 0, fmt.Errorf("count notifications: %w", err)
		}
		rows, err = q.QueryContext(ctx, `
			SELECT `+notificationCols+`
			FROM notifications.notifications
			WHERE user_id = $1 AND status = $2 AND deleted_at IS NULL
			ORDER BY created_at DESC
			LIMIT $3 OFFSET $4`,
			userID, status, size, page*size)
	} else {
		err = q.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM notifications.notifications
			WHERE user_id = $1 AND deleted_at IS NULL`,
			userID).Scan(&total)
		if err != nil {
			return nil, 0, fmt.Errorf("count notifications: %w", err)
		}
		rows, err = q.QueryContext(ctx, `
			SELECT `+notificationCols+`
			FROM notifications.notifications
			WHERE user_id = $1 AND deleted_at IS NULL
			ORDER BY created_at DESC
			LIMIT $2 OFFSET $3`,
			userID, size, page*size)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()

	items := []Notification{}
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan notification: %w", err)
		}
		items = append(items, n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate notifications: %w", err)
	}
	return items, total, nil
}

// UnreadCount counts unread, non-deleted notifications for userID.
func UnreadCount(ctx context.Context, q DBTX, userID string) (int64, error) {
	var count int64
	err := q.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM notifications.notifications
		WHERE user_id = $1 AND status = 'unread' AND deleted_at IS NULL`,
		userID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("unread count: %w", err)
	}
	return count, nil
}

// MarkRead marks a single notification read and returns the updated row.
func MarkRead(ctx context.Context, q DBTX, id, userID string) (Notification, error) {
	row := q.QueryRowContext(ctx, `
		UPDATE notifications.notifications
		SET status = 'read', read_at = now(), updated_at = now()
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL
		RETURNING `+notificationCols,
		id, userID)
	n, err := scanNotification(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Notification{}, ErrNotFound
	}
	if err != nil {
		return Notification{}, fmt.Errorf("mark read: %w", err)
	}
	return n, nil
}

// MarkAllRead marks all unread, non-deleted notifications for userID as read.
func MarkAllRead(ctx context.Context, q DBTX, userID string) (int64, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE notifications.notifications
		SET status = 'read', read_at = now(), updated_at = now()
		WHERE user_id = $1 AND status = 'unread' AND deleted_at IS NULL`,
		userID)
	if err != nil {
		return 0, fmt.Errorf("mark all read: %w", err)
	}
	return res.RowsAffected()
}

// SoftDelete matches Java's Notification.softDelete(): sets deleted_at and status='deleted'.
func SoftDelete(ctx context.Context, q DBTX, id, userID string) error {
	res, err := q.ExecContext(ctx, `
		UPDATE notifications.notifications
		SET deleted_at = now(), status = 'deleted', updated_at = now()
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL`,
		id, userID)
	if err != nil {
		return fmt.Errorf("soft delete notification: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
