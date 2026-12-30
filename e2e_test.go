package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Syluxso/byz-notifications/api"
	"github.com/Syluxso/byz-notifications/drivers"
	"github.com/Syluxso/byz-notifications/drivers/mailersend"
	"github.com/Syluxso/byz-notifications/drivers/sendgrid"
	"github.com/Syluxso/byz-notifications/internal/consumer"
	"github.com/Syluxso/byz-notifications/schema"
	"github.com/Syluxso/byz-notifications/sse"
	"github.com/Syluxso/byz-notifications/store"
	"github.com/Syluxso/byz-platform/iam"
	"github.com/Syluxso/byz-platform/migrate"
	"github.com/Syluxso/byz-platform/obs"
	pstore "github.com/Syluxso/byz-platform/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

const testEncKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

type fakeProviderReq struct {
	auth string
	body map[string]any
}

func startFakeJWKS(t *testing.T) (*httptest.Server, func(claims jwt.MapClaims) string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	const kid = "test-kid-1"
	jwks := map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": kid,
			"n":   base64.RawURLEncoding.EncodeToString(priv.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.E)).Bytes()),
		}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwks)
	}))
	t.Cleanup(srv.Close)

	sign := func(claims jwt.MapClaims) string {
		if _, ok := claims["iss"]; !ok {
			claims["iss"] = "https://iam.test"
		}
		if _, ok := claims["aud"]; !ok {
			claims["aud"] = "byz-api"
		}
		claims["exp"] = time.Now().Add(time.Hour).Unix()
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		tok.Header["kid"] = kid
		s, err := tok.SignedString(priv)
		if err != nil {
			t.Fatalf("sign jwt: %v", err)
		}
		return s
	}
	return srv, sign
}

func startFakeEmailServer(t *testing.T, statusFn func(body map[string]any) int) (*httptest.Server, func() []fakeProviderReq) {
	t.Helper()
	var mu sync.Mutex
	var got []fakeProviderReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		got = append(got, fakeProviderReq{auth: r.Header.Get("Authorization"), body: body})
		mu.Unlock()
		code := http.StatusAccepted
		if statusFn != nil {
			code = statusFn(body)
		}
		w.WriteHeader(code)
		if code >= 400 {
			_, _ = w.Write([]byte(`{"errors":["rejected"]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []fakeProviderReq {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]fakeProviderReq, len(got))
		copy(cp, got)
		return cp
	}
}

func doJSON(t *testing.T, method, url, token string, headers map[string]string, body any) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func TestEndToEnd(t *testing.T) {
	dsn := os.Getenv("TEST_DB_URL")
	if dsn == "" {
		t.Skip("TEST_DB_URL not set")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	db, err := pstore.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `DROP SCHEMA IF EXISTS notifications CASCADE`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	migs, err := schema.Migrations()
	if err != nil {
		t.Fatalf("migrations: %v", err)
	}
	if err := migrate.Run(ctx, db, migrate.Options{Schema: schema.Name, Migrations: migs}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	cipher, err := store.NewCipher(testEncKey)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	st := store.New(db, cipher)
	logger, logBuf := obs.New("byz-notifications-test", obs.Options{})
	hub := sse.New(sse.Options{Heartbeat: 40 * time.Millisecond, TTL: 10 * time.Second, Logger: logger})
	defer hub.Close(ctx)

	sgSrv, sgCalls := startFakeEmailServer(t, func(body map[string]any) int {
		if body["subject"] == "FAIL_ME" {
			return http.StatusUnprocessableEntity
		}
		return http.StatusAccepted
	})
	msSrv, msCalls := startFakeEmailServer(t, nil)

	sender := &api.EmailSender{
		Store: st,
		Providers: map[string]drivers.Provider{
			"sendgrid":   sendgrid.New(sgSrv.URL, sgSrv.Client()),
			"mailersend": mailersend.New(msSrv.URL, msSrv.Client()),
		},
	}

	jwksSrv, signJWT := startFakeJWKS(t)
	verifier, err := iam.NewVerifier(ctx, iam.Options{
		JWKSURL:  jwksSrv.URL,
		Issuers:  []string{"https://iam.test"},
		Audience: "byz-api",
		Realm:    "byz-notifications",
	})
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}

	adminOrgID := uuid.NewString()
	httpSrv := httptest.NewServer(api.New(api.Options{
		Store:    st,
		SSE:      hub,
		Email:    sender,
		Verifier: verifier,
		LogBuf:   logBuf,
		Ready:    pstore.Health(db),
		Logger:   logger,
	}))
	defer httpSrv.Close()

	orgID := uuid.NewString()
	otherOrgID := uuid.NewString()
	userID := uuid.NewString()
	tenantID := uuid.NewString()

	userTok := signJWT(jwt.MapClaims{"sub": userID, "organization_id": orgID, "tenant_id": tenantID, "grant_type": "password", "client_id": "swell-front"})
	otherOrgUserTok := signJWT(jwt.MapClaims{"sub": userID, "organization_id": otherOrgID, "grant_type": "password", "client_id": "swell-front"})
	userNoOrgTok := signJWT(jwt.MapClaims{"sub": uuid.NewString(), "grant_type": "password", "client_id": "swell-front"})
	operatorTok := signJWT(jwt.MapClaims{"sub": uuid.NewString(), "organization_id": adminOrgID, "grant_type": "password", "client_id": "byz-admin"})
	svcTok := signJWT(jwt.MapClaims{"sub": "swell-api", "organization_id": orgID, "grant_type": "client_credentials"})
	svcNoOrgTok := signJWT(jwt.MapClaims{"sub": "orphan-svc", "grant_type": "client_credentials"})

	// 1. Health / Readiness / Metrics / Prometheus / Auth guard.
	for _, path := range []string{"/actuator/health", "/actuator/prometheus", "/healthz", "/readyz", "/metrics"} {
		resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+path, "", nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, resp.StatusCode)
		}
	}
	if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications", "", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET notifications = %d, want 401", resp.StatusCode)
	}

	// 2. Service token and org-less user token cannot open SSE stream (403); user token opens live stream.
	if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications/stream", svcTok, map[string]string{"X-Recipient-Id": userID}, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("service SSE stream = %d, want 403", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications/stream", userNoOrgTok, nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user no-org SSE stream = %d, want 403", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications", userNoOrgTok, nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user no-org list = %d, want 403", resp.StatusCode)
	}
	sseCtx, sseCancel := context.WithCancel(ctx)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, httpSrv.URL+"/api/v1/notifications/stream", nil)
	sseReq.Header.Set("Authorization", "Bearer "+userTok)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("open sse: %v", err)
	}
	defer sseResp.Body.Close()
	deadline := time.Now().Add(time.Second)
	for hub.ActiveCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// 3. Create in-app: cross-org and missing-org tokens refused (403); own-org succeeds + streams over SSE.
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/notifications/in-app", userTok, nil, map[string]any{
		"organizationId": otherOrgID, "userId": userID, "title": "Nope", "message": "Cross-org",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user cross-org create in-app = %d, want 403", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/notifications/in-app", svcTok, nil, map[string]any{
		"organizationId": otherOrgID, "userId": userID, "title": "Nope", "message": "Cross-org",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("svc cross-org create in-app = %d, want 403", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/notifications/in-app", userNoOrgTok, nil, map[string]any{
		"organizationId": orgID, "userId": userID, "title": "Nope", "message": "No org",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user no-org create in-app = %d, want 403", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/notifications/in-app", svcNoOrgTok, nil, map[string]any{
		"organizationId": orgID, "userId": userID, "title": "Nope", "message": "No org",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("svc no-org create in-app = %d, want 403", resp.StatusCode)
	}
	resp, raw := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/notifications/in-app", svcTok, nil, map[string]any{
		"userId":   userID,
		"title":    "Hello",
		"message":  "First notice",
		"link":     "/app/me",
		"data":     map[string]any{"order": 42},
		"priority": "high",
		"source":   "e2e",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create in-app = %d body=%s", resp.StatusCode, raw)
	}
	var created struct {
		ID   string `json:"id"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode created: %v body=%s", err, raw)
	}
	var gotData map[string]any
	if err := json.Unmarshal([]byte(created.Data), &gotData); err != nil || gotData["order"] != float64(42) {
		t.Fatalf("expected raw JSON string containing order=42, got %q (err=%v)", created.Data, err)
	}

	// Verify SSE delivered notification + ping.
	br := bufio.NewReader(sseResp.Body)
	var sawNotif, sawPing bool
	sseReadDone := make(chan struct{})
	go func() {
		defer close(sseReadDone)
		for i := 0; i < 30 && !(sawNotif && sawPing); i++ {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"First notice"`) && strings.Contains(line, `"unreadCount":1`) {
				sawNotif = true
			}
			if line == ":ping" {
				sawPing = true
			}
		}
	}()
	select {
	case <-sseReadDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE notification + ping")
	}
	if !sawNotif || !sawPing {
		t.Fatalf("sse missing frames: notif=%v ping=%v", sawNotif, sawPing)
	}
	sseCancel()

	// Create a second row under otherOrgID for the same user using operator token.
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/notifications/in-app", operatorTok, nil, map[string]any{
		"organizationId": otherOrgID,
		"userId":         userID,
		"title":          "Second",
		"message":        "Other org row",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("alias create in-app = %d body=%s", resp.StatusCode, raw)
	}
	var otherRow struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &otherRow); err != nil {
		t.Fatalf("decode otherRow: %v body=%s", err, raw)
	}

	// Service token without org -> 403.
	if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications", svcNoOrgTok, map[string]string{"X-Recipient-Id": userID}, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("svc without org = %d, want 403", resp.StatusCode)
	}
	// BYZ-67: Service token (orgID) sees ONLY its own org's row across all inbox operations.
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/notifications?page=0&size=10", svcTok, map[string]string{"X-Recipient-Id": userID}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("svc list alias = %d body=%s", resp.StatusCode, raw)
	}
	var svcPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
		TotalElements int64 `json:"totalElements"`
	}
	if err := json.Unmarshal(raw, &svcPage); err != nil {
		t.Fatalf("decode svc page: %v", err)
	}
	if svcPage.TotalElements != 1 || len(svcPage.Content) != 1 || svcPage.Content[0].ID != created.ID {
		t.Fatalf("svc list must be org-scoped to %s, got %+v", created.ID, svcPage)
	}
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications/unread-count", svcTok, map[string]string{"X-Recipient-Id": userID}, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"count":1`) {
		t.Fatalf("svc unread count = %d %s, want 1", resp.StatusCode, raw)
	}
	if resp, _ := doJSON(t, http.MethodPatch, httpSrv.URL+"/api/v1/notifications/"+otherRow.ID+"/read", svcTok, map[string]string{"X-Recipient-Id": userID}, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("svc cross-org mark read = %d, want 404", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, httpSrv.URL+"/api/notifications/"+otherRow.ID, svcTok, map[string]string{"X-Recipient-Id": userID}, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("svc cross-org delete = %d, want 404", resp.StatusCode)
	}

	// BYZ-67: User token (orgID) sees ONLY its own org's row (NOT otherRow in otherOrgID).
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications?page=0&size=10", userTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("user list = %d body=%s", resp.StatusCode, raw)
	}
	var userInitialPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
		TotalElements int64 `json:"totalElements"`
	}
	if err := json.Unmarshal(raw, &userInitialPage); err != nil {
		t.Fatalf("decode user initial page: %v", err)
	}
	if userInitialPage.TotalElements != 1 || len(userInitialPage.Content) != 1 || userInitialPage.Content[0].ID != created.ID {
		t.Fatalf("user list must be org-scoped to %s, got %+v", created.ID, userInitialPage)
	}
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications/unread-count", userTok, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"count":1`) {
		t.Fatalf("user unread count = %d %s, want 1", resp.StatusCode, raw)
	}
	if resp, _ := doJSON(t, http.MethodPatch, httpSrv.URL+"/api/v1/notifications/"+otherRow.ID+"/read", userTok, nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("user cross-org mark read = %d, want 404", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, httpSrv.URL+"/api/notifications/"+otherRow.ID, userTok, nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("user cross-org delete = %d, want 404", resp.StatusCode)
	}

	// Create a second row in orgID using userTok (proves own-org create works for users) and verify pagination.
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/notifications/in-app", userTok, nil, map[string]any{
		"userId":  userID,
		"title":   "Same org second",
		"message": "Second row in orgID",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("user own-org create in-app = %d body=%s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/notifications?page=0&size=1", userTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("user list alias = %d body=%s", resp.StatusCode, raw)
	}
	var page struct {
		Content          []map[string]any `json:"content"`
		TotalElements    int64            `json:"totalElements"`
		TotalPages       int              `json:"totalPages"`
		Number           int              `json:"number"`
		Size             int              `json:"size"`
		NumberOfElements int              `json:"numberOfElements"`
		First            bool             `json:"first"`
		Last             bool             `json:"last"`
		Empty            bool             `json:"empty"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	if page.TotalElements != 2 || page.TotalPages != 2 || page.Number != 0 || page.Size != 1 || len(page.Content) != 1 ||
		page.NumberOfElements != 1 || !page.First || page.Last || page.Empty {
		t.Fatalf("unexpected page envelope: %+v", page)
	}

	// User mark read + soft delete on created.ID, then service mark-all-read clears remaining orgID row.
	if resp, _ := doJSON(t, http.MethodPatch, httpSrv.URL+"/api/v1/notifications/"+created.ID+"/read", userTok, nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("mark read = %d", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodDelete, httpSrv.URL+"/api/notifications/"+created.ID, userTok, nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("soft delete = %d", resp.StatusCode)
	}
	// Verify DB row has status='deleted' and non-null deleted_at.
	var delStatus string
	var delAt *time.Time
	if err := db.QueryRowContext(ctx, `SELECT status, deleted_at FROM notifications.notifications WHERE id = $1`, created.ID).Scan(&delStatus, &delAt); err != nil {
		t.Fatalf("verify soft delete row: %v", err)
	}
	if delStatus != "deleted" || delAt == nil {
		t.Fatalf("expected status=deleted & deleted_at set, got status=%q deleted_at=%v", delStatus, delAt)
	}
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/notifications/mark-all-read", svcTok, map[string]string{"X-Recipient-Id": userID}, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("svc mark-all-read = %d", resp.StatusCode)
	}
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications/unread-count", userTok, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"count":0`) {
		t.Fatalf("user unread after svc mark-all-read = %d %s, want 0", resp.StatusCode, raw)
	}
	// otherOrgUserTok MUST still see otherRow unread (count == 1).
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/notifications/unread-count", otherOrgUserTok, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"count":1`) {
		t.Fatalf("otherOrgUser unread after svc mark-all-read = %d %s, want 1", resp.StatusCode, raw)
	}

	// 4. Email provider config upsert merge rules + keyHint masking (operator only).
	for _, tok := range []string{userTok, svcTok} {
		if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/admin/email-config", tok, nil, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-operator list email-config = %d, want 403", resp.StatusCode)
		}
		if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/admin/email-config", tok, nil, map[string]any{
			"organizationId": otherOrgID,
			"provider":       "mailersend",
			"credentials":    map[string]string{"apiKey": "stolen", "fromEmail": "evil@other.test"},
		}); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-operator upsert email-config = %d, want 403", resp.StatusCode)
		}
	}
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/admin/email-config", operatorTok, nil, map[string]any{
		"organizationId": orgID,
		"provider":       "sendgrid",
		"credentials": map[string]string{
			"apiKey":    "SG.secret-9876",
			"fromEmail": "noreply@swell.test",
			"fromName":  "Swell",
			"brandName": "Swell",
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upsert config = %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "SG.secret-9876") || !strings.Contains(string(raw), `"keyHint":"...9876"`) {
		t.Fatalf("bad key masking: %s", raw)
	}
	// Update omitting apiKey and brandName -> preserves both!
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/admin/email-config", operatorTok, nil, map[string]any{
		"organizationId": orgID,
		"provider":       "sendgrid",
		"credentials": map[string]string{
			"apiKey":    "",
			"fromEmail": "ops@swell.test",
			"fromName":  "Swell Ops",
		},
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"keyHint":"...9876"`) || !strings.Contains(string(raw), `"brandName":"Swell"`) {
		t.Fatalf("merge preserve failed: %d %s", resp.StatusCode, raw)
	}

	// 5. Email send: user token, cross-org service token, and no-org service token refused (403).
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/email/send", userTok, nil, map[string]any{
		"organizationId": orgID, "toEmail": "a@example.com", "subject": "No", "htmlBody": "<p>No</p>",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user email send = %d, want 403", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/email/send", svcTok, nil, map[string]any{
		"organizationId": otherOrgID, "toEmail": "a@example.com", "subject": "No", "htmlBody": "<p>No</p>",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("svc cross-org email send = %d, want 403", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/email/send", svcNoOrgTok, nil, map[string]any{
		"organizationId": orgID, "toEmail": "a@example.com", "subject": "No", "htmlBody": "<p>No</p>",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("svc no-org email send = %d, want 403", resp.StatusCode)
	}
	// SendGrid success + failure + MailerSend.
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/email/send", svcTok, nil, map[string]any{
		"toEmail":  "parent@example.com",
		"toName":   "Alex",
		"subject":  "Hello",
		"htmlBody": "<p>Hi</p>",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"success":true`) {
		t.Fatalf("sendgrid send = %d %s", resp.StatusCode, raw)
	}
	// Deprecated alias upstream failure -> 422.
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/admin/email/send", svcTok, nil, map[string]any{
		"toEmail":  "parent@example.com",
		"subject":  "FAIL_ME",
		"htmlBody": "<p>Boom</p>",
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "Provider error:") {
		t.Fatalf("sendgrid fail = %d %s", resp.StatusCode, raw)
	}
	if len(sgCalls()) != 2 {
		t.Fatalf("expected 2 sendgrid calls, got %d", len(sgCalls()))
	}

	// MailerSend org config + send (operator only).
	resp, _ = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/admin/email-config", operatorTok, nil, map[string]any{
		"organizationId": otherOrgID,
		"provider":       "mailersend",
		"credentials": map[string]string{
			"apiKey":    "ms-key-5555",
			"fromEmail": "noreply@other.test",
			"brandName": "",
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mailersend config = %d", resp.StatusCode)
	}
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/email/send", operatorTok, nil, map[string]any{
		"organizationId": otherOrgID,
		"toEmail":        "user@other.test",
		"subject":        "MS Test",
		"htmlBody":       "<p>MS</p>",
	})
	if resp.StatusCode != http.StatusOK || len(msCalls()) != 1 {
		t.Fatalf("mailersend send = %d calls=%d body=%s", resp.StatusCode, len(msCalls()), raw)
	}

	// Non-operators refused (403) on delete; operator can delete.
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/admin/email-config", operatorTok, nil, nil)
	var allCfgs []struct {
		ID             string `json:"id"`
		OrganizationID string `json:"organizationId"`
	}
	_ = json.Unmarshal(raw, &allCfgs)
	for _, cfg := range allCfgs {
		if cfg.OrganizationID == otherOrgID {
			for _, tok := range []string{userTok, svcTok} {
				if dr, _ := doJSON(t, http.MethodDelete, httpSrv.URL+"/api/v1/admin/email-config/"+cfg.ID, tok, nil, nil); dr.StatusCode != http.StatusForbidden {
					t.Fatalf("non-operator delete email config = %d, want 403", dr.StatusCode)
				}
			}
		}
	}

	// 6. Kafka E2E via kfake: all 4 byz.iam.user events + intent + duplicate replay.
	cluster, err := kfake.NewCluster(
		kfake.NumBrokers(1),
		kfake.SeedTopics(1, consumer.TopicIAMUser, consumer.TopicNotificationIntent),
	)
	if err != nil {
		t.Fatalf("kfake: %v", err)
	}
	defer cluster.Close()

	evHandlers := &consumer.Handlers{Store: st, SSE: hub, Email: sender, Logger: logger}
	cons, err := consumer.New(consumer.Options{
		Name:       "e2e",
		Brokers:    cluster.ListenAddrs(),
		Group:      "notifications",
		Topics:     []string{consumer.TopicIAMUser, consumer.TopicNotificationIntent},
		Enabled:    true,
		Logger:     logger,
		MinBackoff: 10 * time.Millisecond,
	}, evHandlers.Handle)
	if err != nil {
		t.Fatalf("consumer new: %v", err)
	}
	consCtx, consCancel := context.WithCancel(ctx)
	go cons.Run(consCtx)

	prod, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
	if err != nil {
		t.Fatalf("producer: %v", err)
	}
	defer prod.Close()

	kafkaUser := uuid.NewString()
	regEventID := uuid.NewString()
	resetEventID := uuid.NewString()
	devRegID := uuid.NewString()
	devRevID := uuid.NewString()
	intentID := uuid.NewString()

	produce := func(topic string, payload any) {
		b, _ := json.Marshal(payload)
		if err := prod.ProduceSync(ctx, &kgo.Record{Topic: topic, Value: b}).FirstErr(); err != nil {
			t.Fatalf("produce %s: %v", topic, err)
		}
	}
	// Malformed optional tenantId on email send returns 400 (not 500 Postgres error).
	resp, raw = doJSON(t, http.MethodPost, httpSrv.URL+"/api/v1/email/send", svcTok, nil, map[string]any{
		"toEmail":  "parent@example.com",
		"subject":  "Bad tenant",
		"htmlBody": "<p>Bad</p>",
		"tenantId": "not-a-uuid",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad email tenantId = %d %s, want 400", resp.StatusCode, raw)
	}
	// user.registered (plus duplicate replay AND empty tenantId string!)
	regEv := map[string]any{
		"eventId": regEventID, "type": "user.registered",
		"organizationId": orgID, "tenantId": "", "userId": kafkaUser, "email": "k@example.com", "displayName": "Kai",
	}
	produce(consumer.TopicIAMUser, regEv)
	produce(consumer.TopicIAMUser, regEv) // duplicate must be ignored
	// user.password_reset_requested (Swell brand!)
	produce(consumer.TopicIAMUser, map[string]any{
		"eventId": resetEventID, "type": "user.password_reset_requested",
		"organizationId": orgID, "userId": kafkaUser, "email": "k@example.com",
		"displayName": "Kai", "resetUrl": "https://app.swellswim.dev/reset?t=abc",
	})
	produce(consumer.TopicIAMUser, map[string]any{
		"eventId": devRegID, "type": "device.registered",
		"organizationId": orgID, "userId": kafkaUser, "email": "k@example.com",
		"deviceLabel": "MacBook", "deviceIp": "10.0.0.1",
	})
	produce(consumer.TopicIAMUser, map[string]any{
		"eventId": devRevID, "type": "device.revoked",
		"organizationId": orgID, "userId": kafkaUser, "email": "k@example.com",
		"deviceLabel": "Old Phone",
	})
	produce(consumer.TopicNotificationIntent, map[string]any{
		"eventId": intentID, "type": "notification.intent",
		"organizationId": orgID, "userId": kafkaUser, "email": "k@example.com",
		"title": "Action needed", "message": "Please sign.", "channels": []string{"in_app", "email"},
	})

	// Wait for all 5 distinct events in processed_events.
	waitDeadline := time.Now().Add(10 * time.Second)
	var processedCount int
	for time.Now().Before(waitDeadline) {
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications.processed_events`).Scan(&processedCount)
		if processedCount == 5 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	consCancel()
	_ = cons.Close(ctx)

	if processedCount != 5 {
		t.Fatalf("expected 5 processed events, got %d", processedCount)
	}
	// kafkaUser must have exactly 4 in-app notices (reg once, devReg, devRev, intent).
	var inAppCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications.notifications WHERE user_id = $1 AND channel = 'in_app'`, kafkaUser).Scan(&inAppCount); err != nil {
		t.Fatalf("count kafka in-app: %v", err)
	}
	if inAppCount != 4 {
		t.Fatalf("expected 4 kafka in-app notices (deduped), got %d", inAppCount)
	}
	// Verify Swell branded password reset email was sent via SendGrid.
	var sawSwellReset bool
	for _, c := range sgCalls() {
		if c.body["subject"] == "Reset your Swell password" {
			sawSwellReset = true
		}
	}
	if !sawSwellReset {
		t.Fatal("expected Swell branded password reset email via SendGrid")
	}

	// 7. Admin ops endpoints (/api/v1/admin/logs and /api/v1/admin/db/tables) — operator only.
	for _, tok := range []string{userTok, svcTok} {
		for _, path := range []string{"/api/v1/admin/logs?lines=20", "/api/v1/admin/db/tables", "/api/v1/admin/db/tables/notifications?channel=in_app&size=5"} {
			if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+path, tok, nil, nil); resp.StatusCode != http.StatusForbidden {
				t.Fatalf("non-operator GET %s = %d, want 403", path, resp.StatusCode)
			}
		}
	}
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/admin/logs?lines=20", operatorTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin logs = %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/admin/db/tables", operatorTok, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"notifications"`) {
		t.Fatalf("admin db tables = %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/admin/db/tables/notifications?channel=in_app&size=5", operatorTok, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"columns"`) || !strings.Contains(string(raw), `"rows"`) {
		t.Fatalf("admin db rows = %d %s", resp.StatusCode, raw)
	}
	// Deleting an email config that does not exist is a 404, not a silent 204.
	if resp, _ := doJSON(t, http.MethodDelete, httpSrv.URL+"/api/v1/admin/email-config/"+uuid.NewString(), operatorTok, nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete missing email config = %d, want 404", resp.StatusCode)
	}
	if resp, _ := doJSON(t, http.MethodGet, httpSrv.URL+"/api/v1/admin/db/tables/unknown_table", operatorTok, nil, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown db table = %d, want 400", resp.StatusCode)
	}
	// Operator can delete email config (204).
	for _, cfg := range allCfgs {
		if cfg.OrganizationID == otherOrgID {
			if dr, _ := doJSON(t, http.MethodDelete, httpSrv.URL+"/api/v1/admin/email-config/"+cfg.ID, operatorTok, nil, nil); dr.StatusCode != http.StatusNoContent {
				t.Fatalf("operator delete email config = %d, want 204", dr.StatusCode)
			}
		}
	}
}
