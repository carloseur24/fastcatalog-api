#!/usr/bin/env bash
# Weekly restore drill: restore the newest dump into a scratch database and run
# the migrator's verification against the snapshot.
#
#   FC_DATABASE_URL=... FC_SCRATCH_URL=... FC_SNAPSHOT=/var/lib/fastcatalog/snapshot \
#     /opt/fastcatalog/deploy/restore-drill.sh
set -euo pipefail

: "${FC_DATABASE_URL:?FC_DATABASE_URL is required}"
: "${FC_SCRATCH_URL:?FC_SCRATCH_URL is required}"
: "${FC_SNAPSHOT:?FC_SNAPSHOT is required}"

DIR="${FC_BACKUP_DIR:-/var/lib/fastcatalog/backups}"
LATEST="$(find "$DIR" -name 'fastcatalog-*.dump' -printf '%T@ %p\n' | sort -nr | head -1 | cut -d' ' -f2-)"

if [ -z "$LATEST" ]; then
  echo "no dump found in $DIR" >&2
  exit 1
fi

echo "restoring $LATEST into the scratch database"
pg_restore --dbname "$FC_SCRATCH_URL" --clean --if-exists --no-owner --no-privileges "$LATEST"

/opt/fastcatalog/bin/fastcatalog-migrate verify \
  --dsn "$FC_SCRATCH_URL" --snapshot "$FC_SNAPSHOT" --tenant fenixsoft

echo "restore drill ok"
