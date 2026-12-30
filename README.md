# byz-notifications

Go rewrite of the Byzantine notifications service (`Syluxso/byz_notifications`, port `8081`) built on [`byz-platform`](https://github.com/Syluxso/byz-platform).

Drop-in replacement against the existing `notifications` Postgres schema and `ENCRYPTION_KEY`:

- In-app notifications and live Server-Sent Events (`/api/v1/notifications` and deprecated `/api/notifications`).
- Per-organization transactional email via SendGrid and MailerSend (`/api/v1/email/send`, deprecated `/api/v1/admin/email/send`, and `/api/v1/admin/email-config`) using the exact Java AES-GCM envelope (`base64(12B iv):base64(ciphertext+tag)`).
- Kafka consumers (`byz.iam.user`, `byz.notifications.intent`, group `notifications`) with transactional deduplication in `notifications.processed_events`.
- Admin ops endpoints kept for `byz-admin`: `/api/v1/admin/logs` and read-only `/api/v1/admin/db/tables[/{table}]`.
- Health and metrics: `/actuator/health`, `/healthz`, `/readyz`, `/metrics`.

## Layout

Follows the `byz-pay` platform-service layout:

```text
main.go             # wiring, config, JDBC DSN normalization, graceful shutdown
schema/             # verbatim V1..V6 SQL + Flyway baseline bridge
store/              # Postgres queries + AES-GCM credential cipher
sse/                # in-memory SSE hub (30m TTL, 25s :ping, non-blocking fan-out)
drivers/            # Provider interface + SendGrid & MailerSend HTTP drivers
api/                # net/http routes, auth/tenant/recipient scope, admin ops
internal/consumer/  # franz-go Kafka consumers + HTML-escaped email templates
```

## Local Run & Tests

```sh
# Unit tests (DB tests skip when TEST_DB_URL is unset)
go test -race ./...

# Full E2E suite against Postgres 16 + in-process Kafka (kfake) + mock providers
TEST_DB_URL='postgres://db:db@127.0.0.1:5432/notifications?sslmode=disable' go test -race -v ./...

# Build binary
make build
```

See [DEPLOY-LINODE.md](DEPLOY-LINODE.md) for cutover and rollback steps.
