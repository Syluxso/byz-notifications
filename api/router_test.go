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
	adminOrg := uuid.NewString()
	orgA := uuid.NewString()
	orgB := uuid.NewString()

	h := New(Options{Verifier: v, AdminOrgID: adminOrg, LogBuf: logBuf})
	userTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "organization_id": orgA})
	orgAdminTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "organization_id": orgA, "roles": []string{"org:admin"}})
	platformTok := sign(jwt.MapClaims{"sub": uuid.NewString(), "organization_id": adminOrg})

	// Ordinary user token is refused (403) on all admin/producer routes.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/admin/db/tables", ""},
		{http.MethodGet, "/api/v1/admin/logs", ""},
		{http.MethodGet, "/api/v1/admin/email-config", ""},
		{http.MethodPost, "/api/v1/email/send", `{}`},
		{http.MethodPost, "/api/v1/notifications/in-app", `{}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+userTok)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("user %s %s = %d, want 403", tc.method, tc.path, rr.Code)
		}
	}

	// org:admin gets 403 when trying to create a notification for another org.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/in-app",
		strings.NewReader(`{"organizationId":"`+orgB+`","userId":"`+uuid.NewString()+`","title":"t","message":"m"}`))
	req.Header.Set("Authorization", "Bearer "+orgAdminTok)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-org create = %d, want 403", rr.Code)
	}

	// Platform admin org token is allowed on admin logs.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/logs", nil)
	req.Header.Set("Authorization", "Bearer "+platformTok)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("platform admin logs = %d, want 200", rr.Code)
	}
}
