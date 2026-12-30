# Deploying `byz-notifications` (Go) on the Linode

Drop-in replacement for the Java Spring Boot `byz_notifications` service on port `8081`. No nginx, caller, or database migration changes are required.

## Prerequisites

- Same Postgres database (`notifications` schema, Flyway `V1..V6` already applied).
- Exact same `ENCRYPTION_KEY` used by Java so existing `notifications.email_provider_configs` rows decrypt seamlessly.
- `byz-notifications.env` (mode `600`, `root:root`) at `/opt/services/notifications/byz-notifications.env`:

```env
PORT=8081
BIND=127.0.0.1
DB_URL=postgres://db:<password>@127.0.0.1:5432/notifications?sslmode=disable
ENCRYPTION_KEY=<exact-base64-key-from-java>
IAM_JWKS_URL=https://iam.byzantineapp.dev/.well-known/jwks.json
BYZ_KAFKA_ENABLED=true
KAFKA_BOOTSTRAP=127.0.0.1:9092
KAFKA_CONSUMER_GROUP=notifications
```

*(Java `jdbc:postgresql://...` URLs with `DB_USER` / `DB_PASS` are also accepted directly. Leave `IAM_ISSUERS` and `IAM_AUDIENCE` unset so branded-domain issuers and per-app audiences match Java behavior.)*

## Pre-Cutover Verification Completed (Local, `547ea05`)

1. **Dual-service Java + Go rehearsal (shared Postgres 16 + Kafka):**
   - Flyway `V1..V6` applied by Java -> Go logged `baselined flyway migrations` (`"count":6`), zero DDL errors; `/actuator/health`, `/actuator/prometheus`, `/healthz`, `/readyz`, `/metrics` all `200`.
   - Bidirectional AES-GCM parity: Go decrypted Java-encrypted SendGrid creds (`keyHint: ...9876`, `brandName: "Swell"`) and sent mail; Java decrypted Go-encrypted MailerSend creds (`keyHint: ...5555`, `brandName: "Claritas"`) confirming rollback safety.
   - Bidirectional in-app parity (Java <-> Go), plus `scripts/backfill-org.sql` (`-v iam_same_db=1` + `COMMIT;`) turned pre-V5 all-zeros row visible immediately (`still_without_org = 0`).
   - Authz and SSE isolation: `403` for user tokens on admin routes and `POST /email/send`; `403` for cross-org service `POST /in-app`, `POST /email/send`, and `GET /stream`; `0` cross-org rows on service list; live SSE delivered only matching-org events; `404` on missing `DELETE /admin/email-config/{id}`.
   - Live Kafka cutover (Java stopped, Go `BYZ_KAFKA_ENABLED=true`, group `notifications`): cross-runtime dedup skipped Java-processed `user.registered` event; fresh `user.password_reset_requested` sent Swell-branded email via SendGrid (Java-encrypted key); fresh `notification.intent` inserted `in_app` row and sent email via MailerSend (Go-encrypted key).
   - `go vet ./...` and `go test -race -p 1 -count=1 ./...` passed across all 8 packages.

2. **Zero-mock real `byz-iam` JWT E2E verification** (plus clean startup against live `https://iam.byzantineapp.dev/.well-known/jwks.json`, `kid: byz-iam-1`):
   - **Operator (`byz-admin`):** `grant_type: "password"`, `client_id: "byz-admin"`, `aud: ["byz-api"]` -> `GET`/`POST /api/v1/admin/email-config`, `GET /api/v1/admin/db/tables`, `GET /api/v1/admin/logs` all `200`.
   - **User (`orgA`):** `grant_type: "password"`, `client_id: "local-test-ios"`, `organization_id: orgA` -> `GET /api/v1/notifications` `200`, `POST /in-app` own org `201` / `orgB` `403`, admin routes `403`, `POST /email/send` `403`, `GET /stream` `200` with live `REAL_IAM_SSE` push.
   - **Service (`swell-api`, `orgA`):** `grant_type: "client_credentials"`, `sub: "swell-api"`, `client_id: null` -> `POST /in-app` own org `201`, `GET /notifications` (`X-Recipient-Id`) `200` (2 `orgA` rows), `GET /stream` `403`, `/admin/email-config` `403`, `POST /email/send` `orgB` `403` / `orgA` passed authz and reached real `api.sendgrid.com` (`401` on dummy key).
   - **Service (`other-svc`, `orgB`):** `grant_type: "client_credentials"` -> `GET /notifications` (`X-Recipient-Id: userA`) `200` (`totalElements: 0`), `POST /in-app` (`orgA`) `403`.
   - **Subject token (`orgA`):** `grant_type: "subject"`, `client_id: "swell-api"` -> `GET /notifications` `200` (2 `orgA` rows), `/admin/email-config` and `POST /email/send` `403`.

## Migration Plan

### Stage 1 — Shadow Port on Linode (`127.0.0.1:8091`, zero user impact)

1. Build and copy `/opt/services/notifications/byz-notifications` and `start.sh` (keep Java `app.jar` untouched on `:8081`).
2. Start Go temporarily on `127.0.0.1:8091` with Kafka disabled, reusing the live `byz-notifications.env`:
   ```sh
   BIND=127.0.0.1 PORT=8091 BYZ_KAFKA_ENABLED=false /opt/services/notifications/start.sh
   ```
3. Confirm logs show `baselined flyway migrations` (`"count":6`) and zero DDL errors.
4. Smoke-test against `http://127.0.0.1:8091`:
   - `GET /actuator/health`, `/readyz`, `/metrics` -> `200`.
   - Real operator JWT on `GET /api/v1/admin/email-config` -> `200` with masked `keyHint` (proves live prod decryption).
   - Real user JWT on `GET /api/v1/notifications` -> `200` and `GET /api/v1/admin/email-config` -> `403`.
   - Real service JWT on `GET /api/v1/notifications/stream` -> `403`.
5. Stop the `:8091` shadow process.

### Stage 2 — Pre-V5 Org Backfill (`BYZ-71`)

Inbox reads now filter on `organization_id`. Backfill rows created before V5 (all-zeros org) so users keep seeing them:

1. Back up the table:
   ```sh
   pg_dump -t notifications.notifications "$DB_URL" > notifications-before-backfill.sql
   ```
2. Run `scripts/backfill-org.sql` interactively in `psql` (use `-v iam_same_db=1` if `iam` is in the same DB, or export `iam.users` to CSV and use `-v iam_csv=iam-user-org.csv`).
3. Review `rows_without_org` and `still_without_org`, then type `COMMIT;` (or `ROLLBACK;`).
4. Close `BYZ-71` and `BYZ-63` on the `byz` board.

### Stage 3 — Direct Cutover on `:8081`

1. Stop the Java supervisor program so port `8081` and Kafka consumer group `notifications` are released cleanly:
   ```sh
   sudo supervisorctl stop notifications
   ```
2. Switch supervisor `command=` to Go `start.sh` (`BYZ_KAFKA_ENABLED=true`, `PORT=8081`), then reload:
   ```sh
   sudo supervisorctl reread
   sudo supervisorctl update notifications
   sudo supervisorctl status notifications
   ```
3. Verify live behind nginx:
   ```sh
   curl -sf http://127.0.0.1:8081/actuator/health
   curl -sf http://127.0.0.1:8081/readyz
   curl -sf http://127.0.0.1:8081/metrics | head -n 5
   ```
   - Real browser bell (`swell-front` / `swell-admin`): single `Access-Control-Allow-Origin` header (no duplicate nginx CORS), `OPTIONS` preflight with `Authorization` returns `204`, SSE stream stays open and receives `:ping` + live `new_notification`.
   - Send 1 real smoke-test email via `POST /api/v1/email/send` (SendGrid/MailerSend).
   - Monitor logs and `notifications_consumer_records_total`, `notifications_consumer_record_attempts`, `notifications_consumer_lag` for 5-10 minutes.

## Rollback

Because the Go binary does **not** drop, rename, or alter any existing table or column (it only creates `notifications.schema_migrations` as a baseline table):

1. `sudo supervisorctl stop notifications`
2. Restore the supervisor `command=` back to Java `start.sh` / `app.jar`.
3. `sudo supervisorctl reread && sudo supervisorctl update notifications`
4. Verify `curl -sf http://127.0.0.1:8081/actuator/health`.
