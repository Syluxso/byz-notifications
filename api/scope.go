package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Syluxso/byz-platform/iam"
	"github.com/google/uuid"
)

const (
	recipientHeader  = "X-Recipient-Id"
	operatorClientID = "byz-admin"
)

type tenantCtxKey struct{}

// withTenantHeader mirrors Java's TenantFilter: validate X-Tenant-ID when
// present and non-blank (returning 400 on bad UUID) before hitting handlers.
// Actuator routes bypass this check.
func withTenantHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/actuator") {
			next.ServeHTTP(w, r)
			return
		}
		raw := strings.TrimSpace(r.Header.Get("X-Tenant-ID"))
		if raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil {
				writeMessage(w, http.StatusBadRequest, "X-Tenant-ID must be a valid UUID")
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), tenantCtxKey{}, id.String()))
		}
		next.ServeHTTP(w, r)
	})
}

// requestTenantID returns X-Tenant-ID when set, else the JWT tenant_id claim.
func requestTenantID(r *http.Request) string {
	if v, ok := r.Context().Value(tenantCtxKey{}).(string); ok && v != "" {
		return v
	}
	if c, ok := iam.ClaimsFrom(r.Context()); ok && isUUID(c.TenantID) {
		return c.TenantID
	}
	return ""
}

// requestOrgID returns the JWT organization_id claim when it is a valid UUID.
func requestOrgID(r *http.Request) string {
	if c, ok := iam.ClaimsFrom(r.Context()); ok && isUUID(c.OrganizationID) {
		return c.OrganizationID
	}
	return ""
}

// resolveRecipient returns the target user ID and organization filter:
//   - User JWT (non-service token whose sub parses as UUID): sub is always the
//     recipient and organization_id is required to isolate inbox reads/writes.
//   - Service JWT (or non-UUID sub): require X-Recipient-Id header (or userId
//     query param) AND an organization_id claim on the token, and return that
//     org so all inbox queries stay scoped to the caller's org.
func resolveRecipient(r *http.Request) (recipient, orgFilter string, status int, err error) {
	if c, ok := iam.ClaimsFrom(r.Context()); ok && !isService(r) && isUUID(c.Subject) {
		orgID := requestOrgID(r)
		if orgID == "" {
			return "", "", http.StatusForbidden, errors.New("Token must include organization_id")
		}
		return c.Subject, orgID, 0, nil
	}

	rawHeader := strings.TrimSpace(r.Header.Get(recipientHeader))
	if rawHeader != "" {
		if !isUUID(rawHeader) {
			return "", "", http.StatusBadRequest, errors.New(recipientHeader + " must be a valid UUID")
		}
		recipient = rawHeader
	} else if q := strings.TrimSpace(r.URL.Query().Get("userId")); q != "" {
		if !isUUID(q) {
			return "", "", http.StatusBadRequest, errors.New("userId must be a valid UUID")
		}
		recipient = q
	}

	if recipient == "" {
		return "", "", http.StatusBadRequest, errors.New("Recipient required: use a subject/user JWT, or send " + recipientHeader + " (or userId) with a service token")
	}
	orgID := requestOrgID(r)
	if orgID == "" {
		return "", "", http.StatusForbidden, errors.New("Service token must include organization_id to act on behalf of a recipient")
	}
	return recipient, orgID, 0, nil
}

// resolveStreamRecipient permits only user tokens (non-service JWT with a UUID
// sub and an organization_id claim) to open an SSE notification stream.
func resolveStreamRecipient(r *http.Request) (recipient, orgID string, status int, err error) {
	c, ok := iam.ClaimsFrom(r.Context())
	if !ok || isService(r) || !isUUID(c.Subject) {
		return "", "", http.StatusForbidden, errors.New("Service tokens cannot open notification streams")
	}
	orgID = requestOrgID(r)
	if orgID == "" {
		return "", "", http.StatusForbidden, errors.New("Token must include organization_id")
	}
	return c.Subject, orgID, 0, nil
}

func isUUID(s string) bool {
	if s == "" {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}

// isOperator matches Java's Access.isOperator: grant_type password AND client_id byz-admin.
func isOperator(r *http.Request) bool {
	c, ok := iam.ClaimsFrom(r.Context())
	return ok && c.GrantType == iam.GrantPassword && c.ClientID == operatorClientID
}

// isService matches Java's Access.isService: grant_type client_credentials.
func isService(r *http.Request) bool {
	c, ok := iam.ClaimsFrom(r.Context())
	return ok && c.GrantType == iam.GrantClientCredentials
}

// requireOperator blocks non-operator tokens from admin routes (email configs,
// DB viewer, and logs).
func requireOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isOperator(r) {
			writeMessage(w, http.StatusForbidden, "Operator token required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// actingOrg matches Java's Access.actingOrg: operators may act on any valid
// UUID org (falling back to their JWT org); every other caller is pinned to
// its own organization_id claim and refused if missing or mismatched.
func actingOrg(r *http.Request, requestedOrg string) (string, int, error) {
	requestedOrg = strings.TrimSpace(requestedOrg)
	if isOperator(r) {
		org := requestedOrg
		if org == "" {
			org = requestOrgID(r)
		}
		if !isUUID(org) {
			return "", http.StatusBadRequest, errors.New("Organization ID required — not in request or JWT")
		}
		return org, 0, nil
	}
	tokenOrg := requestOrgID(r)
	if tokenOrg == "" {
		return "", http.StatusForbidden, errors.New("Token must include organization_id")
	}
	if requestedOrg != "" && !strings.EqualFold(requestedOrg, tokenOrg) {
		return "", http.StatusForbidden, errors.New("Organization mismatch")
	}
	return tokenOrg, 0, nil
}

// sendingOrg matches Java's Access.sendingOrg: only operators and service
// tokens may send email, and non-operators are pinned to their own org.
func sendingOrg(r *http.Request, requestedOrg string) (string, int, error) {
	if !isOperator(r) && !isService(r) {
		return "", http.StatusForbidden, errors.New("Only service or operator tokens may send email")
	}
	return actingOrg(r, requestedOrg)
}
