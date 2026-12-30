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

## Who May Call What

| Route | Allowed |
|---|---|
| `/api/v1/admin/db/*`, `/api/v1/admin/logs`, `/api/v1/admin/email-config` | Operators only |
| `POST /api/v1/email/send` (and the `/admin/email/send` alias) | Operators, or a service token sending as its own org |
| `POST /api/v1/notifications/in-app` | Any token with an `organization_id`, for its own org; operators for any org |
| Inbox reads and writes (list, unread-count, read, mark-all-read, delete) | Any token with an `organization_id`, for one user in that org |
| `GET /api/v1/notifications/stream` | User tokens only, for their own bell |

- **Operator**: a password login through IAM's `byz-admin` client (`grant_type=password`, `client_id=byz-admin`), the same rule byz-iam and byz-directory use. IAM issues that client's tokens only to users of the org that owns it. Role claims are not trusted for this.
- **Service token**: `grant_type=client_credentials`. It names the user in `X-Recipient-Id` (or `?userId`) and only ever reaches that user's rows in its own org.
- Every inbox query filters on `organization_id` as well as `user_id`. Rows created before V5 carry the all-zeros org: run `scripts/backfill-org.sql` once so they stay visible.

## Stuck Kafka record

The consumer retries a failing record with backoff (up to 30s) until it succeeds or the handler marks it permanent (bad JSON, missing ids). A record that keeps failing for any other reason blocks its partition. To spot one:

- `notifications_consumer_record_attempts{topic,partition}` keeps rising (it drops to 0 once the record is handled), and `notifications_consumer_lag` grows.
- The log repeats `kafka handle failed; retrying` with the same `partition` and `offset` and a rising `attempt`.

Fix the cause if you can (usually Postgres). To skip the record instead, stop the service and move the group past it, then start the service:

```sh
kafka-consumer-groups.sh --bootstrap-server 127.0.0.1:9092 --group notifications \
  --topic <topic>:<partition> --reset-offsets --to-offset <offset+1> --execute
```

## Local Run & Tests

```sh
# Unit tests (DB tests skip when TEST_DB_URL is unset)
go test -race ./...

# Full E2E suite against Postgres 16 + in-process Kafka (kfake) + mock providers.
# -p 1: the root and schema packages both reset the same database.
TEST_DB_URL='postgres://db:db@127.0.0.1:5432/notifications?sslmode=disable' go test -p 1 -race -v ./...

# Build binary
make build
```

See [DEPLOY-LINODE.md](DEPLOY-LINODE.md) for cutover and rollback steps.
