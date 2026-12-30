// Package api implements the HTTP surface of byz-notifications, preserving
// the Spring Boot wire contract and deprecated route aliases.
package api

import (
	"log/slog"
	"net/http"

	"github.com/Syluxso/byz-notifications/sse"
	"github.com/Syluxso/byz-notifications/store"
	"github.com/Syluxso/byz-platform/httpx"
	"github.com/Syluxso/byz-platform/iam"
	"github.com/Syluxso/byz-platform/obs"
)

// Options wires the HTTP server.
type Options struct {
	Store    *store.Store
	SSE      *sse.Hub
	Email    *EmailSender
	Verifier *iam.Verifier
	LogBuf   *obs.Buffer
	Ready    httpx.ReadyFunc
	Logger   *slog.Logger
}

// Server holds the handlers' shared dependencies.
type Server struct {
	opts Options
	log  *slog.Logger
}

// Explicit AllowHeaders are required because Fetch/CORS never matches
// Authorization against "*".
var corsOptions = httpx.CORSOptions{
	AllowMethods:  []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
	AllowHeaders:  []string{"Authorization", "Content-Type", "X-Tenant-ID", "X-Recipient-Id", "X-Request-Id", "Last-Event-Id"},
	ExposeHeaders: []string{"X-Request-Id"},
}

// New builds the HTTP handler with middleware matching the Byzantine Go fleet.
func New(opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	s := &Server{opts: opts, log: opts.Logger}

	mux := http.NewServeMux()
	// Public health, readiness (/healthz, /readyz, /actuator/health), and Prometheus metrics.
	httpx.Health(mux, opts.Ready)
	mux.Handle("GET /metrics", obs.Metrics())
	mux.Handle("GET /actuator/prometheus", obs.Metrics())

	auth := opts.Verifier.FromRequest
	protected := func(h http.HandlerFunc) http.Handler { return auth(withTenantHeader(h)) }
	operatorOnly := func(h http.HandlerFunc) http.Handler { return auth(withTenantHeader(requireOperator(h))) }

	// In-app notifications mounted on both canonical and deprecated base paths.
	// Handlers enforce Access rules: createInApp pins non-operators to their own
	// org, inbox reads/writes scope service tokens to their org, and /stream
	// refuses service tokens.
	for _, base := range []string{"/api/v1/notifications", "/api/notifications"} {
		mux.Handle("POST "+base+"/in-app", protected(s.createInApp))
		mux.Handle("GET "+base, protected(s.listNotifications))
		mux.Handle("GET "+base+"/unread-count", protected(s.unreadCount))
		mux.Handle("GET "+base+"/stream", protected(s.streamNotifications))
		mux.Handle("PATCH "+base+"/{id}/read", protected(s.markRead))
		mux.Handle("POST "+base+"/mark-all-read", protected(s.markAllRead))
		mux.Handle("DELETE "+base+"/{id}", protected(s.deleteNotification))
	}

	// Email send mounted on canonical and deprecated alias (sendingOrg restricts
	// to operators and own-org service tokens).
	mux.Handle("POST /api/v1/email/send", protected(s.sendEmail))
	mux.Handle("POST /api/v1/admin/email/send", protected(s.sendEmail))

	// Email provider configuration CRUD (operator only).
	mux.Handle("GET /api/v1/admin/email-config", operatorOnly(s.listEmailConfigs))
	mux.Handle("POST /api/v1/admin/email-config", operatorOnly(s.upsertEmailConfig))
	mux.Handle("DELETE /api/v1/admin/email-config/{id}", operatorOnly(s.deleteEmailConfig))

	// Admin ops endpoints kept for byz-admin compatibility (operator only).
	if opts.LogBuf != nil {
		mux.Handle("GET /api/v1/admin/logs", operatorOnly(obs.LogsHandler(opts.LogBuf).ServeHTTP))
	}
	mux.Handle("GET /api/v1/admin/db/tables", operatorOnly(s.listTables))
	mux.Handle("GET /api/v1/admin/db/tables/{table}", operatorOnly(s.tableData))

	return httpx.Chain(mux,
		httpx.RequestID,
		httpx.CORS(corsOptions),
		obs.HTTPMetrics("byz-notifications"),
		obs.RequestLogger(opts.Logger),
	)
}
