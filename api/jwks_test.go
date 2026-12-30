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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Syluxso/byz-platform/iam"
	"github.com/golang-jwt/jwt/v5"
)

func TestNewLazyVerifierSurvivesStartupOutage(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	const kid = "lazy-kid-1"
	jwksBody, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": kid,
			"n":   base64.RawURLEncoding.EncodeToString(priv.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.E)).Bytes()),
		}},
	})

	var healthy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksBody)
	}))
	defer srv.Close()

	// Must succeed even while JWKS returns 503.
	v, err := NewLazyVerifier(context.Background(), iam.Options{
		JWKSURL:  srv.URL,
		Issuers:  []string{"https://iam.test"},
		Audience: "byz-api",
		Realm:    "byz-notifications",
	}, nil)
	if err != nil {
		t.Fatalf("NewLazyVerifier failed while IAM down: %v", err)
	}

	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://iam.test",
		"aud": "byz-api",
		"sub": "00000000-0000-4000-8000-000000000001",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = kid
	signed, err := tok.SignedString(priv)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}

	// Still down -> Validate fails cleanly without panicking.
	if _, err := v.Validate(signed); err == nil {
		t.Fatal("expected Validate error while JWKS is down")
	}

	// IAM recovers -> next Validate loads JWKS lazily and succeeds.
	healthy.Store(true)
	claims, err := v.Validate(signed)
	if err != nil {
		t.Fatalf("expected Validate to succeed after JWKS recovery, got %v", err)
	}
	if claims.Subject != "00000000-0000-4000-8000-000000000001" {
		t.Fatalf("unexpected subject: %q", claims.Subject)
	}
}
