#!/usr/bin/env bash
# One-off Firestore → PostgreSQL import for Fast Catalog.
#
# Step 1 (local): reads production Firestore with the FIRESTORE_* service
#                 account and writes an NDJSON snapshot.
# Step 2 (VPS):   ships the snapshot and runs inspect → apply → verify through
#                 fastcatalog-migrate.
#
# Firebase is only touched here. The API runtime has no Firebase dependency and
# never reads Firestore after the import; the snapshot is the only input the
# migrator sees.
#
# Usage:
#   ./scripts/import-firestore.sh --local-only
#   VPS_HOST=104.207.82.39 VPS_PORT=2222 VPS_USER=user \
#     ./scripts/import-firestore.sh
#
# Credentials for the snapshot come from the process environment
# (FIRESTORE_PROJECT_ID, FIRESTORE_CLIENT_EMAIL, FIRESTORE_PRIVATE_KEY) or
# from an env file: --env-file, FIRESTORE_ENV_FILE, tools/.env, ./.env, or the
# sibling storefront ../fastcatalog/.env (first match with all three vars).
# Files are never copied to the VPS and secrets are never printed.
#
# Options:
#   --local-only          Generate + validate the snapshot locally; do not deploy
#   --skip-snapshot       Reuse an existing snapshot directory (no Firestore reads)
#   --resume              Resume an interrupted snapshot (requires existing dir)
#   --snapshot-dir <dir>  Snapshot directory (default: /tmp/opencode/fc-prod-snapshot)
#   --env-file <path>     Env file holding FIRESTORE_* (see search order above)
#   --host <host>         VPS host (default: $VPS_HOST)
#   --port <port>         SSH port (default: $VPS_PORT or 22)
#   --user <user>         SSH user (default: $VPS_USER)
#   --identity <path>     SSH private key file (default: $SSH_KEY)
#   -h, --help            Show this help

set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
TOOLS_DIR="${REPO_DIR}/tools"

OUT="/tmp/opencode/fc-prod-snapshot"
LOCAL_ONLY=0
SKIP_SNAPSHOT=0
RESUME=0
VPS_HOST="${VPS_HOST:-}"
VPS_PORT="${VPS_PORT:-22}"
VPS_USER="${VPS_USER:-}"
SSH_KEY="${SSH_KEY:-}"
ENV_FILE_FLAG=""

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
  awk 'NR > 1 { if ($0 !~ /^#/) exit; sub(/^# ?/, ""); print }' "${BASH_SOURCE[0]}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --local-only)     LOCAL_ONLY=1; shift ;;
    --skip-snapshot)  SKIP_SNAPSHOT=1; shift ;;
    --resume)         RESUME=1; shift ;;
    --snapshot-dir)   OUT="${2:-}"; shift 2 ;;
    --env-file)       ENV_FILE_FLAG="${2:-}"; shift 2 ;;
    --host)           VPS_HOST="${2:-}"; shift 2 ;;
    --port)           VPS_PORT="${2:-}"; shift 2 ;;
    --user)           VPS_USER="${2:-}"; shift 2 ;;
    --identity)       SSH_KEY="${2:-}"; shift 2 ;;
    -h|--help)        usage; exit 0 ;;
    *)                die "unknown option: $1 (try --help)" ;;
  esac
done

[[ -n "$OUT" && "$OUT" != "/" ]] || die "invalid snapshot directory: ${OUT}"

# --- Step 1: snapshot (local) ----------------------------------------------

if [[ "$SKIP_SNAPSHOT" -eq 1 ]]; then
  log "Skipping snapshot generation; reusing ${OUT}"
else
  [[ -f "${TOOLS_DIR}/firestore-snapshot.ts" ]] || die "missing ${TOOLS_DIR}/firestore-snapshot.ts"

  FIREBASE_VARS=(FIRESTORE_PROJECT_ID FIRESTORE_CLIENT_EMAIL FIRESTORE_PRIVATE_KEY)
  file_has_firebase_vars() {
    local f="$1" var
    [[ -f "$f" ]] || return 1
    for var in "${FIREBASE_VARS[@]}"; do
      grep -qE "^${var}=" "$f" || return 1
    done
    return 0
  }

  ENV_FILE=""
  HAVE_ENV_FILE=0
  env_complete=1
  for var in "${FIREBASE_VARS[@]}"; do
    [[ -n "${!var:-}" ]] || env_complete=0
  done

  if [[ -n "$ENV_FILE_FLAG" ]]; then
    [[ -f "$ENV_FILE_FLAG" ]] || die "--env-file not found: ${ENV_FILE_FLAG}"
    ENV_FILE="$ENV_FILE_FLAG"
    HAVE_ENV_FILE=1
  elif [[ -n "${FIRESTORE_ENV_FILE:-}" ]]; then
    [[ -f "$FIRESTORE_ENV_FILE" ]] || die "FIRESTORE_ENV_FILE not found: ${FIRESTORE_ENV_FILE}"
    ENV_FILE="$FIRESTORE_ENV_FILE"
    HAVE_ENV_FILE=1
  elif [[ "$env_complete" -eq 0 ]]; then
    for candidate in \
      "${TOOLS_DIR}/.env" \
      "${REPO_DIR}/.env" \
      "${REPO_DIR}/../fastcatalog/.env" \
      "${REPO_DIR}/../fast-catalog/.env"; do
      if file_has_firebase_vars "$candidate"; then
        ENV_FILE="$candidate"
        HAVE_ENV_FILE=1
        break
      fi
    done
  fi

  for var in "${FIREBASE_VARS[@]}"; do
    if [[ -z "${!var:-}" ]]; then
      if [[ "$HAVE_ENV_FILE" -eq 1 ]] && grep -qE "^${var}=" "$ENV_FILE"; then
        continue
      fi
      if [[ "$HAVE_ENV_FILE" -eq 1 ]]; then
        die "missing ${var}: not in the environment and not in ${ENV_FILE}"
      fi
      die "missing ${var}: export it, pass --env-file, or put FIRESTORE_* in ${TOOLS_DIR}/.env or ../fastcatalog/.env"
    fi
  done
  if [[ "$HAVE_ENV_FILE" -eq 1 ]]; then
    log "Using Firestore credentials from ${ENV_FILE}"
  fi

  command -v pnpm >/dev/null 2>&1 || die "pnpm is required to run the snapshot tool"
  log "Installing tools dependencies"
  if [[ -f "${TOOLS_DIR}/pnpm-lock.yaml" ]]; then
    (cd "$TOOLS_DIR" && pnpm install --frozen-lockfile)
  else
    (cd "$TOOLS_DIR" && pnpm install)
  fi

  if [[ "$RESUME" -eq 1 ]]; then
    [[ -f "${OUT}/manifest.json" ]] || die "--resume requires an existing snapshot in ${OUT}"
  else
    rm -rf "$OUT"
  fi
  mkdir -p "$(dirname "$OUT")"

  ENV_ARGS=()
  if [[ "$HAVE_ENV_FILE" -eq 1 ]]; then
    ENV_ARGS+=("--env-file=${ENV_FILE}")
  fi
  EXTRA_ARGS=()
  if [[ "$RESUME" -eq 1 ]]; then
    EXTRA_ARGS+=(--resume)
  fi

  log "Reading production Firestore into ${OUT} (read-only)"
  (cd "$TOOLS_DIR" && pnpm exec tsx "${ENV_ARGS[@]}" firestore-snapshot.ts --out "$OUT" "${EXTRA_ARGS[@]}")
fi

# --- Validate the snapshot before touching the VPS -------------------------

MANIFEST="${OUT}/manifest.json"
[[ -f "$MANIFEST" ]] || die "snapshot manifest missing: ${MANIFEST}"

command -v node >/dev/null 2>&1 || die "node is required to validate ${MANIFEST}"
log "Validating snapshot manifest"
MANIFEST_PATH="$MANIFEST" node <<'NODE'
const fs = require('fs');
const manifestPath = process.env.MANIFEST_PATH;
const m = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
const collections = Object.entries(m.collections || {});
let failed = false;
let total = 0;

if (!m.finishedAt) {
  console.error('snapshot is not finished (finishedAt is empty)');
  failed = true;
}
for (const [name, c] of collections) {
  total += c.count || 0;
  if (!c.complete) {
    console.error(`collection incomplete: ${name}`);
    failed = true;
  }
}

console.log(`project: ${m.project || '(unknown)'}`);
console.log(`documents: ${total} across ${collections.length} collections`);
for (const [name, c] of collections.slice().sort((a, b) => a[0].localeCompare(b[0]))) {
  console.log(`  ${name.padEnd(20)} ${String(c.count).padStart(5)}`);
}

const catalog = collections.find(([name]) => name === 'catalog');
if (!catalog || !catalog[1].count) {
  console.error('snapshot has no catalog documents; refusing to import');
  failed = true;
}
if (total === 0) {
  console.error('snapshot is empty; refusing to import');
  failed = true;
}

process.exit(failed ? 1 : 0);
NODE

if [[ "$LOCAL_ONLY" -eq 1 ]]; then
  log "Snapshot ready at ${OUT} (local-only; skipping VPS import)"
  exit 0
fi

# --- Step 2: deploy snapshot and import on the VPS -------------------------

[[ -n "$VPS_HOST" ]] || die "set VPS_HOST/--host or use --local-only"
[[ -n "$VPS_USER" ]] || die "set VPS_USER/--user or use --local-only"
[[ "$VPS_PORT" =~ ^[0-9]+$ ]] || die "invalid SSH port: ${VPS_PORT}"

SSH_OPTS=(-p "$VPS_PORT" -o ConnectTimeout=15)
if [[ -n "$SSH_KEY" ]]; then
  [[ -r "$SSH_KEY" ]] || die "SSH key not readable: ${SSH_KEY}"
  SSH_OPTS+=(-i "$SSH_KEY")
fi
TARGET="${VPS_USER}@${VPS_HOST}"

# Reuse one SSH connection for mkdir, rsync, script upload and the remote run,
# so password auth is asked once instead of four times.
CONTROL_DIR="$(mktemp -d /tmp/fc-import-ssh.XXXXXX)"
CONTROL_PATH="${CONTROL_DIR}/control"
SSH_OPTS+=(-o ControlMaster=auto -o "ControlPath=${CONTROL_PATH}" -o ControlPersist=10m)
cleanup_ssh() {
  if [[ -S "$CONTROL_PATH" ]]; then
    ssh "${SSH_OPTS[@]}" -O exit "$TARGET" >/dev/null 2>&1 || true
  fi
  rm -rf "$CONTROL_DIR"
}
trap cleanup_ssh EXIT

log "Staging snapshot at ${TARGET}:/tmp/fc-prod-snapshot"
ssh "${SSH_OPTS[@]}" "$TARGET" 'rm -rf /tmp/fc-prod-snapshot && mkdir -p /tmp/fc-prod-snapshot'
RSYNC_RSH="ssh -p ${VPS_PORT} -o ControlMaster=auto -o ControlPath=${CONTROL_PATH} -o ControlPersist=10m"
if [[ -n "$SSH_KEY" ]]; then
  RSYNC_RSH+=" -i $(printf '%q' "$SSH_KEY")"
fi
rsync -az --delete -e "$RSYNC_RSH" "${OUT}/" "${TARGET}:/tmp/fc-prod-snapshot/"

log "Uploading remote import script"
ssh "${SSH_OPTS[@]}" "$TARGET" 'cat > /tmp/fc-import.sh && chmod 700 /tmp/fc-import.sh' <<'REMOTE'
set -euo pipefail

[[ -f /etc/fastcatalog/env ]] || { echo "missing /etc/fastcatalog/env on the VPS" >&2; exit 1; }
[[ -x /opt/fastcatalog/bin/fastcatalog-migrate ]] || { echo "missing fastcatalog-migrate on the VPS" >&2; exit 1; }

install -d -o fastcatalog -g fastcatalog /var/lib/fastcatalog/snapshot /var/lib/fastcatalog/backups
rsync -a --delete /tmp/fc-prod-snapshot/ /var/lib/fastcatalog/snapshot/
chown -R fastcatalog:fastcatalog /var/lib/fastcatalog/snapshot
rm -rf /tmp/fc-prod-snapshot

set -a
. /etc/fastcatalog/env
set +a
tenant="${FC_TENANT_SLUG:-fenixsoft}"

stamp="$(date -u +%Y%m%dT%H%M%SZ)"
backup="/var/lib/fastcatalog/backups/pre-import-${stamp}.dump"
backup_tmp="${backup}.tmp"
trap 'rm -f "$backup_tmp"' EXIT
PG_DUMP_BIN=/usr/lib/postgresql/16/bin/pg_dump
if [[ ! -x "$PG_DUMP_BIN" ]]; then
  PG_DUMP_BIN="$(command -v pg_dump || true)"
fi
if [[ -n "$PG_DUMP_BIN" && -x "$PG_DUMP_BIN" ]]; then
  echo "==> Backing up current database to ${backup}"
  "$PG_DUMP_BIN" --dbname "$FC_DATABASE_URL" --format=custom --no-owner --no-privileges --file "$backup_tmp"
  mv "$backup_tmp" "$backup"
  chown fastcatalog:fastcatalog "$backup"
  chmod 600 "$backup"
else
  echo "==> pg_dump not found; skipping pre-import backup" >&2
fi

migrate() {
  runuser -u fastcatalog -- env \
    FC_DATABASE_URL="$FC_DATABASE_URL" \
    FC_TENANT_SLUG="$tenant" \
    /opt/fastcatalog/bin/fastcatalog-migrate "$@" --snapshot /var/lib/fastcatalog/snapshot
}

echo "==> inspect"
migrate inspect
echo "==> apply"
migrate apply
echo "==> verify"
migrate verify
echo "==> import complete (snapshot: /var/lib/fastcatalog/snapshot)"
REMOTE

log "Running inspect → apply → verify on ${TARGET} (may ask for sudo password)"
if ! ssh -t "${SSH_OPTS[@]}" "$TARGET" 'sudo bash /tmp/fc-import.sh; rc=$?; rm -f /tmp/fc-import.sh; exit $rc'; then
  die "remote import failed; see output above. The snapshot stays at /var/lib/fastcatalog/snapshot for re-runs."
fi

log "Import complete. Next check:"
printf '  curl -s https://<your-domain>/v1/public/catalog | head -c 300\n'
