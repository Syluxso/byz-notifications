// byz-notifications is the Go replacement for the Spring Boot notifications
// service (port 8081). It shares the existing notifications Postgres schema
// and AES-GCM credential encryption envelope with zero caller changes.
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Syluxso/byz-notifications/api"
	"github.com/Syluxso/byz-notifications/drivers"
	"github.com/Syluxso/byz-notifications/drivers/mailersend"
	"github.com/Syluxso/byz-notifications/drivers/sendgrid"
	"github.com/Syluxso/byz-notifications/internal/consumer"
	"github.com/Syluxso/byz-notifications/schema"
	"github.com/Syluxso/byz-notifications/sse"
	"github.com/Syluxso/byz-notifications/store"
	"github.com/Syluxso/byz-platform/config"
	"github.com/Syluxso/byz-platform/iam"
	"github.com/Syluxso/byz-platform/migrate"
	"github.com/Syluxso/byz-platform/obs"
	"github.com/Syluxso/byz-platform/shutdown"
	pstore "github.com/Syluxso/byz-platform/store"
)

const serviceName = "byz-notifications"

func main() {
	if err := run(); err != nil {
		log.Fatalf("%s: %v", serviceName, err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger, logBuf := obs.New(serviceName, obs.Options{})
	cfg := config.Load(serviceName, config.Service{Port: "8081"})

	dbURL := normalizeDBURL(cfg.DBURL, os.Getenv("DB_USER"), os.Getenv("DB_PASS"))
	if dbURL == "" {
		return fmt.Errorf("DB_URL is required")
	}
	encKey := config.Env("ENCRYPTION_KEY", "")
	if encKey == "" {
		return fmt.Errorf("ENCRYPTION_KEY is required")
	}
	cipher, err := store.NewCipher(encKey)
	if err != nil {
		return err
	}

	db, err := pstore.Open(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	migrations, err := schema.Migrations()
	if err != nil {
		return err
	}
	if _, err := schema.BaselineFlyway(ctx, db, migrations, logger); err != nil {
		return err
	}
	if err := migrate.Run(ctx, db, migrate.Options{
		Schema:     schema.Name,
		Migrations: migrations,
		Logger:     logger,
	}); err != nil {
		return err
	}

	verifier, err := api.NewLazyVerifier(ctx, iam.Options{
		JWKSURL:   cfg.JWKSURL,
		Issuers:   cfg.Issuers,
		Audience:  cfg.Audience,
		PublicURL: cfg.PublicURL,
		Realm:     serviceName,
		OnReject:  obs.AuthRejected(serviceName),
	}, logger)
	if err != nil {
		return fmt.Errorf("iam: %w", err)
	}

	st := store.New(db, cipher)
	hub := sse.New(sse.Options{Logger: logger})
	sender := &api.EmailSender{
		Store: st,
		Providers: map[string]drivers.Provider{
			"sendgrid":   sendgrid.New(config.Env("SENDGRID_API_URL", ""), nil),
			"mailersend": mailersend.New(config.Env("MAILERSEND_API_URL", ""), nil),
		},
	}

	eventHandlers := &consumer.Handlers{
		Store:  st,
		SSE:    hub,
		Email:  sender,
		Logger: logger,
	}
	cons, err := consumer.New(consumer.Options{
		Name:    "events",
		Brokers: cfg.KafkaBrokers,
		Group:   config.Env("KAFKA_CONSUMER_GROUP", "notifications"),
		Topics:  []string{consumer.TopicIAMUser, consumer.TopicNotificationIntent},
		Enabled: cfg.KafkaEnabled,
		Logger:  logger,
	}, eventHandlers.Handle)
	if err != nil {
		return err
	}
	go cons.Run(ctx)

	handler := api.New(api.Options{
		Store:      st,
		SSE:        hub,
		Email:      sender,
		Verifier:   verifier,
		AdminOrgID: config.Env("BYZ_ADMIN_ORGANIZATION_ID", ""),
		LogBuf:     logBuf,
		Ready:      pstore.Health(db),
		Logger:     logger,
	})

	// Deliberately omit a global WriteTimeout so 30-minute SSE streams stay open.
	// RegisterOnShutdown closes open SSE streams immediately so srv.Shutdown
	// returns promptly instead of hitting the 10-second drain deadline.
	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	srv.RegisterOnShutdown(func() { _ = hub.Close(context.Background()) })
	logger.Info("byz-notifications starting", "addr", srv.Addr, "kafka", cfg.KafkaEnabled)
	// Stop consuming, close SSE streams (idempotent), then close the Postgres pool.
	return shutdown.Run(ctx, srv, cons.Close, hub.Close, pstore.Closer(db))
}

// normalizeDBURL converts Java's jdbc:postgresql:// URL (plus optional DB_USER
// and DB_PASS) into a standard postgres:// DSN accepted by pgx.
// Preserves sslmode when omitted (pgx defaults to prefer, matching JDBC), and
// falls back to Java's default db/db credentials only for bare jdbc: URLs.
func normalizeDBURL(raw, user, pass string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	isJDBC := strings.HasPrefix(raw, "jdbc:")
	raw = strings.TrimPrefix(raw, "jdbc:")
	if strings.HasPrefix(raw, "postgresql://") {
		raw = "postgres://" + strings.TrimPrefix(raw, "postgresql://")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.User == nil {
		if user == "" && isJDBC {
			user = "db"
			if pass == "" {
				pass = "db"
			}
		}
		if user != "" {
			if pass != "" {
				u.User = url.UserPassword(user, pass)
			} else {
				u.User = url.User(user)
			}
		}
	}
	return u.String()
}
