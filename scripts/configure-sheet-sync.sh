#!/usr/bin/env bash
# Configure Google Sheets → PostgreSQL synchronization on the VPS.
#
# Reads the Sheet + Google service-account settings from the local storefront
# env (auto-discovered: --env-file, SHEET_ENV_FILE, ../fastcatalog/.env,
# ../fast-catalog/.env, ./.env), builds the service-account JSON locally,
# uploads it once over SSH, updates /etc/fastcatalog/env, restarts
# fastcatalogd and triggers a sheet.import job through the API.
#
# Secrets never reach the repository or the logs; only the service-account JSON
# is copied to /etc/fastcatalog/google-service-account.json (0640 root:fastcatalog).
#
# Usage:
#   VPS_HOST=104.207.82.39 VPS_PORT=2222 VPS_USER=user \
#     FC_OWNER_EMAIL=owner@example.com ./scripts/configure-sheet-sync.sh
#
# Options:
#   --env-file <path>      Env file with SHEET_ID + GOOGLE_SERVICE_ACCOUNT_* (or FC_*)
#   --host <host>          VPS host (default: $VPS_HOST)
#   --port <port>          SSH port (default: $VPS_PORT or 22)
#   --user <user>          SSH user (default: $VPS_USER)
#   --identity <path>      SSH private key file (default: $SSH_KEY)
#   --api-url <url>        Public API URL for login/job trigger (default:
#                          https://api-fastcatalog.sonderbox.cloud)
#   --owner-email <email>  Owner login for triggering the import (default: $FC_OWNER_EMAIL)
#   --skip-trigger         Configure the VPS only; do not enqueue sheet.import
#   --validate-only        Parse + validate local settings; change nothing
#   -h, --help             Show this help
#
# Password: FC_OWNER_PASSWORD env var or an interactive hidden prompt.

set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
TOOLS_DIR="${REPO_DIR}/tools"

ENV_FILE_FLAG=""
VPS_HOST="${VPS_HOST:-}"
VPS_PORT="${VPS_PORT:-22}"
VPS_USER="${VPS_USER:-}"
SSH_KEY="${SSH_KEY:-}"
API_URL="${FC_PUBLIC_API_URL:-https://api-fastcatalog.sonderbox.cloud}"
OWNER_EMAIL="${FC_OWNER_EMAIL:-}"
OWNER_PASSWORD="${FC_OWNER_PASSWORD:-}"
SKIP_TRIGGER=0
VALIDATE_ONLY=0

TMP_DIR=""
CONTROL_DIR=""
CONTROL_PATH=""
TARGET=""
SSH_OPTS=()

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

cleanup() {
  local rc=$?
  if [[ -n "$CONTROL_PATH" && -S "$CONTROL_PATH" && -n "$TARGET" ]]; then
    ssh "${SSH_OPTS[@]}" -O exit "$TARGET" >/dev/null 2>&1 || true
  fi
  if [[ -n "$CONTROL_DIR" ]]; then rm -rf "$CONTROL_DIR"; fi
  if [[ -n "$TMP_DIR" ]]; then rm -rf "$TMP_DIR"; fi
  exit "$rc"
}
trap cleanup EXIT

usage() {
  awk 'NR > 1 { if ($0 !~ /^#/) exit; sub(/^# ?/, ""); print }' "${BASH_SOURCE[0]}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file)      ENV_FILE_FLAG="${2:-}"; shift 2 ;;
    --host)          VPS_HOST="${2:-}"; shift 2 ;;
    --port)          VPS_PORT="${2:-}"; shift 2 ;;
    --user)          VPS_USER="${2:-}"; shift 2 ;;
    --identity)      SSH_KEY="${2:-}"; shift 2 ;;
    --api-url)       API_URL="${2:-}"; shift 2 ;;
    --owner-email)   OWNER_EMAIL="${2:-}"; shift 2 ;;
    --skip-trigger)  SKIP_TRIGGER=1; shift ;;
    --validate-only) VALIDATE_ONLY=1; shift ;;
    -h|--help)       usage; exit 0 ;;
    *)               die "unknown option: $1 (try --help)" ;;
  esac
done

API_URL="${API_URL%/}"
command -v node >/dev/null 2>&1 || die "node is required to read the local env file"
command -v curl >/dev/null 2>&1 || die "curl is required"
command -v ssh >/dev/null 2>&1 || die "ssh is required"

read -r -d '' NODE_SCRIPT <<'NODE' || true
const fs = require('node:fs');
const path = require('node:path');
const util = require('node:util');

function parseEnvText(text) {
  if (typeof util.parseEnv === 'function') return util.parseEnv(text);
  const out = {};
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith('#')) continue;
    const idx = line.indexOf('=');
    if (idx === -1) continue;
    let key = line.slice(0, idx).trim();
    if (key.startsWith('export ')) key = key.slice(7).trim();
    let value = line.slice(idx + 1).trim();
    if (
      (value.startsWith('"') && value.endsWith('"')) ||
      (value.startsWith("'") && value.endsWith("'"))
    ) {
      const quote = value[0];
      value = value.slice(1, -1);
      if (quote === '"') {
        value = value
          .replace(/\\n/g, '\n')
          .replace(/\\r/g, '\r')
          .replace(/\\"/g, '"')
          .replace(/\\\\/g, '\\');
      }
    }
    out[key] = value;
  }
  return out;
}

function pickEnvFile() {
  const repo = process.env.REPO_DIR;
  const explicit = process.env.ENV_FILE_FLAG || '';
  const candidates = [];
  if (explicit) candidates.push(explicit);
  if (process.env.SHEET_ENV_FILE) candidates.push(process.env.SHEET_ENV_FILE);
  candidates.push(
    path.resolve(repo, '../fastcatalog/.env'),
    path.resolve(repo, '../fast-catalog/.env'),
    path.resolve(repo, '.env'),
    path.resolve(repo, 'tools/.env'),
  );
  const tried = [];
  for (const file of candidates) {
    if (!file) continue;
    if (!fs.existsSync(file)) {
      if (explicit && file === explicit) throw new Error(`--env-file not found: ${file}`);
      tried.push(file);
      continue;
    }
    const env = parseEnvText(fs.readFileSync(file, 'utf8'));
    const hasSheet = Boolean((env.SHEET_ID || env.FC_SHEET_ID)?.trim());
    const hasCreds = Boolean(
      (env.GOOGLE_SERVICE_ACCOUNT_EMAIL && env.GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY) ||
        env.GOOGLE_SERVICE_ACCOUNT_KEY ||
        env.FC_GOOGLE_CREDENTIALS_FILE,
    );
    if (hasSheet && hasCreds) return { file, env };
    tried.push(file);
    if (explicit && file === explicit) {
      throw new Error(
        `--env-file ${file} is missing SHEET_ID/FC_SHEET_ID or Google service-account credentials`,
      );
    }
  }
  throw new Error(
    `no env file with Sheet credentials found. Tried:\n  ${tried.join('\n  ')}\n` +
      'Pass --env-file <path> (needs SHEET_ID + GOOGLE_SERVICE_ACCOUNT_EMAIL/PRIVATE_KEY or FC_GOOGLE_CREDENTIALS_FILE)',
  );
}

function buildServiceAccount(env, envFile) {
  const normalizeKey = (value) => String(value).replace(/\\n/g, '\n').trim() + '\n';
  if (env.GOOGLE_SERVICE_ACCOUNT_EMAIL && env.GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY) {
    const privateKey = normalizeKey(env.GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY);
    if (!privateKey.includes('BEGIN PRIVATE KEY')) {
      throw new Error('GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY does not look like a PEM private key');
    }
    return {
      type: 'service_account',
      client_email: env.GOOGLE_SERVICE_ACCOUNT_EMAIL.trim(),
      private_key: privateKey,
      token_uri: 'https://oauth2.googleapis.com/token',
    };
  }
  if (env.GOOGLE_SERVICE_ACCOUNT_KEY) {
    const raw = env.GOOGLE_SERVICE_ACCOUNT_KEY.trim();
    const text = raw.startsWith('{') ? raw : Buffer.from(raw, 'base64').toString('utf8');
    const parsed = JSON.parse(text);
    if (!parsed.client_email || !parsed.private_key) {
      throw new Error('GOOGLE_SERVICE_ACCOUNT_KEY does not contain client_email/private_key');
    }
    return { ...parsed, private_key: normalizeKey(parsed.private_key) };
  }
  if (env.FC_GOOGLE_CREDENTIALS_FILE) {
    const candidate = path.isAbsolute(env.FC_GOOGLE_CREDENTIALS_FILE)
      ? env.FC_GOOGLE_CREDENTIALS_FILE
      : path.resolve(path.dirname(envFile), env.FC_GOOGLE_CREDENTIALS_FILE);
    if (!fs.existsSync(candidate)) {
      throw new Error(`FC_GOOGLE_CREDENTIALS_FILE not found: ${candidate}`);
    }
    const parsed = JSON.parse(fs.readFileSync(candidate, 'utf8'));
    if (!parsed.client_email || !parsed.private_key) {
      throw new Error('FC_GOOGLE_CREDENTIALS_FILE is not a service-account JSON');
    }
    return { ...parsed, private_key: normalizeKey(parsed.private_key) };
  }
  throw new Error('missing Google service-account credentials in the env file');
}

try {
  const { file, env } = pickEnvFile();
  const sheetId = String(env.SHEET_ID || env.FC_SHEET_ID || '').trim();
  if (!/^[A-Za-z0-9_-]{10,}$/.test(sheetId)) {
    throw new Error('SHEET_ID/FC_SHEET_ID is missing or malformed');
  }
  const sheetRange = String(
    env.SHEET_RANGE || env.FC_SHEET_RANGE || 'Inventario!A1:N2000',
  ).trim();
  if (!sheetRange || /[\r\n"`$\\]/.test(sheetRange)) {
    throw new Error('SHEET_RANGE contains unsupported characters');
  }
  const serviceAccount = buildServiceAccount(env, file);

  const out = process.env.TMP_DIR;
  fs.writeFileSync(
    path.join(out, 'service-account.json'),
    JSON.stringify(serviceAccount, null, 2) + '\n',
    { mode: 0o600 },
  );
  fs.writeFileSync(path.join(out, 'sheet-id'), sheetId, { mode: 0o600 });
  fs.writeFileSync(path.join(out, 'sheet-range'), sheetRange, { mode: 0o600 });
  fs.writeFileSync(path.join(out, 'source-env-file'), file, { mode: 0o600 });
  process.stdout.write('ok\n');
} catch (error) {
  process.stderr.write(`error: ${error.message}\n`);
  process.exit(1);
}
NODE

TMP_DIR="$(mktemp -d /tmp/fc-sheet-sync.XXXXXX)"
chmod 700 "$TMP_DIR"
log "Reading Sheet settings from local env"
if ! ENV_FILE_FLAG="$ENV_FILE_FLAG" REPO_DIR="$REPO_DIR" TMP_DIR="$TMP_DIR" \
  node -e "$NODE_SCRIPT" >/dev/null; then
  die "cannot prepare Sheet sync configuration (see error above)"
fi
ENV_FILE_USED="$(cat "$TMP_DIR/source-env-file")"
SHEET_ID="$(cat "$TMP_DIR/sheet-id")"
SHEET_RANGE="$(cat "$TMP_DIR/sheet-range")"
log "Using settings from ${ENV_FILE_USED} (Sheet ID and range validated)"

if [[ "$VALIDATE_ONLY" -eq 1 ]]; then
  log "Local configuration is valid; nothing changed"
  exit 0
fi

# --- deploy configuration to the VPS ---------------------------------------

[[ -n "$VPS_HOST" ]] || die "set VPS_HOST/--host (or use --validate-only)"
[[ -n "$VPS_USER" ]] || die "set VPS_USER/--user (or use --validate-only)"
[[ "$VPS_PORT" =~ ^[0-9]+$ ]] || die "invalid SSH port: ${VPS_PORT}"

SSH_OPTS=(-p "$VPS_PORT" -o ConnectTimeout=15)
if [[ -n "$SSH_KEY" ]]; then
  [[ -r "$SSH_KEY" ]] || die "SSH key not readable: ${SSH_KEY}"
  SSH_OPTS+=(-i "$SSH_KEY")
fi
TARGET="${VPS_USER}@${VPS_HOST}"
CONTROL_DIR="$(mktemp -d /tmp/fc-sheet-ssh.XXXXXX)"
CONTROL_PATH="${CONTROL_DIR}/control"
SSH_OPTS+=(-o ControlMaster=auto -o "ControlPath=${CONTROL_PATH}" -o ControlPersist=10m)

log "Uploading service-account JSON to ${TARGET}:/tmp/fc-google-sa.json"
ssh "${SSH_OPTS[@]}" "$TARGET" \
  'umask 077; rm -f /tmp/fc-google-sa.json; cat > /tmp/fc-google-sa.json' \
  < "$TMP_DIR/service-account.json"

log "Uploading remote configuration script"
ssh "${SSH_OPTS[@]}" "$TARGET" \
  'cat > /tmp/fc-sheet-setup.sh && chmod 700 /tmp/fc-sheet-setup.sh' <<'REMOTE'
set -euo pipefail

SHEET_ID="$1"
SHEET_RANGE="$2"
ENV_FILE=/etc/fastcatalog/env
SA_SRC=/tmp/fc-google-sa.json
SA_DST=/etc/fastcatalog/google-service-account.json

[[ -f "$ENV_FILE" ]] || { echo "missing ${ENV_FILE} on the VPS" >&2; exit 1; }
[[ -s "$SA_SRC" ]] || { echo "missing uploaded service-account JSON" >&2; exit 1; }
trap 'rm -f "$SA_SRC"' EXIT

changed=0
install -d -m 0750 -o root -g fastcatalog /etc/fastcatalog
if [[ ! -f "$SA_DST" ]] || ! cmp -s "$SA_SRC" "$SA_DST"; then
  install -o root -g fastcatalog -m 0640 "$SA_SRC" "$SA_DST"
  echo "==> installed ${SA_DST}"
  changed=1
fi

set_env() {
  local key="$1" value="$2"
  local line="${key}=\"${value}\""
  local current
  current="$(grep -E "^${key}=" "$ENV_FILE" | tail -n 1 | cut -d= -f2- || true)"
  if [[ -z "$current" ]]; then
    printf '%s\n' "$line" >> "$ENV_FILE"
    echo "==> added ${key}"
    changed=1
  elif [[ "$current" != "${value}" && "$current" != "\"${value}\"" ]]; then
    KEY="$key" LINE="$line" awk '
      index($0, ENVIRON["KEY"] "=") == 1 { print ENVIRON["LINE"]; next }
      { print }
    ' "$ENV_FILE" > "${ENV_FILE}.tmp"
    mv "${ENV_FILE}.tmp" "$ENV_FILE"
    chmod 0600 "$ENV_FILE"
    echo "==> updated ${key}"
    changed=1
  fi
}

set_env FC_SHEET_ID "$SHEET_ID"
set_env FC_SHEET_RANGE "$SHEET_RANGE"
set_env FC_GOOGLE_CREDENTIALS_FILE "$SA_DST"
if ! grep -qE '^FC_SHEET_WRITE_ENABLED=' "$ENV_FILE"; then
  printf 'FC_SHEET_WRITE_ENABLED=false\n' >> "$ENV_FILE"
  echo "==> added FC_SHEET_WRITE_ENABLED"
  changed=1
fi

if [[ "$changed" -eq 1 ]]; then
  echo "==> restarting fastcatalogd"
  systemctl restart fastcatalogd
else
  echo "==> Sheet sync configuration already up to date"
fi

HTTP_ADDR="$(grep -E '^FC_HTTP_ADDR=' "$ENV_FILE" | tail -n 1 | cut -d= -f2- | tr -d '"' || true)"
HTTP_ADDR="${HTTP_ADDR:-127.0.0.1:8080}"
healthy=0
for _ in {1..20}; do
  if curl -fsS --max-time 3 "http://${HTTP_ADDR}/healthz" >/dev/null 2>&1 \
     && curl -fsS --max-time 3 "http://${HTTP_ADDR}/readyz" >/dev/null 2>&1; then
    healthy=1
    break
  fi
  sleep 0.5
done
if [[ "$healthy" -ne 1 ]]; then
  journalctl -u fastcatalogd -n 40 --no-pager >&2 || true
  echo "fastcatalogd failed its health check after applying Sheet sync config" >&2
  exit 1
fi
echo "==> Sheet sync configured and fastcatalogd is healthy"
REMOTE

log "Applying Sheet sync configuration (may ask for sudo password)"
if ! ssh -t "${SSH_OPTS[@]}" "$TARGET" \
  "sudo bash /tmp/fc-sheet-setup.sh $(printf '%q' "$SHEET_ID") $(printf '%q' "$SHEET_RANGE"); rc=\$?; rm -f /tmp/fc-sheet-setup.sh /tmp/fc-google-sa.json; exit \$rc"; then
  die "remote Sheet sync configuration failed"
fi

if [[ "$SKIP_TRIGGER" -eq 1 ]]; then
  log "Sheet sync configured (trigger skipped)"
  exit 0
fi

# --- trigger a sheet.import job through the API ----------------------------

if [[ -z "$OWNER_EMAIL" ]]; then
  if [[ ! -t 0 ]]; then die "set FC_OWNER_EMAIL/--owner-email (or pass --skip-trigger)"; fi
  read -rp "Owner email: " OWNER_EMAIL
fi
if [[ -z "$OWNER_PASSWORD" ]]; then
  if [[ ! -t 0 ]]; then die "set FC_OWNER_PASSWORD to trigger the import non-interactively (or pass --skip-trigger)"; fi
  read -rsp "Owner password: " OWNER_PASSWORD
  echo
fi

export FC_OWNER_EMAIL="$OWNER_EMAIL" FC_OWNER_PASSWORD="$OWNER_PASSWORD"
node -e 'process.stdout.write(JSON.stringify({email:process.env.FC_OWNER_EMAIL,password:process.env.FC_OWNER_PASSWORD}))' \
  > "$TMP_DIR/login.json"
unset FC_OWNER_EMAIL FC_OWNER_PASSWORD OWNER_PASSWORD
chmod 600 "$TMP_DIR/login.json"
COOKIE_JAR="$TMP_DIR/cookies.txt"

log "Logging in to ${API_URL}"
login_code="$(curl -sS -o "$TMP_DIR/login.out" -w '%{http_code}' -c "$COOKIE_JAR" \
  -X POST "${API_URL}/v1/auth/login" -H 'Content-Type: application/json' \
  --data-binary @"$TMP_DIR/login.json" || true)"
rm -f "$TMP_DIR/login.json"
if [[ "$login_code" != "200" && "$login_code" != "201" ]]; then
  printf '%s\n' "$(head -c 300 "$TMP_DIR/login.out" 2>/dev/null || true)" >&2
  die "API login failed (HTTP ${login_code})"
fi
chmod 600 "$COOKIE_JAR" 2>/dev/null || true

log "Checking for an existing active sheet.import job"
curl -sS -b "$COOKIE_JAR" "${API_URL}/v1/jobs?type=sheet.import&limit=20" \
  -o "$TMP_DIR/jobs.json"
JOB_ID="$(node -e '
const fs = require("node:fs");
const data = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
const active = (data.items || []).find((j) => j.status === "queued" || j.status === "running");
if (active) process.stdout.write(active.id);
' "$TMP_DIR/jobs.json")"

if [[ -n "$JOB_ID" ]]; then
  log "Reusing active sheet.import job ${JOB_ID}"
else
  IDEMPOTENCY_KEY="$(node -e 'process.stdout.write(require("node:crypto").randomUUID())')"
  log "Enqueuing sheet.import job (Idempotency-Key ${IDEMPOTENCY_KEY})"
  enqueue_code="$(curl -sS -o "$TMP_DIR/enqueue.json" -w '%{http_code}' -b "$COOKIE_JAR" \
    -X POST "${API_URL}/v1/jobs" -H 'Content-Type: application/json' \
    -H "Idempotency-Key: ${IDEMPOTENCY_KEY}" \
    --data-binary '{"type":"sheet.import","payload":{}}' || true)"
  if [[ "$enqueue_code" != "201" && "$enqueue_code" != "200" ]]; then
    printf '%s\n' "$(head -c 300 "$TMP_DIR/enqueue.json" 2>/dev/null || true)" >&2
    die "enqueuing sheet.import failed (HTTP ${enqueue_code})"
  fi
  JOB_ID="$(node -e '
const fs = require("node:fs");
const data = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
if (!data.id) process.exit(1);
process.stdout.write(data.id);
' "$TMP_DIR/enqueue.json")" || die "enqueue response has no job id"
fi

log "Waiting for sheet.import job ${JOB_ID}"
last_status=""
job_status=""
for _ in $(seq 1 90); do
  curl -sS -b "$COOKIE_JAR" "${API_URL}/v1/jobs/${JOB_ID}" -o "$TMP_DIR/job.json"
  read -r job_status job_error < <(node -e '
const fs = require("node:fs");
const job = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
process.stdout.write(`${job.status ?? ""} ${(job.last_error ?? "").replace(/\s+/g, " ").slice(0, 200)}\n`);
' "$TMP_DIR/job.json") || true
  if [[ "$job_status" != "$last_status" ]]; then
    log "job status: ${job_status}"
    last_status="$job_status"
  fi
  [[ "$job_status" == "done" || "$job_status" == "dead" ]] && break
  sleep 2
done

if [[ "$job_status" != "done" ]]; then
  if [[ "$job_status" == "dead" ]]; then
    die "sheet.import job failed: ${job_error:-unknown error}"
  fi
  die "sheet.import job still ${job_status:-unknown} after 180s (job ${JOB_ID}); check GET /v1/jobs/${JOB_ID}"
fi

log "Import result"
node -e '
const fs = require("node:fs");
const job = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
const result = job.result ?? {};
console.log(JSON.stringify(result, null, 2));
if (result.breaker_tripped || result.error) process.exit(1);
' "$TMP_DIR/job.json" || die "sheet.import finished but reported a circuit-breaker or error"

log "Recent sync runs"
curl -sS -b "$COOKIE_JAR" "${API_URL}/v1/sync/status" -o "$TMP_DIR/sync-status.json"
node -e '
const fs = require("node:fs");
const data = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
const latest = (data.runs || [])[0];
console.log(JSON.stringify({ latest_run: latest ?? null, stock_drift: data.stock_drift ?? 0 }, null, 2));
' "$TMP_DIR/sync-status.json" || true

log "Sheet sync is configured and triggered. Future runs follow the scheduler (Mon-Fri 08,11,14,17,20 America/Caracas)."
printf '  curl -s %s/v1/public/version\n' "$API_URL"
