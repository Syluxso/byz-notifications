package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Syluxso/byz-notifications/store"
)

type emailConfigRequest struct {
	OrganizationID string            `json:"organizationId"`
	Provider       string            `json:"provider"`
	Credentials    map[string]string `json:"credentials"`
}

func (s *Server) listEmailConfigs(w http.ResponseWriter, r *http.Request) {
	list, err := s.opts.Store.ListEmailConfigs(r.Context())
	if err != nil {
		s.log.Error("list email configs", "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) upsertEmailConfig(w http.ResponseWriter, r *http.Request) {
	var req emailConfigRequest
	if code, msg := decodeJSONBody(w, r, &req); code != 0 {
		writeMessage(w, code, msg)
		return
	}
	if !isUUID(req.OrganizationID) {
		writeMessage(w, http.StatusBadRequest, "organizationId must be a valid UUID")
		return
	}
	if strings.TrimSpace(req.Provider) == "" {
		writeMessage(w, http.StatusBadRequest, "provider is required")
		return
	}
	if req.Credentials == nil {
		req.Credentials = map[string]string{}
	}
	saved, err := s.opts.Store.UpsertEmailConfig(r.Context(), req.OrganizationID, strings.TrimSpace(req.Provider), req.Credentials)
	if err != nil {
		s.log.Error("upsert email config", "org_id", req.OrganizationID, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) deleteEmailConfig(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isUUID(id) {
		writeMessage(w, http.StatusBadRequest, "id must be a valid UUID")
		return
	}
	err := s.opts.Store.DeleteEmailConfig(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeMessage(w, http.StatusNotFound, "Email config not found")
		return
	}
	if err != nil {
		s.log.Error("delete email config", "id", id, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
