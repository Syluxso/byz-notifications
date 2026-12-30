package api

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/Syluxso/byz-notifications/sse"
	"github.com/Syluxso/byz-notifications/store"
)

type inAppRequest struct {
	OrganizationID string         `json:"organizationId"`
	UserID         string         `json:"userId"`
	Title          string         `json:"title"`
	Message        string         `json:"message"`
	Link           *string        `json:"link"`
	Data           map[string]any `json:"data"`
	Priority       string         `json:"priority"`
	Source         *string        `json:"source"`
}

// springPage matches Spring Data's Page envelope (0-based page index),
// including metadata fields used by frontends alongside byz-platform/notify.
type springPage[T any] struct {
	Content          []T   `json:"content"`
	TotalElements    int64 `json:"totalElements"`
	TotalPages       int   `json:"totalPages"`
	Number           int   `json:"number"`
	Size             int   `json:"size"`
	NumberOfElements int   `json:"numberOfElements"`
	First            bool  `json:"first"`
	Last             bool  `json:"last"`
	Empty            bool  `json:"empty"`
}

const maxJSONBodyBytes = 1 << 20 // 1 MiB

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) (int, string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return http.StatusRequestEntityTooLarge, "Request body too large"
		}
		return http.StatusBadRequest, "Invalid JSON body"
	}
	return 0, ""
}

func (s *Server) createInApp(w http.ResponseWriter, r *http.Request) {
	var req inAppRequest
	if code, msg := decodeJSONBody(w, r, &req); code != 0 {
		writeMessage(w, code, msg)
		return
	}
	if !isUUID(req.UserID) {
		writeMessage(w, http.StatusBadRequest, "userId must be a valid UUID")
		return
	}
	if strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Message) == "" {
		writeMessage(w, http.StatusBadRequest, "title and message are required")
		return
	}

	orgID, code, err := actingOrg(r, req.OrganizationID)
	if err != nil {
		writeMessage(w, code, err.Error())
		return
	}

	var tenantID *string
	if tid := requestTenantID(r); tid != "" {
		tenantID = &tid
	}

	var dataJSON *string
	if req.Data != nil {
		raw, err := json.Marshal(req.Data)
		if err != nil {
			writeMessage(w, http.StatusBadRequest, "Invalid JSON in data field")
			return
		}
		str := string(raw)
		dataJSON = &str
	}

	userID := req.UserID
	created, err := store.CreateNotification(r.Context(), s.opts.Store.DB(), store.CreateNotificationParams{
		OrganizationID: orgID,
		TenantID:       tenantID,
		UserID:         &userID,
		Channel:        "in_app",
		Status:         "unread",
		DeliveryMode:   "direct",
		Title:          req.Title,
		Message:        req.Message,
		Link:           req.Link,
		Data:           dataJSON,
		Source:         req.Source,
		Priority:       req.Priority,
	})
	if err != nil {
		s.log.Error("create in-app notification", "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	// Non-blocking fan-out after DB commit (called directly to preserve ordering).
	if s.opts.SSE != nil {
		payload := map[string]any{"type": "new_notification", "notification": created}
		// Omit unreadCount rather than send a wrong 0 when the count fails.
		if unread, err := store.UnreadCount(r.Context(), s.opts.Store.DB(), userID, orgID); err != nil {
			s.log.Warn("unread count after create failed", "user_id", userID, "org_id", orgID, "err", err)
		} else {
			payload["unreadCount"] = unread
		}
		s.opts.SSE.Publish(sse.StreamKey(orgID, userID), payload)
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request) {
	recipient, orgFilter, code, err := resolveRecipient(r)
	if err != nil {
		writeMessage(w, code, err.Error())
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	page := 0
	if n, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && n >= 0 {
		page = n
	}
	size := 20
	if n, err := strconv.Atoi(r.URL.Query().Get("size")); err == nil && n > 0 {
		size = n
		if size > 500 {
			size = 500
		}
	}

	items, total, err := store.ListNotifications(r.Context(), s.opts.Store.DB(), recipient, orgFilter, status, page, size)
	if err != nil {
		s.log.Error("list notifications", "user_id", recipient, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	totalPages := 0
	if total > 0 {
		totalPages = int(math.Ceil(float64(total) / float64(size)))
	}
	writeJSON(w, http.StatusOK, springPage[store.Notification]{
		Content:          items,
		TotalElements:    total,
		TotalPages:       totalPages,
		Number:           page,
		Size:             size,
		NumberOfElements: len(items),
		First:            page == 0,
		Last:             totalPages == 0 || page >= totalPages-1,
		Empty:            len(items) == 0,
	})
}

func (s *Server) unreadCount(w http.ResponseWriter, r *http.Request) {
	recipient, orgFilter, code, err := resolveRecipient(r)
	if err != nil {
		writeMessage(w, code, err.Error())
		return
	}
	count, err := store.UnreadCount(r.Context(), s.opts.Store.DB(), recipient, orgFilter)
	if err != nil {
		s.log.Error("unread count", "user_id", recipient, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"count": count})
}

func (s *Server) streamNotifications(w http.ResponseWriter, r *http.Request) {
	recipient, orgID, code, err := resolveStreamRecipient(r)
	if err != nil {
		writeMessage(w, code, err.Error())
		return
	}
	if s.opts.SSE == nil {
		writeMessage(w, http.StatusServiceUnavailable, "SSE hub unavailable")
		return
	}
	s.opts.SSE.Subscribe(r.Context(), w, sse.StreamKey(orgID, recipient))
}

func (s *Server) markRead(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isUUID(id) {
		writeMessage(w, http.StatusBadRequest, "id must be a valid UUID")
		return
	}
	recipient, orgFilter, code, err := resolveRecipient(r)
	if err != nil {
		writeMessage(w, code, err.Error())
		return
	}
	n, err := store.MarkRead(r.Context(), s.opts.Store.DB(), id, recipient, orgFilter)
	if errors.Is(err, store.ErrNotFound) {
		writeMessage(w, http.StatusNotFound, "Not found")
		return
	}
	if err != nil {
		s.log.Error("mark read", "id", id, "user_id", recipient, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) markAllRead(w http.ResponseWriter, r *http.Request) {
	recipient, orgFilter, code, err := resolveRecipient(r)
	if err != nil {
		writeMessage(w, code, err.Error())
		return
	}
	if _, err := store.MarkAllRead(r.Context(), s.opts.Store.DB(), recipient, orgFilter); err != nil {
		s.log.Error("mark all read", "user_id", recipient, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteNotification(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isUUID(id) {
		writeMessage(w, http.StatusBadRequest, "id must be a valid UUID")
		return
	}
	recipient, orgFilter, code, err := resolveRecipient(r)
	if err != nil {
		writeMessage(w, code, err.Error())
		return
	}
	err = store.SoftDelete(r.Context(), s.opts.Store.DB(), id, recipient, orgFilter)
	if errors.Is(err, store.ErrNotFound) {
		writeMessage(w, http.StatusNotFound, "Not found")
		return
	}
	if err != nil {
		s.log.Error("soft delete", "id", id, "user_id", recipient, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
