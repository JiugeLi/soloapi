#!/usr/bin/env sh
set -eu

BACKUP_DIR="${BACKUP_DIR:-./backups}"
mkdir -p "$BACKUP_DIR"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT_FILE="$BACKUP_DIR/soloapi-${STAMP}.dump"

if [ -n "${DATABASE_URL:-}" ]; then
  pg_dump --format=custom --no-owner --file="$OUT_FILE" "$DATABASE_URL"
else
  docker compose -f deploy/docker-compose.yml exec -T postgres \
    pg_dump --format=custom --no-owner -U "${POSTGRES_USER:-soloapi}" "${POSTGRES_DB:-soloapi}" > "$OUT_FILE"
fi

echo "Backup written to $OUT_FILE"
