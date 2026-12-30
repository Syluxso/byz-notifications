package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Syluxso/byz-platform/iam"
	"github.com/google/uuid"
)

const recipientHeader = "X-Recipient-Id"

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

// resolveRecipient matches Java's RecipientResolver:
//   - User JWT (sub parses as UUID): sub is always the recipient.
//   - Service JWT (non-UUID sub): require X-Recipient-Id header (or userId
//     query param) AND an organization_id claim on the token.
func resolveRecipient(r *http.Request) (string, int, error) {
	if c, ok := iam.ClaimsFrom(r.Context()); ok && isUUID(c.Subject) {
		return c.Subject, 0, nil
	}

	rawHeader := strings.TrimSpace(r.Header.Get(recipientHeader))
	var recipient string
	if rawHeader != "" {
		if !isUUID(rawHeader) {
			return "", http.StatusBadRequest, errors.New(recipientHeader + " must be a valid UUID")
		}
		recipient = rawHeader
	} else if q := strings.TrimSpace(r.URL.Query().Get("userId")); q != "" {
		if !isUUID(q) {
			return "", http.StatusBadRequest, errors.New("userId must be a valid UUID")
		}
		recipient = q
	}

	if recipient == "" {
		return "", http.StatusBadRequest, errors.New("Recipient required: use a subject/user JWT, or send " + recipientHeader + " (or userId) with a service token")
	}
	if requestOrgID(r) == "" {
		return "", http.StatusForbidden, errors.New("Service token must include organization_id to act on behalf of a recipient")
	}
	return recipient, 0, nil
}

func isUUID(s string) bool {
	if s == "" {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}

func isPlatformAdmin(r *http.Request, adminOrgID string) bool {
	c, ok := iam.ClaimsFrom(r.Context())
	if !ok {
		return false
	}
	if c.HasRole("platform:admin") {
		return true
	}
	adminOrgID = strings.TrimSpace(adminOrgID)
	return adminOrgID != "" && strings.EqualFold(c.OrganizationID, adminOrgID)
}

func isServiceCaller(r *http.Request) bool {
	c, ok := iam.ClaimsFrom(r.Context())
	if !ok {
		return false
	}
	return c.IsService() || (c.Subject != "" && !isUUID(c.Subject))
}

func isAdminOrService(r *http.Request, adminOrgID string) bool {
	if isPlatformAdmin(r, adminOrgID) || isServiceCaller(r) {
		return true
	}
	c, ok := iam.ClaimsFrom(r.Context())
	return ok && c.HasRole("org:admin")
}

// requireAdminOrService blocks ordinary end-user tokens from admin ops,
// email sending, email config management, and creating notifications.
func requireAdminOrService(adminOrgID string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isAdminOrService(r, adminOrgID) {
				writeMessage(w, http.StatusForbidden, "Admin or service token required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// checkOrgScope prevents non-platform callers from acting on another org's resources.
func checkOrgScope(r *http.Request, targetOrgID, adminOrgID string) error {
	if isPlatformAdmin(r, adminOrgID) {
		return nil
	}
	tokenOrg := requestOrgID(r)
	if tokenOrg != "" && !strings.EqualFold(tokenOrg, targetOrgID) {
		return errors.New("Organization mismatch")
	}
	return nil
}
