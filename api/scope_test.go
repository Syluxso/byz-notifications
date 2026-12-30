package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Syluxso/byz-platform/iam"
	"github.com/google/uuid"
)

func TestWithTenantHeader(t *testing.T) {
	okHandler := withTenantHeader(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Valid UUID passes.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications", nil)
	req.Header.Set("X-Tenant-ID", uuid.NewString())
	rr := httptest.NewRecorder()
	okHandler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("valid tenant header got %d", rr.Code)
	}

	// Malformed UUID returns 400.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/notifications", nil)
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	rr = httptest.NewRecorder()
	okHandler.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bad tenant header got %d, want 400", rr.Code)
	}

	// Actuator bypasses tenant validation.
	req = httptest.NewRequest(http.MethodGet, "/actuator/health", nil)
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	rr = httptest.NewRecorder()
	okHandler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("actuator bypass got %d, want 200", rr.Code)
	}
}

func TestResolveRecipient(t *testing.T) {
	userID := uuid.NewString()
	orgID := uuid.NewString()
	otherID := uuid.NewString()

	// User token: always uses sub, ignores header/query.
	req := httptest.NewRequest(http.MethodGet, "/?userId="+otherID, nil)
	req.Header.Set(recipientHeader, otherID)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: userID}))
	got, code, err := resolveRecipient(req)
	if err != nil || code != 0 || got != userID {
		t.Fatalf("user token: got=(%q,%d,%v) want=%q", got, code, err, userID)
	}

	// Service token with header + org claim succeeds.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(recipientHeader, otherID)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: "swell-api", OrganizationID: orgID}))
	got, code, err = resolveRecipient(req)
	if err != nil || code != 0 || got != otherID {
		t.Fatalf("service token header: got=(%q,%d,%v) want=%q", got, code, err, otherID)
	}

	// Service token with query param + org claim succeeds.
	req = httptest.NewRequest(http.MethodGet, "/?userId="+otherID, nil)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: "swell-api", OrganizationID: orgID}))
	got, code, err = resolveRecipient(req)
	if err != nil || code != 0 || got != otherID {
		t.Fatalf("service token query: got=(%q,%d,%v) want=%q", got, code, err, otherID)
	}

	// Service token missing recipient -> 400.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: "swell-api", OrganizationID: orgID}))
	_, code, err = resolveRecipient(req)
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("service token missing recipient: code=%d err=%v, want 400", code, err)
	}

	// Service token missing org claim -> 403.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(recipientHeader, otherID)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: "swell-api"}))
	_, code, err = resolveRecipient(req)
	if err == nil || code != http.StatusForbidden {
		t.Fatalf("service token missing org: code=%d err=%v, want 403", code, err)
	}

	// Malformed X-Recipient-Id -> 400.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(recipientHeader, "nope")
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: "swell-api", OrganizationID: orgID}))
	_, code, err = resolveRecipient(req)
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("service token bad header: code=%d err=%v, want 400", code, err)
	}
}
