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

*(Java `jdbc:postgresql://...` URLs with `DB_USER` / `DB_PASS` are also accepted directly.)*

## Cutover Checklist

1. Build and copy `/opt/services/notifications/byz-notifications` and `start.sh` (keep Java `app.jar` on disk for fast rollback).
2. Stop the Java supervisor program so port `8081` and Kafka consumer group `notifications` are released cleanly.
3. Start the Go supervisor program:
   ```sh
   sudo supervisorctl reread
   sudo supervisorctl update notifications
   sudo supervisorctl status notifications
   ```
4. Backfill the org onto notifications created before V5, or their users stop seeing them (inbox reads filter by org). Follow the header of `scripts/backfill-org.sql`; it waits for you to type `COMMIT;`.
5. Verify logs show `baselined flyway migrations` (`count=6`) on the first start against a Flyway-managed DB, and zero DDL errors.
6. Smoke test:
   ```sh
   curl -sf http://127.0.0.1:8081/actuator/health
   curl -sf http://127.0.0.1:8081/readyz
   curl -sf http://127.0.0.1:8081/metrics | head -n 5
   ```
7. Verify a live browser notification bell connects to `/api/v1/notifications/stream`, receives `:ping`, and receives real-time events on `POST /api/v1/notifications/in-app`.
8. Verify `GET /api/v1/admin/email-config` (with an operator token: a byz-admin console login) lists existing org configs with masked `keyHint` (no decryption errors).

## Rollback

Because the Go binary does **not** drop, rename, or alter any existing table or column (it only creates `notifications.schema_migrations` as a baseline table):

1. `sudo supervisorctl stop notifications`
2. Restore the supervisor `command=` back to Java `start.sh` / `app.jar`.
3. `sudo supervisorctl reread && sudo supervisorctl update notifications`
4. Verify `curl -sf http://127.0.0.1:8081/actuator/health`.
