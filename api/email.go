package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Syluxso/byz-notifications/drivers"
	"github.com/Syluxso/byz-notifications/store"
)

// EmailSendRequest matches Java's EmailSendRequest record.
type EmailSendRequest struct {
	OrganizationID string  `json:"organizationId"`
	ToEmail        string  `json:"toEmail"`
	ToName         string  `json:"toName"`
	Subject        string  `json:"subject"`
	HTMLBody       string  `json:"htmlBody"`
	UserID         *string `json:"userId"`
	TenantID       *string `json:"tenantId"`
	Source         string  `json:"source"`
	Priority       string  `json:"priority"`
}

// EmailSendResult matches Java's EmailSendResult record.
type EmailSendResult struct {
	Success        bool    `json:"success"`
	Message        string  `json:"message"`
	NotificationID *string `json:"notificationId"`
}

// EmailSender sends one transactional email, records its queued -> sent|failed
// lifecycle in notifications.notifications, and returns the notification id.
type EmailSender struct {
	Store     *store.Store
	Providers map[string]drivers.Provider
	Logger    *slog.Logger
}

func (es *EmailSender) log() *slog.Logger {
	if es.Logger != nil {
		return es.Logger
	}
	return slog.Default()
}

func cleanOptionalUUID(p *string, field string) (*string, error) {
	if p == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*p)
	if s == "" {
		return nil, nil
	}
	if !isUUID(s) {
		return nil, errors.New(field + " must be a valid UUID")
	}
	return &s, nil
}

var errBadEmailState = errors.New("email configuration error")

// Send resolves the org's active provider config, records the attempt, and
// dispatches through the matching driver.
func (es *EmailSender) Send(ctx context.Context, req EmailSendRequest, fallbackOrgID string) (EmailSendResult, int, error) {
	userID, err := cleanOptionalUUID(req.UserID, "userId")
	if err != nil {
		return EmailSendResult{Success: false, Message: err.Error()}, http.StatusBadRequest, errBadEmailState
	}
	tenantID, err := cleanOptionalUUID(req.TenantID, "tenantId")
	if err != nil {
		return EmailSendResult{Success: false, Message: err.Error()}, http.StatusBadRequest, errBadEmailState
	}
	req.UserID = userID
	req.TenantID = tenantID

	orgID := strings.TrimSpace(req.OrganizationID)
	if orgID == "" {
		orgID = fallbackOrgID
	}
	if !isUUID(orgID) {
		return EmailSendResult{Success: false, Message: "Organization ID required — not in request or JWT"}, http.StatusBadRequest, errBadEmailState
	}

	cfg, err := es.Store.GetEmailConfigByOrg(ctx, orgID)
	if errors.Is(err, store.ErrNotFound) {
		msg := "No email config found for organization " + orgID
		return EmailSendResult{Success: false, Message: msg}, http.StatusBadRequest, errBadEmailState
	}
	if err != nil {
		return EmailSendResult{Success: false, Message: "Send failed: " + err.Error()}, http.StatusInternalServerError, err
	}
	if !cfg.Active {
		msg := "Email config for this organization is inactive"
		return EmailSendResult{Success: false, Message: msg}, http.StatusBadRequest, errBadEmailState
	}
	driver, ok := es.Providers[cfg.Provider]
	if !ok {
		msg := "No driver registered for provider: " + cfg.Provider
		return EmailSendResult{Success: false, Message: msg}, http.StatusBadRequest, errBadEmailState
	}

	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "admin"
	}
	priority := strings.TrimSpace(req.Priority)
	if priority == "" {
		priority = "normal"
	}
	initData := marshalEmailData(req, cfg.Provider, "")
	row, err := store.CreateNotification(ctx, es.Store.DB(), store.CreateNotificationParams{
		OrganizationID: orgID,
		TenantID:       req.TenantID,
		UserID:         req.UserID,
		Channel:        "email",
		Status:         "queued",
		DeliveryMode:   "direct",
		Title:          req.Subject,
		Message:        "Email to: " + req.ToEmail,
		Data:           &initData,
		Source:         &source,
		Priority:       priority,
	})
	if err != nil {
		return EmailSendResult{Success: false, Message: "Send failed: " + err.Error()}, http.StatusInternalServerError, err
	}

	creds, err := es.Store.DecryptCredentials(cfg.CredentialsEncrypted)
	if err != nil {
		failData := marshalEmailData(req, cfg.Provider, err.Error())
		if uerr := store.UpdateNotificationStatus(ctx, es.Store.DB(), row.ID, "failed", &failData); uerr != nil {
			es.log().Warn("update email status failed", "id", row.ID, "status", "failed", "err", uerr)
		}
		return EmailSendResult{Success: false, Message: "Send failed: Failed to decrypt email credentials"}, http.StatusInternalServerError, err
	}

	err = driver.Send(ctx, creds, drivers.Message{
		ToEmail:  req.ToEmail,
		ToName:   req.ToName,
		Subject:  req.Subject,
		HTMLBody: req.HTMLBody,
	})
	if err != nil {
		failData := marshalEmailData(req, cfg.Provider, err.Error())
		if uerr := store.UpdateNotificationStatus(ctx, es.Store.DB(), row.ID, "failed", &failData); uerr != nil {
			es.log().Warn("update email status failed", "id", row.ID, "status", "failed", "err", uerr)
		}
		var up *drivers.UpstreamError
		if errors.As(err, &up) && up.Status >= 400 && up.Status < 500 {
			return EmailSendResult{Success: false, Message: "Provider error: " + up.Body}, up.Status, err
		}
		return EmailSendResult{Success: false, Message: "Send failed: " + err.Error()}, http.StatusInternalServerError, err
	}

	if uerr := store.UpdateNotificationStatus(ctx, es.Store.DB(), row.ID, "sent", nil); uerr != nil {
		es.log().Warn("update email status failed", "id", row.ID, "status", "sent", "err", uerr)
	}
	id := row.ID
	return EmailSendResult{Success: true, Message: "Email sent successfully", NotificationID: &id}, http.StatusOK, nil
}

func (s *Server) sendEmail(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req EmailSendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, EmailSendResult{Success: false, Message: "Invalid JSON body"})
		return
	}
	if s.opts.Email == nil {
		writeJSON(w, http.StatusServiceUnavailable, EmailSendResult{Success: false, Message: "Email sender unavailable"})
		return
	}
	targetOrg := strings.TrimSpace(req.OrganizationID)
	if targetOrg == "" {
		targetOrg = requestOrgID(r)
	}
	if isUUID(targetOrg) {
		if err := checkOrgScope(r, targetOrg, s.opts.AdminOrgID); err != nil {
			writeJSON(w, http.StatusForbidden, EmailSendResult{Success: false, Message: err.Error()})
			return
		}
	}
	res, status, _ := s.opts.Email.Send(r.Context(), req, requestOrgID(r))
	writeJSON(w, status, res)
}

func marshalEmailData(req EmailSendRequest, provider, errMsg string) string {
	m := map[string]string{
		"toEmail":  req.ToEmail,
		"toName":   req.ToName,
		"subject":  req.Subject,
		"provider": provider,
	}
	if errMsg != "" {
		m["error"] = errMsg
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(raw)
}
