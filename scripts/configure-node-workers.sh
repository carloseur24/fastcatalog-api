#!/usr/bin/env bash
# Deploy the Node worker runtime for images.optimize and google.health on the VPS.
#
# The Go API scheduler already owns these jobs; this script makes them actually
# executable: it bundles the selected storefront worker scripts (adapted for the
# API `--payload` / JSON-output contract), installs Node 24 + minimal npm
# dependencies under /opt/fastcatalog, copies the Google/Drive/Sheet env from the
# local storefront .env into /etc/fastcatalog/env, restarts fastcatalogd and
# verifies the worker runtime as the `fastcatalog` user. Triggering real API jobs
# is opt-in (`--trigger`): images.optimize runs in apply mode and writes Drive.
#
# Usage:
#   VPS_HOST=104.207.82.39 VPS_PORT=2222 VPS_USER=user \
#     ./scripts/configure-node-workers.sh
#
# Options:
#   --web-repo <path>      Storefront repo with scripts/ + src/lib (default: ../fastcatalog)
#   --env-file <path>      Env file with GOOGLE_* + SHEET_* (default: auto-discover)
#   --host/--port/--user/--identity  SSH target (defaults: $VPS_HOST/$VPS_PORT/$VPS_USER/$SSH_KEY)
#   --api-url <url>        Public API URL (default: https://api-fastcatalog.sonderbox.cloud)
#   --owner-email <email>  Owner login for triggering jobs (default: $FC_OWNER_EMAIL)
#   --wait-seconds <n>     Max wait per job (default: 300)
#   --local-test           Install + smoke-test the worker bundle locally; no VPS, no API jobs
#   --trigger              After deploy, enqueue google.health + images.optimize (writes Drive)
#   --skip-trigger         Backwards-compatible alias for the default (no jobs)
#   --validate-only        Validate local env + bundle files; change nothing
#   -h, --help             Show this help
#
# Password (only with --trigger): FC_OWNER_PASSWORD env var or hidden prompt.

set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

WEB_REPO="${WEB_REPO:-${REPO_DIR}/../fastcatalog}"
ENV_FILE_FLAG=""
VPS_HOST="${VPS_HOST:-}"
VPS_PORT="${VPS_PORT:-22}"
VPS_USER="${VPS_USER:-}"
SSH_KEY="${SSH_KEY:-}"
API_URL="${FC_PUBLIC_API_URL:-https://api-fastcatalog.sonderbox.cloud}"
OWNER_EMAIL="${FC_OWNER_EMAIL:-}"
OWNER_PASSWORD="${FC_OWNER_PASSWORD:-}"
WAIT_SECONDS=300
TRIGGER=0
VALIDATE_ONLY=0
LOCAL_TEST=0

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
    --web-repo)      WEB_REPO="${2:-}"; shift 2 ;;
    --env-file)      ENV_FILE_FLAG="${2:-}"; shift 2 ;;
    --host)          VPS_HOST="${2:-}"; shift 2 ;;
    --port)          VPS_PORT="${2:-}"; shift 2 ;;
    --user)          VPS_USER="${2:-}"; shift 2 ;;
    --identity)      SSH_KEY="${2:-}"; shift 2 ;;
    --api-url)       API_URL="${2:-}"; shift 2 ;;
    --owner-email)   OWNER_EMAIL="${2:-}"; shift 2 ;;
    --wait-seconds)  WAIT_SECONDS="${2:-}"; shift 2 ;;
    --local-test)    LOCAL_TEST=1; shift ;;
    --trigger)       TRIGGER=1; shift ;;
    --skip-trigger)  TRIGGER=0; shift ;;
    --validate-only) VALIDATE_ONLY=1; shift ;;
    -h|--help)       usage; exit 0 ;;
    *)               die "unknown option: $1 (try --help)" ;;
  esac
done

API_URL="${API_URL%/}"
[[ "$WAIT_SECONDS" =~ ^[0-9]+$ && "$WAIT_SECONDS" -gt 0 ]] || die "invalid --wait-seconds"
[[ -d "$WEB_REPO" ]] || die "storefront repo not found: ${WEB_REPO} (pass --web-repo)"
WEB_REPO="$(cd "$WEB_REPO" && pwd)"
command -v node >/dev/null 2>&1 || die "node is required to read the local env file"
command -v curl >/dev/null 2>&1 || die "curl is required"
command -v ssh >/dev/null 2>&1 || die "ssh is required"
command -v tar >/dev/null 2>&1 || die "tar is required"

WORKER_FILES=(
  scripts/optimize-images.ts
  scripts/google-health.ts
  scripts/classes/GoogleApi.ts
  scripts/classes/DriveOps.ts
  scripts/classes/ImageRenditions.ts
  scripts/classes/BindingSheet.ts
  scripts/classes/ImageMatcher.ts
  src/lib/google/auth.ts
  src/lib/google/drive.ts
  src/lib/google/index.ts
  src/lib/google/retry.ts
  src/lib/google/sheets.ts
  src/lib/env.ts
  src/lib/sheet-layout.ts
  src/lib/sku-generator.ts
  src/lib/kinds.ts
  src/lib/image-ladder.ts
  src/lib/bills-folder.ts
)
for file in "${WORKER_FILES[@]}"; do
  [[ -f "${WEB_REPO}/${file}" ]] || die "missing worker source file: ${WEB_REPO}/${file}"
done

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
  const webRepo = process.env.WEB_REPO;
  const explicit = process.env.ENV_FILE_FLAG || '';
  const candidates = [];
  if (explicit) candidates.push(explicit);
  if (process.env.WORKER_ENV_FILE) candidates.push(process.env.WORKER_ENV_FILE);
  candidates.push(
    path.resolve(webRepo, '.env'),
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
    const hasOAuth = Boolean(
      env.GOOGLE_OAUTH_CLIENT_ID &&
        env.GOOGLE_OAUTH_CLIENT_SECRET &&
        env.GOOGLE_OAUTH_REFRESH_TOKEN,
    );
    const hasSa = Boolean(
      env.GOOGLE_SERVICE_ACCOUNT_EMAIL && env.GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY,
    );
    const hasCatalog = Boolean(env.GOOGLE_DRIVE_CATALOG_FOLDER_ID);
    if (hasOAuth && hasSa && hasCatalog) return { file, env };
    tried.push(file);
    if (explicit && file === explicit) {
      throw new Error(
        `--env-file ${file} is missing GOOGLE_OAUTH_* / GOOGLE_SERVICE_ACCOUNT_* / GOOGLE_DRIVE_CATALOG_FOLDER_ID`,
      );
    }
  }
  throw new Error(
    `no env file with Google worker credentials found. Tried:\n  ${tried.join('\n  ')}\n` +
      'Pass --env-file <path> (needs GOOGLE_OAUTH_*, GOOGLE_SERVICE_ACCOUNT_EMAIL/PRIVATE_KEY, GOOGLE_DRIVE_CATALOG_FOLDER_ID, SHEET_ID, SHEET_RANGE)',
  );
}

function quoteEnvValue(value) {
  return (
    '"' +
    String(value)
      .replace(/\\/g, '\\\\')
      .replace(/"/g, '\\"')
      .replace(/\r/g, '\\r')
      .replace(/\n/g, '\\n') +
    '"'
  );
}

try {
  const { file, env } = pickEnvFile();
  const required = [
    'GOOGLE_OAUTH_CLIENT_ID',
    'GOOGLE_OAUTH_CLIENT_SECRET',
    'GOOGLE_OAUTH_REFRESH_TOKEN',
    'GOOGLE_SERVICE_ACCOUNT_EMAIL',
    'GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY',
    'GOOGLE_DRIVE_CATALOG_FOLDER_ID',
  ];
  const missing = required.filter((key) => !String(env[key] || '').trim());
  if (missing.length) throw new Error(`${file} is missing: ${missing.join(', ')}`);

  const sheetId = String(env.SHEET_ID || env.FC_SHEET_ID || '').trim();
  if (!/^[A-Za-z0-9_-]{10,}$/.test(sheetId)) {
    throw new Error('SHEET_ID/FC_SHEET_ID is missing or malformed');
  }
  const sheetRange = String(env.SHEET_RANGE || env.FC_SHEET_RANGE || '').trim();
  if (!sheetRange || /[\r\n"`$\\]/.test(sheetRange)) {
    throw new Error('SHEET_RANGE is missing or contains unsupported characters');
  }
  const privateKey = String(env.GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY);
  if (!privateKey.includes('BEGIN PRIVATE KEY') && !privateKey.includes('BEGIN RSA PRIVATE KEY')) {
    throw new Error('GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY does not look like a PEM private key');
  }

  const out = process.env.TMP_DIR;
  const lines = [
    ['GOOGLE_OAUTH_CLIENT_ID', env.GOOGLE_OAUTH_CLIENT_ID],
    ['GOOGLE_OAUTH_CLIENT_SECRET', env.GOOGLE_OAUTH_CLIENT_SECRET],
    ['GOOGLE_OAUTH_REFRESH_TOKEN', env.GOOGLE_OAUTH_REFRESH_TOKEN],
    ['GOOGLE_OAUTH_REDIRECT_URI', env.GOOGLE_OAUTH_REDIRECT_URI],
    ['GOOGLE_DRIVE_CATALOG_FOLDER_ID', env.GOOGLE_DRIVE_CATALOG_FOLDER_ID],
    ['GOOGLE_DRIVE_BILLS_FOLDER_ID', env.GOOGLE_DRIVE_BILLS_FOLDER_ID],
    ['GOOGLE_SERVICE_ACCOUNT_EMAIL', env.GOOGLE_SERVICE_ACCOUNT_EMAIL],
    ['GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY', env.GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY],
    ['SHEET_ID', sheetId],
    ['SHEET_RANGE', sheetRange],
    ['FC_API_URL', 'http://127.0.0.1:8080'],
    ['FC_REPO_ROOT', '/opt/fastcatalog'],
    ['IMAGE_OPTIMIZATION_MANIFEST', '/var/lib/fastcatalog/image-optimization.csv'],
    ['FC_NODE_BIN', '/usr/local/bin/node'],
    ['PATH', '/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'],
    ['HOME', '/var/lib/fastcatalog'],
  ].filter(([, value]) => String(value || '').trim());

  const content = lines
    .map(([key, value]) => `${key}=${quoteEnvValue(value)}`)
    .join('\n') + '\n';
  fs.writeFileSync(path.join(out, 'worker.env'), content, { mode: 0o600 });
  fs.writeFileSync(path.join(out, 'source-env-file'), file, { mode: 0o600 });
  fs.writeFileSync(path.join(out, 'sheet-meta'), `${sheetId}\t${sheetRange}\n`, { mode: 0o600 });
  process.stdout.write('ok\n');
} catch (error) {
  process.stderr.write(`error: ${error.message}\n`);
  process.exit(1);
}
NODE

TMP_DIR="$(mktemp -d /tmp/fc-node-workers.XXXXXX)"
chmod 700 "$TMP_DIR"

log "Reading Google worker settings from local env"
if ! ENV_FILE_FLAG="$ENV_FILE_FLAG" REPO_DIR="$REPO_DIR" WEB_REPO="$WEB_REPO" TMP_DIR="$TMP_DIR" \
  node -e "$NODE_SCRIPT" >/dev/null; then
  die "cannot prepare Node worker configuration (see error above)"
fi
ENV_FILE_USED="$(cat "$TMP_DIR/source-env-file")"
IFS=$'\t' read -r SHEET_ID SHEET_RANGE < "$TMP_DIR/sheet-meta" || true
log "Using settings from ${ENV_FILE_USED}; worker sources from ${WEB_REPO}"

log "Creating worker bundle"
tar -czf "$TMP_DIR/worker-bundle.tar.gz" -C "$WEB_REPO" "${WORKER_FILES[@]}"

if [[ "$VALIDATE_ONLY" -eq 1 ]]; then
  log "Local worker configuration is valid; nothing changed"
  exit 0
fi

if [[ "$LOCAL_TEST" -eq 1 ]]; then
  log "Running local worker preflight (no VPS changes, no API jobs)"
  LOCAL_DIR="$TMP_DIR/local-worker"
  mkdir -p "$LOCAL_DIR"
  tar -xzf "$TMP_DIR/worker-bundle.tar.gz" -C "$LOCAL_DIR"
  cat > "$LOCAL_DIR/package.json" <<'PKG'
{
  "name": "fastcatalog-worker",
  "private": true,
  "type": "module",
  "dependencies": {
    "googleapis": "^172.0.0",
    "sharp": "0.35.4",
    "@img/sharp-wasm32": "0.35.4",
    "tsx": "^4.22.3"
  }
}
PKG
  (cd "$LOCAL_DIR" && env -u npm_config_omit -u NPM_CONFIG_OMIT \
    npm install --omit=dev --include=optional --no-audit --no-fund --loglevel=error)
  test -f "$LOCAL_DIR/node_modules/@img/sharp-wasm32/index.cjs"
  (cd "$LOCAL_DIR" && ./node_modules/.bin/tsx --version >/dev/null)
  (cd "$LOCAL_DIR" && node --input-type=module -e "import sharp from 'sharp'; await sharp({ create: { width: 1, height: 1, channels: 3, background: { r: 255, g: 255, b: 255 } } }).png().toBuffer();")
  # Prove the wasm32 fallback used by older CPUs (no x86-64-v2) works on its own.
  rm -rf "$LOCAL_DIR/node_modules/@img/sharp-linux-x64" \
    "$LOCAL_DIR/node_modules/@img/sharp-libvips-linux-x64"
  (cd "$LOCAL_DIR" && node --input-type=module -e "import sharp from 'sharp'; await sharp({ create: { width: 1, height: 1, channels: 3, background: { r: 255, g: 255, b: 255 } } }).png().toBuffer();")
  (cd "$LOCAL_DIR" && node --import tsx --input-type=module -e "await import('./scripts/classes/GoogleApi.ts'); await import('sharp');")
  log "Local worker preflight passed; nothing deployed and no API jobs enqueued"
  exit 0
fi

# --- deploy to the VPS -----------------------------------------------------

[[ -n "$VPS_HOST" ]] || die "set VPS_HOST/--host (or use --validate-only)"
[[ -n "$VPS_USER" ]] || die "set VPS_USER/--user (or use --validate-only)"
[[ "$VPS_PORT" =~ ^[0-9]+$ ]] || die "invalid SSH port: ${VPS_PORT}"

SSH_OPTS=(-p "$VPS_PORT" -o ConnectTimeout=15)
if [[ -n "$SSH_KEY" ]]; then
  [[ -r "$SSH_KEY" ]] || die "SSH key not readable: ${SSH_KEY}"
  SSH_OPTS+=(-i "$SSH_KEY")
fi
TARGET="${VPS_USER}@${VPS_HOST}"
CONTROL_DIR="$(mktemp -d /tmp/fc-node-ssh.XXXXXX)"
CONTROL_PATH="${CONTROL_DIR}/control"
SSH_OPTS+=(-o ControlMaster=auto -o "ControlPath=${CONTROL_PATH}" -o ControlPersist=10m)

log "Uploading worker bundle and env to ${TARGET}:/tmp"
ssh "${SSH_OPTS[@]}" "$TARGET" \
  'umask 077; rm -f /tmp/fc-worker-bundle.tar.gz /tmp/fc-worker.env; cat > /tmp/fc-worker-bundle.tar.gz' \
  < "$TMP_DIR/worker-bundle.tar.gz"
ssh "${SSH_OPTS[@]}" "$TARGET" \
  'umask 077; cat > /tmp/fc-worker.env' < "$TMP_DIR/worker.env"
ssh "${SSH_OPTS[@]}" "$TARGET" \
  'cat > /tmp/fc-node-setup.sh && chmod 700 /tmp/fc-node-setup.sh' <<'REMOTE'
set -euo pipefail

APP_USER=fastcatalog
APP_ROOT=/opt/fastcatalog
ENV_FILE=/etc/fastcatalog/env
BUNDLE=/tmp/fc-worker-bundle.tar.gz
ENV_IN=/tmp/fc-worker.env

[[ -f "$ENV_FILE" ]] || { echo "missing ${ENV_FILE} on the VPS" >&2; exit 1; }
[[ -s "$BUNDLE" ]] || { echo "missing uploaded worker bundle" >&2; exit 1; }
[[ -s "$ENV_IN" ]] || { echo "missing uploaded worker env" >&2; exit 1; }
trap 'rm -f "$BUNDLE" "$ENV_IN"' EXIT

changed=0

# 1. Node 24 runtime under /usr/local. fastcatalogd runs with ProtectHome=true,
# so a symlink to an nvm node in /home or /root is invisible to the service.
install_node_24() {
  echo "==> installing Node 24 runtime into /usr/local/lib/nodejs"
  arch="$(uname -m)"
  case "$arch" in
    x86_64|amd64) node_arch=x64 ;;
    aarch64|arm64) node_arch=arm64 ;;
    *) echo "unsupported architecture: $arch" >&2; exit 1 ;;
  esac
  base="https://nodejs.org/dist/latest-v24.x"
  sums="$(curl -fsSL "${base}/SHASUMS256.txt")"
  tarball="$(printf '%s\n' "$sums" | awk -v a="$node_arch" '$2 ~ ("^node-.*-linux-" a "\\.tar\\.gz$") {print $2; exit}')"
  [[ -n "$tarball" ]] || { echo "could not find Node 24 linux-$node_arch tarball" >&2; exit 1; }
  expected="$(printf '%s\n' "$sums" | awk -v f="$tarball" '$2 == f {print $1}')"
  curl -fsSL "${base}/${tarball}" -o /tmp/fc-node.tar.gz
  printf '%s  %s\n' "$expected" /tmp/fc-node.tar.gz | sha256sum -c -
  rm -rf /usr/local/lib/nodejs
  install -d -m 0755 /usr/local/lib/nodejs
  tar -xzf /tmp/fc-node.tar.gz -C /usr/local/lib/nodejs
  rm -f /tmp/fc-node.tar.gz
  nodedir="$(find /usr/local/lib/nodejs -maxdepth 1 -mindepth 1 -type d | head -n 1)"
  for bin in node npm npx corepack; do
    if [[ -e "$nodedir/bin/$bin" ]]; then ln -sf "$nodedir/bin/$bin" "/usr/local/bin/$bin"; fi
  done
  hash -r
}

node_ok=0
if [[ -x /usr/local/bin/node ]]; then
  node_real="$(readlink -f /usr/local/bin/node 2>/dev/null || true)"
  node_major="$("$node_real" -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)"
  if [[ "$node_real" == /usr/local/* && "$node_major" -ge 22 ]]; then
    node_ok=1
  fi
fi
if [[ "$node_ok" -eq 0 ]]; then
  install_node_24
fi
echo "==> node $(node --version) at $(command -v node)"
node_real="$(readlink -f /usr/local/bin/node 2>/dev/null || true)"
[[ "$node_real" == /usr/local/* ]] \
  || { echo "/usr/local/bin/node resolves outside /usr/local: ${node_real:-missing}" >&2; exit 1; }
runuser -u "$APP_USER" -- /usr/local/bin/node --version >/dev/null \
  || { echo "node is not runnable as ${APP_USER}" >&2; exit 1; }

# 2. Worker scripts + shared libs
if [[ ! -d "$APP_ROOT" ]]; then
  echo "missing ${APP_ROOT}; run deploy/vps-setup.sh first" >&2
  exit 1
fi
install -d -m 0755 -o root -g root "$APP_ROOT/scripts" "$APP_ROOT/src/lib"
tar -xzf "$BUNDLE" -C "$APP_ROOT"
chown -R root:root "$APP_ROOT/scripts" "$APP_ROOT/src"
find "$APP_ROOT/scripts" "$APP_ROOT/src" -type d -exec chmod 0755 {} +
find "$APP_ROOT/scripts" "$APP_ROOT/src" -type f -exec chmod 0644 {} +

# 3. Minimal npm project at /opt/fastcatalog (cwd of NodeHandler)
cat > "$APP_ROOT/package.json" <<'PKG'
{
  "name": "fastcatalog-worker",
  "private": true,
  "type": "module",
  "description": "Node runtime for Fast Catalog API worker jobs (images.optimize, google.health)",
  "dependencies": {
    "googleapis": "^172.0.0",
    "sharp": "0.35.4",
    "@img/sharp-wasm32": "0.35.4",
    "tsx": "^4.22.3"
  }
}
PKG
deps_hash="$(sha256sum "$APP_ROOT/package.json" | cut -d' ' -f1)"
deps_marker_value="${deps_hash}:$(uname -m)"
marker="$APP_ROOT/.worker-deps.sha256"
install -d -m 0750 -o "$APP_USER" -g "$APP_USER" /var/lib/fastcatalog
install -d -m 0750 -o "$APP_USER" -g "$APP_USER" /var/lib/fastcatalog/.cache
worker_env() {
  runuser -u "$APP_USER" -- env \
    HOME=/var/lib/fastcatalog \
    PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    FC_NODE_BIN=/usr/local/bin/node \
    "$@"
}
install_worker_deps() {
  echo "==> installing worker npm dependencies (googleapis, sharp, sharp-wasm32, tsx)"
  rm -rf "$APP_ROOT/node_modules" "$APP_ROOT/package-lock.json"
  (cd "$APP_ROOT" && env -u npm_config_omit -u NPM_CONFIG_OMIT \
    npm install --omit=dev --include=optional --no-audit --no-fund --loglevel=error)
}
sharp_ok() {
  (cd "$APP_ROOT" && worker_env node --input-type=module -e "import sharp from 'sharp'; await sharp({ create: { width: 1, height: 1, channels: 3, background: { r: 255, g: 255, b: 255 } } }).png().toBuffer();" >/dev/null 2>&1)
}
worker_imports_ok() {
  (cd "$APP_ROOT" && worker_env node --import tsx --input-type=module -e "await import('./scripts/classes/GoogleApi.ts'); await import('sharp');" >/dev/null 2>&1)
}
deps_ok() {
  [[ -d "$APP_ROOT/node_modules/tsx" && -d "$APP_ROOT/node_modules/googleapis" && \
     -d "$APP_ROOT/node_modules/sharp" && -f "$APP_ROOT/node_modules/@img/sharp-wasm32/index.cjs" && \
     "$(cat "$marker" 2>/dev/null || true)" == "$deps_marker_value" ]] && sharp_ok
}
if ! deps_ok; then
  install_worker_deps
fi
if ! sharp_ok; then
  (cd "$APP_ROOT" && worker_env node --input-type=module -e "import sharp from 'sharp'; await sharp({ create: { width: 1, height: 1, channels: 3, background: { r: 255, g: 255, b: 255 } } }).png().toBuffer();") >&2 || true
  echo "sharp runtime cannot load on this host (native linux-x64-v2 or wasm32 fallback)" >&2
  exit 1
fi
if ! worker_imports_ok; then
  (cd "$APP_ROOT" && worker_env node --import tsx --input-type=module -e "await import('./scripts/classes/GoogleApi.ts'); await import('sharp');") >&2 || true
  echo "worker modules cannot be imported as ${APP_USER}" >&2
  exit 1
fi
if [[ "$(cat "$marker" 2>/dev/null || true)" != "$deps_marker_value" ]]; then
  printf '%s\n' "$deps_marker_value" > "$marker"
  chmod 0644 "$marker"
else
  echo "==> worker npm dependencies already installed; sharp (native or wasm32) and worker imports verified as ${APP_USER}"
fi

# 4. Merge worker env keys into /etc/fastcatalog/env (idempotent)
env_changed=0
while IFS= read -r line; do
  [[ -n "$line" ]] || continue
  key="${line%%=*}"
  val="${line#*=}"
  current="$(grep -E "^${key}=" "$ENV_FILE" | tail -n 1 | cut -d= -f2- || true)"
  if [[ -z "$current" ]]; then
    printf '%s\n' "$line" >> "$ENV_FILE"
    echo "==> added ${key}"
    env_changed=1
  elif [[ "$current" != "$val" ]]; then
    KEY="$key" LINE="$line" awk '
      index($0, ENVIRON["KEY"] "=") == 1 { print ENVIRON["LINE"]; next }
      { print }
    ' "$ENV_FILE" > "${ENV_FILE}.tmp"
    mv "${ENV_FILE}.tmp" "$ENV_FILE"
    echo "==> updated ${key}"
    env_changed=1
  fi
done < "$ENV_IN"
chown root:root "$ENV_FILE"
chmod 0600 "$ENV_FILE"

# 5. Writable state for the manifest CSV
if [[ ! -f /var/lib/fastcatalog/image-optimization.csv ]]; then
  install -m 0640 -o "$APP_USER" -g "$APP_USER" /dev/null /var/lib/fastcatalog/image-optimization.csv
fi
chown "$APP_USER:$APP_USER" /var/lib/fastcatalog/image-optimization.csv

# 6. Restart if env changed, then verify health
if [[ "$env_changed" -eq 1 ]]; then
  echo "==> restarting fastcatalogd"
  systemctl restart fastcatalogd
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
  echo "fastcatalogd failed its health check after worker setup" >&2
  exit 1
fi
echo "==> Node workers deployed and fastcatalogd is healthy"
REMOTE

log "Installing Node workers on the VPS (may ask for sudo password)"
if ! ssh -t "${SSH_OPTS[@]}" "$TARGET" \
  "sudo bash /tmp/fc-node-setup.sh; rc=\$?; rm -f /tmp/fc-node-setup.sh /tmp/fc-worker-bundle.tar.gz /tmp/fc-worker.env; exit \$rc"; then
  die "remote Node worker setup failed"
fi

if [[ "$TRIGGER" -eq 0 ]]; then
  log "Node workers configured and verified (no API jobs triggered; pass --trigger to enqueue them)"
  exit 0
fi

# --- trigger worker jobs through the API -----------------------------------

if [[ -z "$OWNER_EMAIL" ]]; then
  if [[ ! -t 0 ]]; then die "set FC_OWNER_EMAIL/--owner-email (or omit --trigger)"; fi
  read -rp "Owner email: " OWNER_EMAIL
fi
if [[ -z "$OWNER_PASSWORD" ]]; then
  if [[ ! -t 0 ]]; then die "set FC_OWNER_PASSWORD to trigger jobs non-interactively (or omit --trigger)"; fi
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

trigger_and_wait() {
  local job_type="$1"
  local job_id enqueue_code key
  log "Checking for an active ${job_type} job"
  curl -sS -b "$COOKIE_JAR" "${API_URL}/v1/jobs?type=${job_type}&limit=20" \
    -o "$TMP_DIR/jobs.json"
  job_id="$(node -e '
const fs = require("node:fs");
const data = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
const cutoff = Date.now() + 15000;
const active = (data.items || []).find((j) => {
  if (j.status === "running") return true;
  if (j.status !== "queued") return false;
  // Ignore old failed attempts sitting in retry backoff: enqueue a fresh job.
  if (j.last_error) return false;
  const runAfter = Date.parse(j.run_after || "");
  return Number.isFinite(runAfter) ? runAfter <= cutoff : true;
});
if (active) process.stdout.write(active.id);
' "$TMP_DIR/jobs.json")"

  if [[ -n "$job_id" ]]; then
    log "Reusing active ${job_type} job ${job_id}"
  else
    key="$(node -e 'process.stdout.write(require("node:crypto").randomUUID())')"
    log "Enqueuing ${job_type} job (Idempotency-Key ${key})"
    enqueue_code="$(curl -sS -o "$TMP_DIR/enqueue.json" -w '%{http_code}' -b "$COOKIE_JAR" \
      -X POST "${API_URL}/v1/jobs" -H 'Content-Type: application/json' \
      -H "Idempotency-Key: ${key}" \
      --data-binary "{\"type\":\"${job_type}\",\"payload\":{}}" || true)"
    if [[ "$enqueue_code" != "201" && "$enqueue_code" != "200" ]]; then
      printf '%s\n' "$(head -c 300 "$TMP_DIR/enqueue.json" 2>/dev/null || true)" >&2
      die "enqueuing ${job_type} failed (HTTP ${enqueue_code})"
    fi
    job_id="$(node -e '
const fs = require("node:fs");
const data = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
if (!data.id) process.exit(1);
process.stdout.write(data.id);
' "$TMP_DIR/enqueue.json")" || die "enqueue response has no job id"
  fi

  log "Waiting for ${job_type} job ${job_id}"
  local last_signature="" status="" error=""
  local attempts=$(( WAIT_SECONDS / 2 ))
  local i
  for (( i = 0; i < attempts; i += 1 )); do
    curl -sS -b "$COOKIE_JAR" "${API_URL}/v1/jobs/${job_id}" -o "$TMP_DIR/job.json"
    read -r status error < <(node -e '
const fs = require("node:fs");
const job = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
process.stdout.write(`${job.status ?? ""} ${(job.last_error ?? "").replace(/\s+/g, " ").slice(0, 200)}\n`);
' "$TMP_DIR/job.json") || true
    if [[ "${status}|${error}" != "$last_signature" ]]; then
      if [[ -n "$error" ]]; then
        log "${job_type} ${status}: ${error}"
      else
        log "${job_type} status: ${status}"
      fi
      last_signature="${status}|${error}"
    fi
    if [[ "$status" == "done" || "$status" == "dead" ]]; then break; fi
    sleep 2
  done

  if [[ "$status" != "done" ]]; then
    if [[ "$status" == "dead" ]]; then
      die "${job_type} job failed: ${error:-unknown error}"
    fi
    die "${job_type} job still ${status:-unknown} after ${WAIT_SECONDS}s (job ${job_id}); check GET /v1/jobs/${job_id}"
  fi

  log "${job_type} result"
  node -e '
const fs = require("node:fs");
const job = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
console.log(JSON.stringify(job.result ?? {}, null, 2));
' "$TMP_DIR/job.json"
}

trigger_and_wait google.health
trigger_and_wait images.optimize

log "Node workers are configured and triggered. The API scheduler owns future runs."
printf '  curl -s %s/v1/public/version\n' "$API_URL"
