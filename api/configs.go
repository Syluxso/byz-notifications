package api

import (
	"encoding/json"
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
	if !isPlatformAdmin(r, s.opts.AdminOrgID) {
		tokenOrg := requestOrgID(r)
		if tokenOrg != "" {
			filtered := make([]store.EmailProviderConfigResponse, 0, len(list))
			for _, cfg := range list {
				if strings.EqualFold(cfg.OrganizationID, tokenOrg) {
					filtered = append(filtered, cfg)
				}
			}
			list = filtered
		}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) upsertEmailConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req emailConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMessage(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if !isUUID(req.OrganizationID) {
		writeMessage(w, http.StatusBadRequest, "organizationId must be a valid UUID")
		return
	}
	if err := checkOrgScope(r, req.OrganizationID, s.opts.AdminOrgID); err != nil {
		writeMessage(w, http.StatusForbidden, err.Error())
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
	if !isPlatformAdmin(r, s.opts.AdminOrgID) && requestOrgID(r) != "" {
		cfg, err := s.opts.Store.GetEmailConfigByID(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err != nil {
			s.log.Error("lookup email config for delete", "id", id, "err", err)
			writeMessage(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		if err := checkOrgScope(r, cfg.OrganizationID, s.opts.AdminOrgID); err != nil {
			writeMessage(w, http.StatusForbidden, err.Error())
			return
		}
	}
	if err := s.opts.Store.DeleteEmailConfig(r.Context(), id); err != nil {
		s.log.Error("delete email config", "id", id, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
