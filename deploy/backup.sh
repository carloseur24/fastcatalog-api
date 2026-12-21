#!/usr/bin/env bash
# Nightly PostgreSQL backup for Fast Catalog.
#
#   /etc/cron.d/fastcatalog-backup:
#   15 3 * * * fastcatalog /opt/fastcatalog/deploy/backup.sh >> /var/log/fastcatalog-backup.log 2>&1
#
# Keeps 14 daily dumps locally and uploads every dump to object storage when
# FC_BACKUP_REMOTE is set (rclone target, e.g. "r2:fastcatalog-backups").
set -euo pipefail

: "${FC_DATABASE_URL:?FC_DATABASE_URL is required}"
DIR="${FC_BACKUP_DIR:-/var/lib/fastcatalog/backups}"
KEEP_DAYS="${FC_BACKUP_KEEP_DAYS:-14}"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
FILE="${DIR}/fastcatalog-${STAMP}.dump"

mkdir -p "$DIR"
umask 077

# Use the PostgreSQL 16 client tools explicitly: the VPS also has older
# PostgreSQL packages installed and bare `pg_dump` may resolve to v14, which
# refuses to dump a v16 server.
PG_BIN_DIR="${FC_PG_BIN_DIR:-/usr/lib/postgresql/16/bin}"
if [ -x "${PG_BIN_DIR}/pg_dump" ]; then PG_DUMP="${PG_BIN_DIR}/pg_dump"; else PG_DUMP=pg_dump; fi
if [ -x "${PG_BIN_DIR}/pg_restore" ]; then PG_RESTORE="${PG_BIN_DIR}/pg_restore"; else PG_RESTORE=pg_restore; fi

TMP="${FILE}.tmp"
trap 'rm -f "$TMP"' EXIT

# Dump to a temp file and only publish it after pg_dump and pg_restore --list
# succeed, so a failed run never leaves a 0-byte .dump behind.
"$PG_DUMP" --dbname "$FC_DATABASE_URL" --format=custom --no-owner --no-privileges --file "$TMP"
"$PG_RESTORE" --list "$TMP" >/dev/null

# Fail loudly if the dump is implausibly small (an empty database is ~20 KB).
SIZE=$(stat -c%s "$TMP")
if [ "$SIZE" -lt 10000 ]; then
  echo "backup looks empty (${SIZE} bytes): $TMP" >&2
  exit 1
fi
mv "$TMP" "$FILE"
trap - EXIT

# Clean up empty artifacts left by earlier failed runs.
find "$DIR" -name 'fastcatalog-*.dump' -size 0 -delete

if [ -n "${FC_BACKUP_REMOTE:-}" ]; then
  rclone copy "$FILE" "$FC_BACKUP_REMOTE"
fi

find "$DIR" -name 'fastcatalog-*.dump' -mtime "+${KEEP_DAYS}" -delete
echo "backup ok: $FILE (${SIZE} bytes)"
