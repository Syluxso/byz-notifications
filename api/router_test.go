package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Syluxso/byz-platform/iam"
	"github.com/Syluxso/byz-platform/obs"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func testVerifierWithSigner(t *testing.T) (*iam.Verifier, func(jwt.MapClaims) string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	const kid = "k1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"use": "sig",
				"alg": "RS256",
				"kid": kid,
				"n":   base64.RawURLEncoding.EncodeToString(priv.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.E)).Bytes()),
			}},
		})
	}))
	t.Cleanup(srv.Close)

	v, err := iam.NewVerifier(context.Background(), iam.Options{
		JWKSURL:  srv.URL,
		Issuers:  []string{"https://iam.test"},
		Audience: "byz-api",
		Realm:    "byz-notifications",
	})
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}
	sign := func(claims jwt.MapClaims) string {
		claims["iss"] = "https://iam.test"
		claims["aud"] = "byz-api"
		claims["exp"] = time.Now().Add(time.Hour).Unix()
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		tok.Header["kid"] = kid
		s, err := tok.SignedString(priv)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return s
	}
	return v, sign
}

func testVerifier(t *testing.T) *iam.Verifier {
	v, _ := testVerifierWithSigner(t)
	return v
}

func TestCORSPreflightAllowsAuthorization(t *testing.T) {
	h := New(Options{Verifier: testVerifier(t)})

	req := httptest.NewRequest(http.MethodOptions, "/api/v1/notifications/stream", nil)
	req.Header.Set("Origin", "https://admin.swellswim.dev")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "authorization, x-tenant-id")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", rr.Code)
	}
	allowHeaders := strings.ToLower(rr.Header().Get("Access-Control-Allow-Headers"))
	if allowHeaders == "*" {
		t.Fatalf("Access-Control-Allow-Headers must not be literal '*': got %q", allowHeaders)
	}
	for _, want := range []string{"authorization", "content-type", "x-tenant-id", "x-recipient-id"} {
		if !strings.Contains(allowHeaders, want) {
			t.Fatalf("Access-Control-Allow-Headers missing %q: got %q", want, allowHeaders)
		}
	}
	if rr.Header().Get("Access-Control-Allow-Origin") != "https://admin.swellswim.dev" {
		t.Fatalf("unexpected Allow-Origin: %q", rr.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestActuatorPrometheusAndAuthOrder(t *testing.T) {
	h := New(Options{Verifier: testVerifier(t)})

	// /actuator/prometheus is public (matches Java).
	req := httptest.NewRequest(http.MethodGet, "/actuator/prometheus", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /actuator/prometheus = %d, want 200", rr.Code)
	}

	// Unauthenticated request with malformed X-Tenant-ID must return 401 (auth runs before tenant filter).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/notifications", nil)
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth bad X-Tenant-ID = %d, want 401", rr.Code)
	}
}

func TestAdminRBACAndOrgScope(t *testing.T) {
	v, sign := testVerifierWithSigner(t)
	_, logBuf := obs.New("test", obs.Options{})
	orgA := uuid.NewString()
	orgB := uuid.NewString()

	h := New(Options{Verifier: v, LogBuf: logBuf})
	userTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "grant_type": "password", "client_id": "swell-front", "organization_id": orgA})
	orgAdminTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "grant_type": "password", "client_id": "swell-front", "organization_id": orgA, "roles": []string{"org:admin"}})
	svcTok := sign(jwt.MapClaims{"sub": "swell-api", "grant_type": "client_credentials", "organization_id": orgA})
	noOrgTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "grant_type": "password", "client_id": "swell-front"})
	operatorTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "grant_type": "password", "client_id": "byz-admin", "organization_id": orgA})

	// Non-operator tokens (user, org:admin, service) are refused (403) on operator routes.
	cfgID := uuid.NewString()
	for _, tc := range []struct {
		name, tok, method, path, body string
	}{
		{"user db tables", userTok, http.MethodGet, "/api/v1/admin/db/tables", ""},
		{"user logs", userTok, http.MethodGet, "/api/v1/admin/logs", ""},
		{"user list configs", userTok, http.MethodGet, "/api/v1/admin/email-config", ""},
		{"user upsert config", userTok, http.MethodPost, "/api/v1/admin/email-config", `{}`},
		{"user delete config", userTok, http.MethodDelete, "/api/v1/admin/email-config/" + cfgID, ""},
		{"orgAdmin list configs", orgAdminTok, http.MethodGet, "/api/v1/admin/email-config", ""},
		{"orgAdmin logs", orgAdminTok, http.MethodGet, "/api/v1/admin/logs", ""},
		{"svc db tables", svcTok, http.MethodGet, "/api/v1/admin/db/tables", ""},
		{"svc logs", svcTok, http.MethodGet, "/api/v1/admin/logs", ""},
		{"svc list configs", svcTok, http.MethodGet, "/api/v1/admin/email-config", ""},
		{"svc upsert config", svcTok, http.MethodPost, "/api/v1/admin/email-config", `{}`},
		{"svc delete config", svcTok, http.MethodDelete, "/api/v1/admin/email-config/" + cfgID, ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.tok)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s: got %d, want 403", tc.name, rr.Code)
		}
	}

	// User and org:admin tokens cannot send email.
	for _, tc := range []struct {
		name, tok, path string
	}{
		{"user email send", userTok, "/api/v1/email/send"},
		{"user admin email send", userTok, "/api/v1/admin/email/send"},
		{"orgAdmin email send", orgAdminTok, "/api/v1/email/send"},
		{"orgAdmin admin email send", orgAdminTok, "/api/v1/admin/email/send"},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"organizationId":"`+orgA+`","toEmail":"a@b.test","subject":"s","htmlBody":"<p>x</p>"}`))
		req.Header.Set("Authorization", "Bearer "+tc.tok)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s: got %d, want 403", tc.name, rr.Code)
		}
	}

	// Cross-org send/create, missing-org create, and service stream are refused (403).
	for _, tc := range []struct {
		name, tok, method, path, body string
	}{
		{"svc cross-org email send", svcTok, http.MethodPost, "/api/v1/email/send", `{"organizationId":"` + orgB + `","toEmail":"a@b.test","subject":"s","htmlBody":"<p>x</p>"}`},
		{"svc cross-org create", svcTok, http.MethodPost, "/api/v1/notifications/in-app", `{"organizationId":"` + orgB + `","userId":"` + uuid.NewString() + `","title":"t","message":"m"}`},
		{"no-org create", noOrgTok, http.MethodPost, "/api/v1/notifications/in-app", `{"organizationId":"` + orgA + `","userId":"` + uuid.NewString() + `","title":"t","message":"m"}`},
		{"svc stream", svcTok, http.MethodGet, "/api/v1/notifications/stream", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.tok)
		if tc.method == http.MethodGet {
			req.Header.Set("X-Recipient-Id", uuid.NewString())
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s: got %d, want 403", tc.name, rr.Code)
		}
	}

	// Operator token is allowed on admin logs.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/logs", nil)
	req.Header.Set("Authorization", "Bearer "+operatorTok)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("operator logs = %d, want 200", rr.Code)
	}
}

func TestRequestBodySizeLimit413(t *testing.T) {
	v, sign := testVerifierWithSigner(t)
	h := New(Options{Verifier: v})
	orgA := uuid.NewString()
	svcTok := sign(jwt.MapClaims{"sub": "swell-api", "grant_type": "client_credentials", "organization_id": orgA})
	operatorTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "grant_type": "password", "client_id": "byz-admin", "organization_id": orgA})

	oversized := `{"pad":"` + strings.Repeat("a", maxJSONBodyBytes+1024) + `"}`
	for _, tc := range []struct {
		name, path, tok string
	}{
		{"in-app create", "/api/v1/notifications/in-app", svcTok},
		{"email send", "/api/v1/email/send", svcTok},
		{"email config upsert", "/api/v1/admin/email-config", operatorTok},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(oversized))
		req.Header.Set("Authorization", "Bearer "+tc.tok)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s oversized body: got %d, want 413", tc.name, rr.Code)
		}
	}
}
