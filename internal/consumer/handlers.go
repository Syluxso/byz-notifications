package consumer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Syluxso/byz-notifications/api"
	"github.com/Syluxso/byz-notifications/sse"
	"github.com/Syluxso/byz-notifications/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	// TopicIAMUser is produced by byz-iam on user/device lifecycle events.
	TopicIAMUser = "byz.iam.user"
	// TopicNotificationIntent is produced by product APIs for generic notices.
	TopicNotificationIntent = "byz.notifications.intent"

	typeUserRegistered         = "user.registered"
	typePasswordResetRequested = "user.password_reset_requested"
	typeDeviceRegistered       = "device.registered"
	typeDeviceRevoked          = "device.revoked"
	typeNotificationIntent     = "notification.intent"
)

// UserLifecycleEvent mirrors Java's UserLifecycleEvent record.
type UserLifecycleEvent struct {
	EventID        string     `json:"eventId"`
	Type           string     `json:"type"`
	OccurredAt     *time.Time `json:"occurredAt"`
	OrganizationID string     `json:"organizationId"`
	TenantID       *string    `json:"tenantId"`
	UserID         string     `json:"userId"`
	Email          string     `json:"email"`
	DisplayName    string     `json:"displayName"`
	ResetURL       string     `json:"resetUrl"`
	Provider       string     `json:"provider"`
	DeviceID       *string    `json:"deviceId"`
	DeviceLabel    string     `json:"deviceLabel"`
	DeviceIP       string     `json:"deviceIp"`
}

// NotificationIntentEvent mirrors Java's NotificationIntentEvent record.
type NotificationIntentEvent struct {
	EventID        string         `json:"eventId"`
	Type           string         `json:"type"`
	OccurredAt     *time.Time     `json:"occurredAt"`
	OrganizationID string         `json:"organizationId"`
	TenantID       *string        `json:"tenantId"`
	UserID         string         `json:"userId"`
	Email          string         `json:"email"`
	DisplayName    string         `json:"displayName"`
	Title          string         `json:"title"`
	Message        string         `json:"message"`
	Link           *string        `json:"link"`
	Channels       []string       `json:"channels"`
	Data           map[string]any `json:"data"`
	Priority       string         `json:"priority"`
	Source         string         `json:"source"`
	Kind           string         `json:"kind"`
}

// Handlers routes Kafka records to lifecycle and intent processors.
type Handlers struct {
	Store  *store.Store
	SSE    *sse.Hub
	Email  *api.EmailSender
	Logger *slog.Logger

	brandMu    sync.Mutex
	brandCache map[string]cachedBrand
}

// brandTTL bounds how long a changed brand name takes to reach lifecycle
// emails. The lookup decrypts the org's email config, so it is cached.
const brandTTL = 5 * time.Minute

type cachedBrand struct {
	name    string
	expires time.Time
}

// brandName returns the org's email brand name, cached for brandTTL.
func (h *Handlers) brandName(ctx context.Context, orgID string) string {
	now := time.Now()
	h.brandMu.Lock()
	if c, ok := h.brandCache[orgID]; ok && now.Before(c.expires) {
		h.brandMu.Unlock()
		return c.name
	}
	h.brandMu.Unlock()

	name := h.Store.BrandName(ctx, orgID)

	h.brandMu.Lock()
	if h.brandCache == nil {
		h.brandCache = make(map[string]cachedBrand)
	}
	h.brandCache[orgID] = cachedBrand{name: name, expires: now.Add(brandTTL)}
	h.brandMu.Unlock()
	return name
}

// Handle dispatches a record by topic.
func (h *Handlers) Handle(ctx context.Context, rec *kgo.Record) error {
	switch rec.Topic {
	case TopicIAMUser:
		var ev UserLifecycleEvent
		if err := json.Unmarshal(rec.Value, &ev); err != nil {
			return Permanent(err)
		}
		return h.HandleUserLifecycle(ctx, ev)
	case TopicNotificationIntent:
		var ev NotificationIntentEvent
		if err := json.Unmarshal(rec.Value, &ev); err != nil {
			return Permanent(err)
		}
		return h.HandleIntent(ctx, ev)
	default:
		return nil
	}
}

// HandleUserLifecycle processes one byz.iam.user event transactionally with
// atomic processed_events claiming. Emails run best-effort after DB commit.
func (h *Handlers) HandleUserLifecycle(ctx context.Context, ev UserLifecycleEvent) error {
	log := h.logger()
	if !isUUID(ev.EventID) || strings.TrimSpace(ev.Type) == "" {
		log.Warn("ignoring malformed user lifecycle event")
		return nil
	}
	tenantID, err := sanitizeOptionalUUID(ev.TenantID, "tenantId")
	if err != nil {
		return Permanent(err)
	}
	deviceIDPtr, err := sanitizeOptionalUUID(ev.DeviceID, "deviceId")
	if err != nil {
		return Permanent(err)
	}
	ev.TenantID = tenantID
	ev.DeviceID = deviceIDPtr

	var pushSSE func()
	var sendEmail func()
	alreadyDone := false

	err = h.Store.WithTx(ctx, func(tx *sql.Tx) error {
		claimed, err := store.ClaimProcessedEvent(ctx, tx, ev.EventID, ev.Type)
		if err != nil {
			return classifyPgErr(err)
		}
		if !claimed {
			alreadyDone = true
			return nil
		}

		// Look up brand only after claiming so duplicates/unknown events skip decryption.
		var b brand
		switch ev.Type {
		case typeUserRegistered, typePasswordResetRequested, typeDeviceRegistered, typeDeviceRevoked:
			if !isUUID(ev.UserID) || !isUUID(ev.OrganizationID) {
				return Permanent(errMissingIDs(ev.Type))
			}
			b = resolveBrand(h.brandName(ctx, ev.OrganizationID))
		default:
			log.Info("ignoring unknown user lifecycle event", "type", ev.Type, "event_id", ev.EventID)
			return nil
		}

		switch ev.Type {
		case typeUserRegistered:
			display := displayNameOrDefault(ev.DisplayName)
			body := "Welcome, " + display + "! Your account is ready. Explore the platform and complete your profile when you can."
			if b.custom {
				body = "Welcome, " + display + "! Your account is ready."
			}
			pushSSE, err = h.insertInApp(ctx, tx, ev.OrganizationID, ev.TenantID, ev.UserID,
				"Welcome to "+b.name, body, strPtr("/app/me"),
				map[string]any{"eventId": ev.EventID, "type": ev.Type}, "normal", TopicIAMUser)
			if err != nil {
				return classifyPgErr(err)
			}
			if strings.TrimSpace(ev.Email) != "" {
				sendEmail = func() {
					h.sendBestEffort(ctx, api.EmailSendRequest{
						OrganizationID: ev.OrganizationID,
						ToEmail:        ev.Email,
						ToName:         display,
						Subject:        "Welcome to " + b.name,
						HTMLBody:       welcomeEmailHTML(display, b),
						UserID:         strPtr(ev.UserID),
						TenantID:       ev.TenantID,
						Source:         "byz.iam.welcome",
						Priority:       "normal",
					}, ev.EventID)
				}
			}

		case typePasswordResetRequested:
			if strings.TrimSpace(ev.Email) != "" && strings.TrimSpace(ev.ResetURL) != "" {
				display := displayNameOrDefault(ev.DisplayName)
				sendEmail = func() {
					h.sendBestEffort(ctx, api.EmailSendRequest{
						OrganizationID: ev.OrganizationID,
						ToEmail:        ev.Email,
						ToName:         display,
						Subject:        passwordResetSubject(b),
						HTMLBody:       passwordResetHTML(display, ev.ResetURL, b),
						UserID:         strPtr(ev.UserID),
						TenantID:       ev.TenantID,
						Source:         "byz.iam.password-reset",
						Priority:       "normal",
					}, ev.EventID)
				}
			}

		case typeDeviceRegistered:
			label := strings.TrimSpace(ev.DeviceLabel)
			if label == "" {
				label = "A new device"
			}
			ip := strings.TrimSpace(ev.DeviceIP)
			ipPart := ""
			if ip != "" {
				ipPart = " (IP " + ip + ")"
			}
			body := label + " was added to your account" + ipPart + ". If this wasn't you, review and revoke it under Security → Devices."
			if b.custom {
				body = label + " was added to your account" + ipPart + ". If this wasn't you, change your password."
			}
			deviceID := ""
			if ev.DeviceID != nil {
				deviceID = *ev.DeviceID
			}
			pushSSE, err = h.insertInApp(ctx, tx, ev.OrganizationID, ev.TenantID, ev.UserID,
				"New device signed in", body, strPtr("/app/security/devices"),
				map[string]any{"eventId": ev.EventID, "type": ev.Type, "deviceId": deviceID}, "high", "byz.iam.device")
			if err != nil {
				return classifyPgErr(err)
			}
			if strings.TrimSpace(ev.Email) != "" {
				display := displayNameOrDefault(ev.DisplayName)
				sendEmail = func() {
					h.sendBestEffort(ctx, api.EmailSendRequest{
						OrganizationID: ev.OrganizationID,
						ToEmail:        ev.Email,
						ToName:         display,
						Subject:        "New device signed in to your account",
						HTMLBody:       deviceRegisteredEmailHTML(display, label, ip, b),
						UserID:         strPtr(ev.UserID),
						TenantID:       ev.TenantID,
						Source:         "byz.iam.device",
						Priority:       "high",
					}, ev.EventID)
				}
			}

		case typeDeviceRevoked:
			label := strings.TrimSpace(ev.DeviceLabel)
			if label == "" {
				label = "A device"
			}
			ip := strings.TrimSpace(ev.DeviceIP)
			ipPart := ""
			if ip != "" {
				ipPart = " (IP " + ip + ")"
			}
			body := label + " was revoked and signed out" + ipPart + ". If you did not do this, review your remaining devices under Security → Devices."
			if b.custom {
				body = label + " was revoked and signed out" + ipPart + ". If you did not do this, change your password."
			}
			deviceID := ""
			if ev.DeviceID != nil {
				deviceID = *ev.DeviceID
			}
			pushSSE, err = h.insertInApp(ctx, tx, ev.OrganizationID, ev.TenantID, ev.UserID,
				"Device revoked", body, strPtr("/app/security/devices"),
				map[string]any{"eventId": ev.EventID, "type": ev.Type, "deviceId": deviceID}, "high", "byz.iam.device")
			if err != nil {
				return classifyPgErr(err)
			}
			if strings.TrimSpace(ev.Email) != "" {
				display := displayNameOrDefault(ev.DisplayName)
				sendEmail = func() {
					h.sendBestEffort(ctx, api.EmailSendRequest{
						OrganizationID: ev.OrganizationID,
						ToEmail:        ev.Email,
						ToName:         display,
						Subject:        "A device was revoked on your account",
						HTMLBody:       deviceRevokedEmailHTML(display, label, ip, b),
						UserID:         strPtr(ev.UserID),
						TenantID:       ev.TenantID,
						Source:         "byz.iam.device",
						Priority:       "high",
					}, ev.EventID)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if alreadyDone {
		log.Info("skipping already-processed event", "event_id", ev.EventID, "type", ev.Type)
		return nil
	}
	if pushSSE != nil {
		pushSSE()
	}
	if sendEmail != nil {
		sendEmail()
	}
	return nil
}

// HandleIntent processes one byz.notifications.intent event transactionally.
func (h *Handlers) HandleIntent(ctx context.Context, ev NotificationIntentEvent) error {
	log := h.logger()
	if !isUUID(ev.EventID) {
		log.Warn("ignoring notification intent without valid eventId")
		return nil
	}
	tenantID, err := sanitizeOptionalUUID(ev.TenantID, "tenantId")
	if err != nil {
		return Permanent(err)
	}
	ev.TenantID = tenantID

	var pushSSE func()
	var sendEmail func()
	alreadyDone := false

	err = h.Store.WithTx(ctx, func(tx *sql.Tx) error {
		// Match Java NotificationIntentHandler: kind if non-blank, else "notification.intent".
		eventType := strings.TrimSpace(ev.Kind)
		if eventType == "" {
			eventType = typeNotificationIntent
		}
		claimed, err := store.ClaimProcessedEvent(ctx, tx, ev.EventID, eventType)
		if err != nil {
			return classifyPgErr(err)
		}
		if !claimed {
			alreadyDone = true
			return nil
		}

		if !isUUID(ev.OrganizationID) || !isUUID(ev.UserID) {
			log.Warn("ignoring notification intent missing org/user", "event_id", ev.EventID)
			return nil
		}

		channels := ev.Channels
		if len(channels) == 0 {
			channels = []string{"in_app"}
		}
		wantInApp, wantEmail := false, false
		for _, ch := range channels {
			if strings.EqualFold(ch, "in_app") {
				wantInApp = true
			}
			if strings.EqualFold(ch, "email") {
				wantEmail = true
			}
		}

		title := strings.TrimSpace(ev.Title)
		if title == "" {
			title = "Notification"
		}
		message := ev.Message
		if strings.TrimSpace(message) == "" {
			message = title
		}
		priority := strings.TrimSpace(ev.Priority)
		if priority == "" {
			priority = "normal"
		}
		source := strings.TrimSpace(ev.Source)
		if source == "" {
			source = TopicNotificationIntent
		}

		if wantInApp {
			data := ev.Data
			if data == nil {
				data = map[string]any{"eventId": ev.EventID, "kind": ev.Kind}
			}
			pushSSE, err = h.insertInApp(ctx, tx, ev.OrganizationID, ev.TenantID, ev.UserID,
				title, message, ev.Link, data, priority, source)
			if err != nil {
				return classifyPgErr(err)
			}
		}

		if wantEmail && strings.TrimSpace(ev.Email) != "" {
			display := displayNameOrDefault(ev.DisplayName)
			link := ""
			if ev.Link != nil {
				link = *ev.Link
			}
			sendEmail = func() {
				h.sendBestEffort(ctx, api.EmailSendRequest{
					OrganizationID: ev.OrganizationID,
					ToEmail:        ev.Email,
					ToName:         display,
					Subject:        title,
					HTMLBody:       intentEmailHTML(display, title, ev.Message, link),
					UserID:         strPtr(ev.UserID),
					TenantID:       ev.TenantID,
					Source:         source,
					Priority:       priority,
				}, ev.EventID)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if alreadyDone {
		log.Info("skipping already-processed intent", "event_id", ev.EventID)
		return nil
	}
	if pushSSE != nil {
		pushSSE()
	}
	if sendEmail != nil {
		sendEmail()
	}
	return nil
}

func (h *Handlers) insertInApp(
	ctx context.Context,
	tx *sql.Tx,
	orgID string,
	tenantID *string,
	userID, title, message string,
	link *string,
	data map[string]any,
	priority, source string,
) (func(), error) {
	var dataPtr *string
	if data != nil {
		raw, err := json.Marshal(data)
		if err == nil {
			s := string(raw)
			dataPtr = &s
		}
	}
	created, err := store.CreateNotification(ctx, tx, store.CreateNotificationParams{
		OrganizationID: orgID,
		TenantID:       tenantID,
		UserID:         &userID,
		Channel:        "in_app",
		Status:         "unread",
		DeliveryMode:   "direct",
		Title:          title,
		Message:        message,
		Link:           link,
		Data:           dataPtr,
		Source:         &source,
		Priority:       priority,
	})
	if err != nil {
		return nil, err
	}
	if h.SSE == nil {
		return nil, nil
	}
	// Runs after commit. The count is read then, outside the transaction, so a
	// failed count cannot abort the insert; on failure unreadCount is omitted
	// rather than sent as a wrong 0.
	return func() {
		payload := map[string]any{"type": "new_notification", "notification": created}
		if unread, err := store.UnreadCount(ctx, h.Store.DB(), userID, orgID); err != nil {
			h.logger().Warn("unread count after create failed", "user_id", userID, "err", err)
		} else {
			payload["unreadCount"] = unread
		}
		h.SSE.Publish(sse.StreamKey(orgID, userID), payload)
	}, nil
}

func (h *Handlers) sendBestEffort(ctx context.Context, req api.EmailSendRequest, eventID string) {
	if h.Email == nil {
		return
	}
	if _, _, err := h.Email.Send(ctx, req, req.OrganizationID); err != nil {
		h.logger().Warn("best-effort email skipped", "event_id", eventID, "org_id", req.OrganizationID, "err", err)
	}
}

func (h *Handlers) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}

// classifyPgErr marks non-retryable Postgres data errors (invalid syntax /
// string truncation) as Permanent so a poison-pill message never stalls a partition.
func classifyPgErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "22P02", "22001":
			return Permanent(err)
		}
	}
	return err
}

func sanitizeOptionalUUID(p *string, field string) (*string, error) {
	if p == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*p)
	if s == "" {
		return nil, nil
	}
	if !isUUID(s) {
		return nil, fmt.Errorf("%s must be a valid UUID", field)
	}
	return &s, nil
}

type missingIDsError string

func (e missingIDsError) Error() string    { return string(e) + " requires userId and organizationId" }
func errMissingIDs(eventType string) error { return missingIDsError(eventType) }

func isUUID(s string) bool {
	if strings.TrimSpace(s) == "" {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}

func strPtr(s string) *string { return &s }
