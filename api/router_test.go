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

	"github.com/Syluxso/byz-platform/iam"
)

func testVerifier(t *testing.T) *iam.Verifier {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"use": "sig",
				"alg": "RS256",
				"kid": "k1",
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
