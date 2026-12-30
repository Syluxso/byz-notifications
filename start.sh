#!/bin/bash
# Supervisor runs this. Secrets live in byz-notifications.env next to the binary
# (root:root 600), never in the repo or in supervisor's config:
#   DB_URL=postgres://db:...@127.0.0.1:5432/notifications?sslmode=disable
#   ENCRYPTION_KEY=<base64-encoded AES key shared with Java service>
set -euo pipefail

ENV_FILE="${ENV_FILE:-/opt/services/notifications/byz-notifications.env}"
if [ -f "$ENV_FILE" ]; then
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
fi

export PORT="${PORT:-8081}"
export BIND="${BIND:-127.0.0.1}"
export IAM_JWKS_URL="${IAM_JWKS_URL:-https://iam.byzantineapp.dev/.well-known/jwks.json}"
export KAFKA_BOOTSTRAP="${KAFKA_BOOTSTRAP:-127.0.0.1:9092}"
export KAFKA_CONSUMER_GROUP="${KAFKA_CONSUMER_GROUP:-notifications}"
export BYZ_KAFKA_ENABLED="${BYZ_KAFKA_ENABLED:-true}"
# Optional: IAM organization UUID granted platform-wide admin access across orgs.
export BYZ_ADMIN_ORGANIZATION_ID="${BYZ_ADMIN_ORGANIZATION_ID:-}"

exec /opt/services/notifications/byz-notifications
