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

	// User token: always uses sub, ignores header/query, and requires/returns orgFilter.
	req := httptest.NewRequest(http.MethodGet, "/?userId="+otherID, nil)
	req.Header.Set(recipientHeader, otherID)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: userID, GrantType: iam.GrantPassword, OrganizationID: orgID}))
	got, orgFilter, code, err := resolveRecipient(req)
	if err != nil || code != 0 || got != userID || orgFilter != orgID {
		t.Fatalf("user token: got=(%q,%q,%d,%v) want=(%q,%q,0,nil)", got, orgFilter, code, err, userID, orgID)
	}

	// User token missing org claim -> 403.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{Subject: userID, GrantType: iam.GrantPassword}))
	_, _, code, err = resolveRecipient(req)
	if err == nil || code != http.StatusForbidden {
		t.Fatalf("user token missing org: code=%d err=%v, want 403", code, err)
	}

	// Service token with header + org claim succeeds and returns orgFilter.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(recipientHeader, otherID)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{
		Subject:        "swell-api",
		GrantType:      iam.GrantClientCredentials,
		OrganizationID: orgID,
	}))
	got, orgFilter, code, err = resolveRecipient(req)
	if err != nil || code != 0 || got != otherID || orgFilter != orgID {
		t.Fatalf("service token header: got=(%q,%q,%d,%v) want=(%q,%q,0,nil)", got, orgFilter, code, err, otherID, orgID)
	}

	// Service token with UUID sub still requires recipient header and returns orgFilter.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(recipientHeader, otherID)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{
		Subject:        userID,
		GrantType:      iam.GrantClientCredentials,
		OrganizationID: orgID,
	}))
	got, orgFilter, code, err = resolveRecipient(req)
	if err != nil || code != 0 || got != otherID || orgFilter != orgID {
		t.Fatalf("service token uuid sub: got=(%q,%q,%d,%v) want=(%q,%q,0,nil)", got, orgFilter, code, err, otherID, orgID)
	}

	// Service token with query param + org claim succeeds and returns orgFilter.
	req = httptest.NewRequest(http.MethodGet, "/?userId="+otherID, nil)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{
		Subject:        "swell-api",
		GrantType:      iam.GrantClientCredentials,
		OrganizationID: orgID,
	}))
	got, orgFilter, code, err = resolveRecipient(req)
	if err != nil || code != 0 || got != otherID || orgFilter != orgID {
		t.Fatalf("service token query: got=(%q,%q,%d,%v) want=(%q,%q,0,nil)", got, orgFilter, code, err, otherID, orgID)
	}

	// Service token missing recipient -> 400.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{
		Subject:        "swell-api",
		GrantType:      iam.GrantClientCredentials,
		OrganizationID: orgID,
	}))
	_, _, code, err = resolveRecipient(req)
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("service token missing recipient: code=%d err=%v, want 400", code, err)
	}

	// Service token missing org claim -> 403.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(recipientHeader, otherID)
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{
		Subject:   "swell-api",
		GrantType: iam.GrantClientCredentials,
	}))
	_, _, code, err = resolveRecipient(req)
	if err == nil || code != http.StatusForbidden {
		t.Fatalf("service token missing org: code=%d err=%v, want 403", code, err)
	}

	// Malformed X-Recipient-Id -> 400.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(recipientHeader, "nope")
	req = req.WithContext(iam.WithClaims(req.Context(), iam.Claims{
		Subject:        "swell-api",
		GrantType:      iam.GrantClientCredentials,
		OrganizationID: orgID,
	}))
	_, _, code, err = resolveRecipient(req)
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("service token bad header: code=%d err=%v, want 400", code, err)
	}
}

func TestAccessRulesAndStreamRecipient(t *testing.T) {
	orgA := uuid.NewString()
	orgB := uuid.NewString()
	userID := uuid.NewString()

	withClaims := func(c iam.Claims) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		return req.WithContext(iam.WithClaims(req.Context(), c))
	}

	operatorReq := withClaims(iam.Claims{Subject: userID, GrantType: iam.GrantPassword, ClientID: "byz-admin", OrganizationID: orgA})
	userReq := withClaims(iam.Claims{Subject: userID, GrantType: iam.GrantPassword, ClientID: "swell-front", OrganizationID: orgA})
	orgAdminReq := withClaims(iam.Claims{Subject: userID, GrantType: iam.GrantPassword, ClientID: "swell-front", OrganizationID: orgA, Roles: []string{"org:admin"}})
	svcReq := withClaims(iam.Claims{Subject: "swell-api", GrantType: iam.GrantClientCredentials, OrganizationID: orgA})
	svcNoOrgReq := withClaims(iam.Claims{Subject: "swell-api", GrantType: iam.GrantClientCredentials})
	userNoOrgReq := withClaims(iam.Claims{Subject: userID, GrantType: iam.GrantPassword, ClientID: "swell-front"})
	platformRoleWrongClient := withClaims(iam.Claims{Subject: userID, GrantType: iam.GrantPassword, ClientID: "other-app", Roles: []string{"platform:admin"}, OrganizationID: orgA})

	if !isOperator(operatorReq) {
		t.Fatal("expected operator token to match isOperator")
	}
	for _, r := range []*http.Request{userReq, orgAdminReq, svcReq, platformRoleWrongClient} {
		if isOperator(r) {
			t.Fatal("expected non-operator token to be rejected by isOperator")
		}
	}

	// actingOrg
	if org, code, err := actingOrg(operatorReq, orgB); err != nil || code != 0 || org != orgB {
		t.Fatalf("operator actingOrg(orgB) = (%q,%d,%v)", org, code, err)
	}
	if org, code, err := actingOrg(userReq, ""); err != nil || code != 0 || org != orgA {
		t.Fatalf("user actingOrg(empty) = (%q,%d,%v)", org, code, err)
	}
	if _, code, err := actingOrg(userReq, orgB); err == nil || code != http.StatusForbidden {
		t.Fatalf("user actingOrg(orgB) = (%d,%v), want 403", code, err)
	}
	if _, code, err := actingOrg(userNoOrgReq, orgA); err == nil || code != http.StatusForbidden {
		t.Fatalf("user without org actingOrg = (%d,%v), want 403", code, err)
	}
	if _, code, err := actingOrg(svcNoOrgReq, orgA); err == nil || code != http.StatusForbidden {
		t.Fatalf("svc without org actingOrg = (%d,%v), want 403", code, err)
	}

	// sendingOrg
	if _, code, err := sendingOrg(userReq, orgA); err == nil || code != http.StatusForbidden {
		t.Fatalf("user sendingOrg = (%d,%v), want 403", code, err)
	}
	if _, code, err := sendingOrg(orgAdminReq, orgA); err == nil || code != http.StatusForbidden {
		t.Fatalf("org:admin sendingOrg = (%d,%v), want 403", code, err)
	}
	if org, code, err := sendingOrg(svcReq, ""); err != nil || code != 0 || org != orgA {
		t.Fatalf("svc sendingOrg(empty) = (%q,%d,%v)", org, code, err)
	}
	if _, code, err := sendingOrg(svcReq, orgB); err == nil || code != http.StatusForbidden {
		t.Fatalf("svc sendingOrg(orgB) = (%d,%v), want 403", code, err)
	}
	if org, code, err := sendingOrg(operatorReq, orgB); err != nil || code != 0 || org != orgB {
		t.Fatalf("operator sendingOrg(orgB) = (%q,%d,%v)", org, code, err)
	}

	// resolveStreamRecipient
	if got, org, code, err := resolveStreamRecipient(userReq); err != nil || code != 0 || got != userID || org != orgA {
		t.Fatalf("user stream recipient = (%q,%q,%d,%v)", got, org, code, err)
	}
	if _, _, code, err := resolveStreamRecipient(userNoOrgReq); err == nil || code != http.StatusForbidden {
		t.Fatalf("user without org stream recipient = (%d,%v), want 403", code, err)
	}
	if _, _, code, err := resolveStreamRecipient(svcReq); err == nil || code != http.StatusForbidden {
		t.Fatalf("service stream recipient = (%d,%v), want 403", code, err)
	}
}
