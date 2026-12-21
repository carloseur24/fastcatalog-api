#!/usr/bin/env bash
# Fast Catalog — VPS bootstrap.
#
# Verifies every required piece first and only changes what is missing or
# outdated. Installs and wires the required API-only deployment:
#   packages, PostgreSQL 16, the fastcatalog OS user, directories, binaries,
#   /etc/fastcatalog/env, migrations, the owner user, systemd, nginx and the
#   nightly backup cron.
#
# Idempotent: safe to re-run after pulling a new build. Existing env values and
# existing users are preserved. Optional pieces are deliberately skipped:
#   Firestore migration, Sheet/Google credentials, Astro storefront, Cloudflare
#   purge, restore-drill cron and rclone remote.
#
# Usage:
#   sudo bash deploy/vps-setup.sh --domain api.example.com --owner-email you@example.com
#   sudo FC_BOOTSTRAP_PASSWORD='…' bash deploy/vps-setup.sh \
#     --domain api.example.com --owner-email you@example.com --owner-name Owner --non-interactive
#   sudo bash deploy/vps-setup.sh --check --domain api.example.com --owner-email you@example.com
#
# Options:
#   --domain <host>        Public hostname nginx serves (required)
#   --tenant <slug>        Tenant slug written to env on first install (default: fenixsoft)
#   --owner-email <email>  Optional: specific owner login to verify; enables bootstrap if missing.
#                          If omitted, any active tenant owner counts as already set up.
#   --owner-name <name>    Owner display name when bootstrapping (default: Owner)
#   --db-name <name>       Database name (default: fastcatalog)
#   --db-user <name>       Database role (default: fastcatalog_app)
#   --db-password <pw>     Database role password (default: generated, or reused from env)
#   --tls-cert <path>      Serve HTTPS on 443 with this certificate chain (also persisted as FC_TLS_CERT)
#   --tls-key <path>       Private key for --tls-cert (also persisted as FC_TLS_KEY)
#   --short-base-url <url> Public base for /s/{slug} links (persisted as FC_SHORT_BASE_URL; e.g. the storefront origin)
#   --check                Verify only; change nothing and exit 1 if anything is missing
#   --non-interactive      Fail instead of prompting for missing values
#   -h, --help             Show this help

set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

ENV_FILE=/etc/fastcatalog/env
APP_USER=fastcatalog
APP_ROOT=/opt/fastcatalog
STATE_ROOT=/var/lib/fastcatalog
PG_MAJOR=16
SITE_AVAILABLE=/etc/nginx/sites-available/fastcatalog
SITE_ENABLED=/etc/nginx/sites-enabled/fastcatalog
CRON_FILE=/etc/cron.d/fastcatalog-backup

DOMAIN=""
TENANT="fenixsoft"
OWNER_EMAIL=""
OWNER_NAME="Owner"
DB_NAME="fastcatalog"
DB_USER="fastcatalog_app"
DB_PASSWORD=""
TLS_CERT_FLAG=""
TLS_KEY_FLAG=""
SHORT_BASE_URL=""
NON_INTERACTIVE=0
CHECK_ONLY=0

CHANGED=0
MISSING=0
NEED_RESTART=0
NEED_DAEMON_RELOAD=0
FILE_CHANGED=0
PG_READY=0
TMP_FILES=()

log()     { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn()    { printf '\033[1;33mwarn:\033[0m %s\n' "$*" >&2; }
die()     { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
ok()      { printf '  \033[1;32m[ok]\033[0m      %s\n' "$*"; }
missing() { printf '  \033[1;33m[missing]\033[0m %s\n' "$*"; MISSING=$((MISSING + 1)); }
updated() { printf '  \033[1;36m[updated]\033[0m %s\n' "$*"; CHANGED=$((CHANGED + 1)); }
skipped() { printf '  \033[1;90m[skipped]\033[0m %s\n' "$*"; }

cleanup() {
  local f
  for f in "${TMP_FILES[@]:-}"; do
    if [[ -n "$f" ]]; then rm -f "$f"; fi
  done
}
trap cleanup EXIT
trap 'printf "\033[1;31merror:\033[0m failed at line %s of vps-setup.sh\n" "$LINENO" >&2' ERR

usage() {
  awk 'NR > 1 { if ($0 !~ /^#/) exit; sub(/^# ?/, ""); print }' "${BASH_SOURCE[0]}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --domain)          DOMAIN="${2:-}"; shift 2 ;;
    --tenant)          TENANT="${2:-}"; shift 2 ;;
    --owner-email)     OWNER_EMAIL="${2:-}"; shift 2 ;;
    --owner-name)      OWNER_NAME="${2:-}"; shift 2 ;;
    --db-name)         DB_NAME="${2:-}"; shift 2 ;;
    --db-user)         DB_USER="${2:-}"; shift 2 ;;
    --db-password)     DB_PASSWORD="${2:-}"; shift 2 ;;
    --tls-cert)        TLS_CERT_FLAG="${2:-}"; shift 2 ;;
    --tls-key)         TLS_KEY_FLAG="${2:-}"; shift 2 ;;
    --short-base-url)  SHORT_BASE_URL="${2:-}"; shift 2 ;;
    --check)           CHECK_ONLY=1; shift ;;
    --non-interactive) NON_INTERACTIVE=1; shift ;;
    -h|--help)         usage; exit 0 ;;
    *)                 die "unknown option: $1 (try --help)" ;;
  esac
done

# --- validate inputs -------------------------------------------------------

if [[ -z "$DOMAIN" ]]; then
  if [[ "$NON_INTERACTIVE" -eq 1 || "$CHECK_ONLY" -eq 1 || ! -t 0 ]]; then die "--domain is required"; fi
  read -rp "Public domain (e.g. api.example.com): " DOMAIN
fi
[[ -n "$DOMAIN" ]] || die "--domain is required"
[[ "$DOMAIN" =~ ^[A-Za-z0-9.-]+$ ]] || die "invalid --domain: $DOMAIN"

[[ -n "$TENANT" && "$TENANT" =~ ^[a-z0-9-]+$ ]] || die "invalid --tenant: $TENANT"
[[ -n "$DB_NAME" && "$DB_NAME" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || die "invalid --db-name: $DB_NAME"
[[ -n "$DB_USER" && "$DB_USER" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || die "invalid --db-user: $DB_USER"
if [[ -n "$DB_PASSWORD" && ! "$DB_PASSWORD" =~ ^[A-Za-z0-9._-]+$ ]]; then
  die "--db-password may only contain letters, digits, dot, underscore and hyphen"
fi
if [[ -n "$TLS_CERT_FLAG" && -z "$TLS_KEY_FLAG" ]] || [[ -z "$TLS_CERT_FLAG" && -n "$TLS_KEY_FLAG" ]]; then
  die "--tls-cert and --tls-key must be provided together"
fi
for tls_path in "$TLS_CERT_FLAG" "$TLS_KEY_FLAG"; do
  [[ -z "$tls_path" || "$tls_path" =~ ^[A-Za-z0-9._/-]+$ ]] || die "invalid TLS path: $tls_path"
done
if [[ -n "$TLS_CERT_FLAG" ]]; then
  [[ -r "$TLS_CERT_FLAG" ]] || die "--tls-cert not readable: $TLS_CERT_FLAG"
  [[ -r "$TLS_KEY_FLAG" ]] || die "--tls-key not readable: $TLS_KEY_FLAG"
fi
if [[ -n "$SHORT_BASE_URL" ]]; then
  SHORT_BASE_URL="${SHORT_BASE_URL%/}"
  [[ "$SHORT_BASE_URL" =~ ^https?://[A-Za-z0-9._:-]+(/[A-Za-z0-9._~/-]*)?$ ]] \
    || die "invalid --short-base-url: $SHORT_BASE_URL"
fi

if [[ -n "$OWNER_EMAIL" ]]; then
  [[ "$OWNER_EMAIL" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$ ]] || die "invalid --owner-email: $OWNER_EMAIL"
fi
[[ -n "$OWNER_NAME" ]] || OWNER_NAME="Owner"

# --- prerequisites ---------------------------------------------------------

[[ "${EUID}" -eq 0 ]] || die "run this script as root (sudo)"
[[ -d /run/systemd/system ]] || die "systemd is required"
[[ -r /etc/os-release ]] || die "/etc/os-release not found"

# shellcheck disable=SC1091
. /etc/os-release
if [[ "${ID:-}" != "ubuntu" && "${ID:-}" != "debian" && "${ID_LIKE:-}" != *debian* ]]; then
  die "supported OS: Debian/Ubuntu (found: ${PRETTY_NAME:-unknown})"
fi
log "OS: ${PRETTY_NAME:-unknown}"

gen_hex() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex "$1"
  else
    od -An -tx1 -N"$1" /dev/urandom | tr -d ' \n'
  fi
}

pkg_installed() {
  dpkg-query -W -f='${Status}' "$1" 2>/dev/null | grep -q 'install ok installed'
}

# --- base packages ---------------------------------------------------------

log "Base packages"
MISSING_PKGS=()
for pkg in nginx ca-certificates curl openssl cron postgresql-client-common postgresql-common; do
  pkg_installed "$pkg" || MISSING_PKGS+=("$pkg")
done
if [[ "${#MISSING_PKGS[@]}" -eq 0 ]]; then
  ok "base packages installed (nginx, curl, openssl, cron, postgresql-common)"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "base packages to install: ${MISSING_PKGS[*]}"
else
  export DEBIAN_FRONTEND=noninteractive
  log "Installing missing packages: ${MISSING_PKGS[*]}"
  apt-get update -qq --allow-releaseinfo-change
  apt-get install -y -qq "${MISSING_PKGS[@]}" >/dev/null
  updated "installed packages: ${MISSING_PKGS[*]}"
fi

# --- PostgreSQL 16 ---------------------------------------------------------

pg_cluster_present() {
  command -v pg_lsclusters >/dev/null 2>&1 || return 1
  pg_lsclusters -h 2>/dev/null | awk '{print $1}' | grep -qx "$PG_MAJOR"
}

log "PostgreSQL ${PG_MAJOR}"
if pg_cluster_present; then
  ok "PostgreSQL ${PG_MAJOR} cluster installed"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "PostgreSQL ${PG_MAJOR} is not installed"
else
  log "Installing PostgreSQL ${PG_MAJOR}"
  export DEBIAN_FRONTEND=noninteractive
  pg_install_out=""
  if ! pg_install_out="$(apt-get install -y -qq "postgresql-${PG_MAJOR}" "postgresql-client-${PG_MAJOR}" 2>&1)"; then
    log "Adding PGDG apt repository for PostgreSQL ${PG_MAJOR}"
    install -d /usr/share/postgresql-common/pgdg
    curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc \
      -o /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc
    printf 'deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt %s-pgdg main\n' \
      "${VERSION_CODENAME}" > /etc/apt/sources.list.d/pgdg.list
    apt-get update -qq --allow-releaseinfo-change
    if ! pg_install_out="$(apt-get install -y -qq "postgresql-${PG_MAJOR}" "postgresql-client-${PG_MAJOR}" 2>&1)"; then
      printf '%s\n' "$pg_install_out" >&2
      die "installing PostgreSQL ${PG_MAJOR} failed"
    fi
  fi
  if ! pg_cluster_present; then
    if command -v pg_createcluster >/dev/null 2>&1 \
      && dpkg-query -W -f='${Status}' "postgresql-${PG_MAJOR}" 2>/dev/null | grep -q 'install ok installed'; then
      log "Creating PostgreSQL ${PG_MAJOR} cluster main"
      pg_createcluster "${PG_MAJOR}" main
    fi
  fi
  if ! pg_cluster_present; then
    printf 'pg_lsclusters output:\n%s\n' "$(pg_lsclusters -h 2>&1 || true)" >&2
    printf 'postgresql-%s package: %s\n' "$PG_MAJOR" \
      "$(dpkg-query -W -f='${Status}' "postgresql-${PG_MAJOR}" 2>&1 || true)" >&2
    printf 'pg_createcluster: %s\n' "$(command -v pg_createcluster || echo 'not found')" >&2
    die "PostgreSQL ${PG_MAJOR} cluster was not created"
  fi
  updated "installed PostgreSQL ${PG_MAJOR}"
fi

PSQL=""
PG_PORT=""
if pg_cluster_present; then
  PSQL="/usr/lib/postgresql/${PG_MAJOR}/bin/psql"
  [[ -x "$PSQL" ]] || PSQL="$(command -v psql || true)"
  PG_PORT="$(pg_lsclusters -h | awk -v v="$PG_MAJOR" '$1==v {print $3; exit}')"
  PG_PORT="${PG_PORT:-5432}"
  PG_STATUS="$(pg_lsclusters -h | awk -v v="$PG_MAJOR" '$1==v {print $4; exit}')"
  if [[ "$PG_STATUS" != "online" ]]; then
    if [[ "$CHECK_ONLY" -eq 1 ]]; then
      missing "PostgreSQL ${PG_MAJOR} cluster is not running"
    else
      log "Starting PostgreSQL cluster ${PG_MAJOR}"
      systemctl enable postgresql >/dev/null 2>&1 || true
      pg_ctlcluster "$PG_MAJOR" main start
      updated "started PostgreSQL ${PG_MAJOR} cluster"
    fi
  else
    ok "PostgreSQL ${PG_MAJOR} cluster is running on port ${PG_PORT}"
  fi

  if [[ -n "$PSQL" ]]; then
    ready=0
    for _ in {1..20}; do
      if pg_isready -h 127.0.0.1 -p "$PG_PORT" -q; then
        ready=1
        break
      fi
      if [[ "$CHECK_ONLY" -eq 1 ]]; then break; fi
      sleep 0.5
    done
    if [[ "$ready" -eq 1 ]]; then
      ok "PostgreSQL is accepting connections on port ${PG_PORT}"
      PG_READY=1
    elif [[ "$CHECK_ONLY" -eq 1 ]]; then
      missing "PostgreSQL is not accepting connections on port ${PG_PORT}"
    else
      die "PostgreSQL is not accepting connections on port ${PG_PORT}"
    fi
  fi
else
  skipped "PostgreSQL checks (server not installed)"
fi
PG_PORT="${PG_PORT:-5432}"

# --- application user ------------------------------------------------------

log "Application user and directories"
if id "$APP_USER" >/dev/null 2>&1; then
  ok "system user ${APP_USER} exists"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "system user ${APP_USER}"
else
  useradd --system --home-dir "$APP_ROOT" --shell /usr/sbin/nologin --user-group "$APP_USER"
  updated "created system user ${APP_USER}"
fi

DIRS=(
  "$APP_ROOT" "$APP_ROOT/bin" "$APP_ROOT/deploy" "$APP_ROOT/docs"
  "$STATE_ROOT" "$STATE_ROOT/backups" "$STATE_ROOT/snapshot"
  /etc/fastcatalog
)
MISSING_DIRS=()
for dir in "${DIRS[@]}"; do
  [[ -d "$dir" ]] || MISSING_DIRS+=("$dir")
done
if [[ "${#MISSING_DIRS[@]}" -eq 0 ]]; then
  ok "directories exist (${APP_ROOT}, ${STATE_ROOT}, /etc/fastcatalog)"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "directories to create: ${MISSING_DIRS[*]}"
else
  install -d -o "$APP_USER" -g "$APP_USER" -m 0755 "$APP_ROOT" "$APP_ROOT/bin" "$APP_ROOT/deploy" "$APP_ROOT/docs"
  install -d -o "$APP_USER" -g "$APP_USER" -m 0750 "$STATE_ROOT" "$STATE_ROOT/backups" "$STATE_ROOT/snapshot"
  install -d -o root -g "$APP_USER" -m 0750 /etc/fastcatalog
  updated "created directories: ${MISSING_DIRS[*]}"
fi

# --- env helpers -----------------------------------------------------------

get_env() {
  # Read a value from ENV_FILE without sourcing it (values may contain '=').
  local key="$1"
  [[ -f "$ENV_FILE" ]] || return 1
  local line
  line="$(grep -E "^${key}=" "$ENV_FILE" | tail -n 1 || true)"
  [[ -n "$line" ]] || return 1
  printf '%s' "${line#*=}"
}

EXISTING_URL="$(get_env FC_DATABASE_URL || true)"
DB_PASSWORD_FLAG="$DB_PASSWORD"

if [[ -z "$DB_PASSWORD" ]]; then
  if [[ -n "$EXISTING_URL" && "$EXISTING_URL" == "postgres://${DB_USER}:"* ]]; then
    DB_PASSWORD="${EXISTING_URL#postgres://${DB_USER}:}"
    DB_PASSWORD="${DB_PASSWORD%%@*}"
  fi
fi
if [[ -z "$DB_PASSWORD" ]]; then
  DB_PASSWORD="$(gen_hex 24)"
fi
CONSTRUCTED_URL="postgres://${DB_USER}:${DB_PASSWORD}@127.0.0.1:${PG_PORT}/${DB_NAME}?sslmode=disable"
TEST_URL="$CONSTRUCTED_URL"
if [[ -n "$EXISTING_URL" && -z "$DB_PASSWORD_FLAG" ]]; then
  TEST_URL="$EXISTING_URL"
fi

db_connects() {
  local url="$1"
  [[ -n "$url" && -n "$PSQL" ]] || return 1
  PGCONNECT_TIMEOUT=5 "$PSQL" "$url" -tAc "SELECT 1" >/dev/null 2>&1
}

# --- database role and database --------------------------------------------

log "Database role and database"
if [[ "$PG_READY" -ne 1 ]]; then
  if [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "database role and database (PostgreSQL unavailable)"
  else
    die "cannot configure the database without PostgreSQL"
  fi
else
  ROLE_EXISTS="$(runuser -u postgres -- "$PSQL" -p "$PG_PORT" -tAc \
    "SELECT 1 FROM pg_roles WHERE rolname = '${DB_USER}'" | tr -d '[:space:]')"
  if [[ "$ROLE_EXISTS" == "1" ]]; then
    ok "database role ${DB_USER} exists"
  elif [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "database role ${DB_USER}"
  else
    log "Creating database role ${DB_USER}"
    runuser -u postgres -- "$PSQL" -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -c \
      "CREATE ROLE \"${DB_USER}\" LOGIN PASSWORD '${DB_PASSWORD}'"
    updated "created database role ${DB_USER}"
  fi

  DB_EXISTS="$(runuser -u postgres -- "$PSQL" -p "$PG_PORT" -tAc \
    "SELECT 1 FROM pg_database WHERE datname = '${DB_NAME}'" | tr -d '[:space:]')"
  if [[ "$DB_EXISTS" == "1" ]]; then
    ok "database ${DB_NAME} exists"
  elif [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "database ${DB_NAME}"
  else
    log "Creating database ${DB_NAME}"
    runuser -u postgres -- "$PSQL" -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -c \
      "CREATE DATABASE \"${DB_NAME}\" OWNER \"${DB_USER}\""
    updated "created database ${DB_NAME}"
  fi

  if [[ "$CHECK_ONLY" -eq 1 ]]; then
    if [[ "$ROLE_EXISTS" == "1" && "$DB_EXISTS" == "1" ]]; then
      if db_connects "$TEST_URL"; then
        ok "database connection works (${DB_USER}@${DB_NAME})"
      else
        missing "database connection failed with the stored credentials"
      fi
    fi
  elif [[ "$ROLE_EXISTS" == "1" ]]; then
    if [[ -n "$DB_PASSWORD_FLAG" ]]; then
      log "Updating password for existing role ${DB_USER}"
      runuser -u postgres -- "$PSQL" -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -c \
        "ALTER ROLE \"${DB_USER}\" WITH LOGIN PASSWORD '${DB_PASSWORD}'"
      updated "updated database role password ${DB_USER}"
    elif [[ -z "$EXISTING_URL" ]]; then
      log "Setting password for existing role ${DB_USER}"
      runuser -u postgres -- "$PSQL" -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -c \
        "ALTER ROLE \"${DB_USER}\" WITH LOGIN PASSWORD '${DB_PASSWORD}'"
      updated "set database role password ${DB_USER}"
    elif ! db_connects "$TEST_URL"; then
      log "Stored password failed for role ${DB_USER}; resetting to env value"
      runuser -u postgres -- "$PSQL" -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -c \
        "ALTER ROLE \"${DB_USER}\" WITH LOGIN PASSWORD '${DB_PASSWORD}'"
      updated "reset database role password ${DB_USER}"
    fi
  fi

  if [[ "$CHECK_ONLY" -eq 0 ]]; then
    db_connects "$TEST_URL" || die "database connection failed for ${DB_USER}@${DB_NAME}"
    if [[ "$ROLE_EXISTS" == "1" && -z "$DB_PASSWORD_FLAG" && -n "$EXISTING_URL" ]]; then
      ok "database connection works"
    fi
  fi
fi

# --- binaries and deploy files ---------------------------------------------

log "Binaries and deploy files"
if [[ "$CHECK_ONLY" -eq 0 && ! ( -x "${REPO_DIR}/bin/fastcatalogd" && -x "${REPO_DIR}/bin/fastcatalog-migrate" ) ]]; then
  if command -v go >/dev/null 2>&1; then
    log "Building binaries with Go"
    (cd "$REPO_DIR" && make build)
  else
    die "binaries not found and Go is not installed. Run 'make build' on a machine with Go and copy bin/ here."
  fi
fi

sync_file() {
  # sync_file <src> <dst> <mode> <label>
  # Sets FILE_CHANGED=1 when a file was written (normal mode).
  local src="$1" dst="$2" mode="$3" label="$4"
  FILE_CHANGED=0
  if [[ -f "$dst" && "$(stat -c '%a' "$dst")" == "$mode" ]] && cmp -s "$src" "$dst"; then
    ok "${label}"
    return 0
  fi
  if [[ "$CHECK_ONLY" -eq 1 ]]; then
    if [[ -f "$dst" ]]; then missing "${label} is outdated"; else missing "${label}"; fi
    return 0
  fi
  install -o root -g root -m "$mode" "$src" "$dst"
  updated "${label} installed"
  FILE_CHANGED=1
}

BIN_NEED_RESTART=0
for bin in fastcatalogd fastcatalog-migrate; do
  if [[ -x "${REPO_DIR}/bin/${bin}" ]]; then
    sync_file "${REPO_DIR}/bin/${bin}" "${APP_ROOT}/bin/${bin}" 755 "binary ${bin}"
    if [[ "$FILE_CHANGED" -eq 1 ]]; then BIN_NEED_RESTART=1; fi
  elif [[ -x "${APP_ROOT}/bin/${bin}" ]]; then
    ok "binary ${bin} installed (repo copy not present)"
  elif [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "binary ${bin}"
  else
    die "binary ${bin} missing"
  fi
done
if [[ "$BIN_NEED_RESTART" -eq 1 ]]; then NEED_RESTART=1; fi

sync_file "${REPO_DIR}/deploy/backup.sh" "${APP_ROOT}/deploy/backup.sh" 755 "deploy/backup.sh"
sync_file "${REPO_DIR}/deploy/restore-drill.sh" "${APP_ROOT}/deploy/restore-drill.sh" 755 "deploy/restore-drill.sh"
if [[ -f "${REPO_DIR}/docs/architecture.md" ]]; then
  sync_file "${REPO_DIR}/docs/architecture.md" "${APP_ROOT}/docs/architecture.md" 644 "docs/architecture.md"
fi

sync_file "${REPO_DIR}/deploy/fastcatalogd.service" /etc/systemd/system/fastcatalogd.service 644 "systemd unit fastcatalogd.service"
if [[ "$FILE_CHANGED" -eq 1 ]]; then
  NEED_DAEMON_RELOAD=1
  NEED_RESTART=1
fi

# --- environment file ------------------------------------------------------

log "Environment file ${ENV_FILE}"
if [[ ! -f "$ENV_FILE" ]]; then
  if [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "${ENV_FILE}"
  else
    log "Writing ${ENV_FILE}"
    KEK="$(openssl rand -base64 32 2>/dev/null || head -c 32 /dev/urandom | base64 | tr -d '\n')"
    umask 077
    cat > "$ENV_FILE" <<EOF
# Fast Catalog API environment. Generated by deploy/vps-setup.sh.
FC_ENV=production
FC_HTTP_ADDR=127.0.0.1:8080
FC_TRUSTED_PROXIES=127.0.0.1/32,::1/128
FC_DATABASE_URL=${CONSTRUCTED_URL}
FC_TENANT_SLUG=${TENANT}
FC_IMPORT_MIN_ROWS=50
FC_IMPORT_MAX_DROP_PCT=20
FC_SHEET_WRITE_ENABLED=false
FC_KEK=${KEK}
FC_SHORT_BASE_URL=${SHORT_BASE_URL}
EOF
    if [[ -n "$TLS_CERT_FLAG" ]]; then
      printf 'FC_TLS_CERT=%s\nFC_TLS_KEY=%s\n' "$TLS_CERT_FLAG" "$TLS_KEY_FLAG" >> "$ENV_FILE"
    fi
    umask 022
    chown root:root "$ENV_FILE"
    chmod 0600 "$ENV_FILE"
    updated "wrote ${ENV_FILE}"
    NEED_RESTART=1
  fi
else
  ok "${ENV_FILE} exists"
  env_broken=0
  for key in FC_ENV FC_HTTP_ADDR FC_DATABASE_URL FC_TENANT_SLUG; do
    if [[ -z "$(get_env "$key" || true)" ]]; then
      if [[ "$CHECK_ONLY" -eq 1 ]]; then
        missing "${ENV_FILE} is missing ${key}"
      else
        die "${ENV_FILE} exists but ${key} is missing; fix it or remove the file and re-run"
      fi
      env_broken=1
    fi
  done

  if [[ "$(stat -c '%a' "$ENV_FILE")" == "600" && "$(stat -c '%U:%G' "$ENV_FILE")" == "root:root" ]]; then
    ok "${ENV_FILE} permissions are 0600 root:root"
  elif [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "${ENV_FILE} permissions are not 0600 root:root"
  else
    chown root:root "$ENV_FILE"
    chmod 0600 "$ENV_FILE"
    updated "fixed ${ENV_FILE} permissions"
  fi

  if [[ -z "$(get_env FC_KEK || true)" ]]; then
    if [[ "$CHECK_ONLY" -eq 1 ]]; then
      missing "FC_KEK in ${ENV_FILE}"
    else
      KEK="$(openssl rand -base64 32 2>/dev/null || head -c 32 /dev/urandom | base64 | tr -d '\n')"
      printf 'FC_KEK=%s\n' "$KEK" >> "$ENV_FILE"
      updated "added missing FC_KEK to ${ENV_FILE}"
      NEED_RESTART=1
    fi
  else
    ok "FC_KEK is set"
  fi

  if [[ -n "$TLS_CERT_FLAG" ]]; then
    tls_env_changed=0
    if [[ "$(get_env FC_TLS_CERT || true)" != "$TLS_CERT_FLAG" ]]; then
      if grep -qE '^FC_TLS_CERT=' "$ENV_FILE"; then
        sed -i "s|^FC_TLS_CERT=.*|FC_TLS_CERT=${TLS_CERT_FLAG}|" "$ENV_FILE"
      else
        printf 'FC_TLS_CERT=%s\n' "$TLS_CERT_FLAG" >> "$ENV_FILE"
      fi
      tls_env_changed=1
    fi
    if [[ "$(get_env FC_TLS_KEY || true)" != "$TLS_KEY_FLAG" ]]; then
      if grep -qE '^FC_TLS_KEY=' "$ENV_FILE"; then
        sed -i "s|^FC_TLS_KEY=.*|FC_TLS_KEY=${TLS_KEY_FLAG}|" "$ENV_FILE"
      else
        printf 'FC_TLS_KEY=%s\n' "$TLS_KEY_FLAG" >> "$ENV_FILE"
      fi
      tls_env_changed=1
    fi
    if [[ "$tls_env_changed" -eq 1 ]]; then
      updated "saved TLS certificate paths in ${ENV_FILE}"
    else
      ok "TLS certificate paths already saved in ${ENV_FILE}"
    fi
  fi

  if [[ -n "$SHORT_BASE_URL" ]]; then
    current_short_base="$(get_env FC_SHORT_BASE_URL || true)"
    if [[ "$current_short_base" == "$SHORT_BASE_URL" ]]; then
      ok "FC_SHORT_BASE_URL already set to ${SHORT_BASE_URL}"
    elif [[ "$CHECK_ONLY" -eq 1 ]]; then
      missing "FC_SHORT_BASE_URL in ${ENV_FILE} is not ${SHORT_BASE_URL}"
    else
      if grep -qE '^FC_SHORT_BASE_URL=' "$ENV_FILE"; then
        sed -i "s|^FC_SHORT_BASE_URL=.*|FC_SHORT_BASE_URL=${SHORT_BASE_URL}|" "$ENV_FILE"
      else
        printf 'FC_SHORT_BASE_URL=%s\n' "$SHORT_BASE_URL" >> "$ENV_FILE"
      fi
      updated "saved FC_SHORT_BASE_URL=${SHORT_BASE_URL} in ${ENV_FILE}"
      NEED_RESTART=1
    fi
  fi

  if [[ -n "$DB_PASSWORD_FLAG" && -n "$PG_PORT" && -z "$env_broken" ]]; then
    if [[ "$(get_env FC_DATABASE_URL || true)" == "$CONSTRUCTED_URL" ]]; then
      ok "FC_DATABASE_URL matches the requested database credentials"
    elif [[ "$CHECK_ONLY" -eq 1 ]]; then
      missing "FC_DATABASE_URL differs from --db-password/--db-user/--db-name"
    else
      sed -i "s|^FC_DATABASE_URL=.*|FC_DATABASE_URL=${CONSTRUCTED_URL}|" "$ENV_FILE"
      updated "updated FC_DATABASE_URL in ${ENV_FILE}"
      NEED_RESTART=1
    fi
  fi
fi

EFFECTIVE_URL="$(get_env FC_DATABASE_URL || true)"
EFFECTIVE_SLUG="$(get_env FC_TENANT_SLUG || true)"
EFFECTIVE_URL="${EFFECTIVE_URL:-$CONSTRUCTED_URL}"
EFFECTIVE_SLUG="${EFFECTIVE_SLUG:-$TENANT}"

TLS_CERT="${TLS_CERT_FLAG:-$(get_env FC_TLS_CERT || true)}"
TLS_KEY="${TLS_KEY_FLAG:-$(get_env FC_TLS_KEY || true)}"
if [[ -n "$TLS_CERT" || -n "$TLS_KEY" ]]; then
  [[ -n "$TLS_CERT" && -n "$TLS_KEY" ]] || die "FC_TLS_CERT and FC_TLS_KEY must be set together"
  [[ "$TLS_CERT" =~ ^[A-Za-z0-9._/-]+$ && "$TLS_KEY" =~ ^[A-Za-z0-9._/-]+$ ]] \
    || die "invalid TLS certificate/key path in ${ENV_FILE}"
  [[ -r "$TLS_CERT" ]] || die "TLS certificate not readable: $TLS_CERT"
  [[ -r "$TLS_KEY" ]] || die "TLS private key not readable: $TLS_KEY"
fi

run_as_app() {
  runuser -u "$APP_USER" -- env \
    FC_ENV="$(get_env FC_ENV || echo production)" \
    FC_HTTP_ADDR="$(get_env FC_HTTP_ADDR || echo 127.0.0.1:8080)" \
    FC_DATABASE_URL="$EFFECTIVE_URL" \
    FC_TENANT_SLUG="$EFFECTIVE_SLUG" \
    "$@"
}

# --- migrations ------------------------------------------------------------

log "Database migrations"
MIGRATE_BIN="${APP_ROOT}/bin/fastcatalog-migrate"
if [[ "$PG_READY" -eq 1 ]] && id "$APP_USER" >/dev/null 2>&1 && [[ -x "$MIGRATE_BIN" ]]; then
  if status_out="$(run_as_app "$MIGRATE_BIN" status 2>&1)"; then
    if grep -qE ' pending$' <<<"$status_out"; then
      if [[ "$CHECK_ONLY" -eq 1 ]]; then
        missing "pending database migrations"
      else
        log "Applying pending migrations"
        run_as_app "$MIGRATE_BIN" up
        updated "applied pending migrations"
      fi
    else
      ok "database migrations up to date"
    fi
  elif [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "could not read migration status"
  else
    log "Migration status failed; running migrations"
    run_as_app "$MIGRATE_BIN" up
    updated "ran database migrations"
  fi
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "cannot verify migrations (database or binary unavailable)"
fi

# --- storefront API token --------------------------------------------------

log "Storefront API token"
if [[ "$PG_READY" -eq 1 ]] && id "$APP_USER" >/dev/null 2>&1 && [[ -x "$MIGRATE_BIN" ]]; then
  if grant_out="$(run_as_app "$MIGRATE_BIN" api-token grant \
      --tenant "$EFFECTIVE_SLUG" --name storefront --scopes short-links:write 2>&1)"; then
    if grep -q '^granted scopes' <<<"$grant_out"; then
      updated "granted short-links:write to storefront API token"
    else
      ok "storefront API token already holds short-links:write"
    fi
  elif [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "active storefront API token with short-links:write scope"
  else
    warn "no active storefront API token found; create one with:"
    warn "  fastcatalog-migrate api-token create --tenant ${EFFECTIVE_SLUG} --name storefront --scopes short-links:write"
    warn "and set FC_API_APP_TOKEN (or FC_API_TOKEN) in the Netlify server env"
  fi
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "cannot verify storefront API token (database or binary unavailable)"
fi

# --- owner user ------------------------------------------------------------

log "Owner user"
if [[ "$PG_READY" -eq 1 && -n "$PSQL" ]]; then
  owner_ready=0
  owner_exists=""
  if [[ -n "$OWNER_EMAIL" ]]; then
    owner_exists="$(PGCONNECT_TIMEOUT=5 "$PSQL" "$EFFECTIVE_URL" -tAc \
      "SELECT 1 FROM users WHERE tenant_id = (SELECT id FROM tenants WHERE slug = '${EFFECTIVE_SLUG}') AND lower(email) = lower('${OWNER_EMAIL}') LIMIT 1" \
      2>/dev/null | tr -d '[:space:]' || true)"
    if [[ "$owner_exists" == "1" ]]; then
      ok "owner ${OWNER_EMAIL} exists"
      owner_ready=1
    fi
  else
    owner_count="$(PGCONNECT_TIMEOUT=5 "$PSQL" "$EFFECTIVE_URL" -tAc \
      "SELECT count(*) FROM users WHERE tenant_id = (SELECT id FROM tenants WHERE slug = '${EFFECTIVE_SLUG}') AND role = 'owner' AND status = 'active'" \
      2>/dev/null | tr -d '[:space:]' || true)"
    if [[ "${owner_count:-0}" =~ ^[0-9]+$ && "${owner_count:-0}" -ge 1 ]]; then
      ok "tenant ${EFFECTIVE_SLUG} already has ${owner_count} active owner user(s)"
      owner_ready=1
    fi
  fi

  if [[ "$owner_ready" -eq 0 ]]; then
    if [[ "$CHECK_ONLY" -eq 1 ]]; then
      if [[ -n "$OWNER_EMAIL" ]]; then
        missing "owner user ${OWNER_EMAIL} for tenant ${EFFECTIVE_SLUG}"
      else
        missing "no active owner user for tenant ${EFFECTIVE_SLUG}"
      fi
    else
      if [[ -z "$OWNER_EMAIL" ]]; then
        if [[ "$NON_INTERACTIVE" -eq 1 || ! -t 0 ]]; then
          die "no owner exists for tenant ${EFFECTIVE_SLUG}; pass --owner-email + FC_BOOTSTRAP_PASSWORD on the first run (not needed afterwards)"
        fi
        read -rp "No owner exists yet. Owner email: " OWNER_EMAIL
        [[ "$OWNER_EMAIL" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$ ]] || die "invalid email: $OWNER_EMAIL"
      fi

      if [[ -n "${FC_BOOTSTRAP_PASSWORD:-}" ]]; then
        OWNER_PASSWORD="$FC_BOOTSTRAP_PASSWORD"
      elif [[ "$NON_INTERACTIVE" -eq 1 || ! -t 0 ]]; then
        die "set FC_BOOTSTRAP_PASSWORD to bootstrap the owner user (${OWNER_EMAIL})"
      else
        read -rsp "Owner password (min 8 chars): " OWNER_PASSWORD; echo
        read -rsp "Confirm owner password: " OWNER_PASSWORD_CONFIRM; echo
        [[ "$OWNER_PASSWORD" == "$OWNER_PASSWORD_CONFIRM" ]] || die "passwords do not match"
      fi
      [[ "${#OWNER_PASSWORD}" -ge 8 ]] || die "owner password must be at least 8 characters"

      log "Bootstrapping owner ${OWNER_EMAIL} for tenant ${EFFECTIVE_SLUG}"
      run_as_app env FC_BOOTSTRAP_PASSWORD="$OWNER_PASSWORD" \
        "$MIGRATE_BIN" bootstrap \
        --tenant "$EFFECTIVE_SLUG" --email "$OWNER_EMAIL" --name "$OWNER_NAME" --role owner
      updated "bootstrapped owner ${OWNER_EMAIL}"
      unset OWNER_PASSWORD OWNER_PASSWORD_CONFIRM
    fi
  fi
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "cannot verify owner user (database unavailable)"
fi

# --- systemd service -------------------------------------------------------

log "Service fastcatalogd"
HTTP_ADDR="$(get_env FC_HTTP_ADDR || echo 127.0.0.1:8080)"

service_healthy() {
  curl -fsS --max-time 5 "http://${HTTP_ADDR}/healthz" >/dev/null 2>&1 \
    && curl -fsS --max-time 5 "http://${HTTP_ADDR}/readyz" >/dev/null 2>&1
}

if [[ "$CHECK_ONLY" -eq 1 ]]; then
  if systemctl is-enabled --quiet fastcatalogd 2>/dev/null; then
    ok "fastcatalogd is enabled"
  else
    missing "fastcatalogd is not enabled"
  fi
  if systemctl is-active --quiet fastcatalogd 2>/dev/null; then
    ok "fastcatalogd is active"
    if service_healthy; then
      ok "fastcatalogd health checks pass"
    else
      missing "fastcatalogd health checks fail (/healthz or /readyz)"
    fi
  else
    missing "fastcatalogd is not active"
  fi
else
  if [[ "$NEED_DAEMON_RELOAD" -eq 1 ]]; then
    systemctl daemon-reload
    ok "systemd daemon reloaded"
  fi
  if ! systemctl is-enabled --quiet fastcatalogd 2>/dev/null; then
    systemctl enable fastcatalogd >/dev/null
    updated "enabled fastcatalogd"
  else
    ok "fastcatalogd is enabled"
  fi

  if [[ "$NEED_RESTART" -eq 1 ]] || ! systemctl is-active --quiet fastcatalogd 2>/dev/null; then
    if systemctl is-active --quiet fastcatalogd 2>/dev/null; then
      log "Restarting fastcatalogd"
      systemctl restart fastcatalogd
      updated "restarted fastcatalogd"
    else
      log "Starting fastcatalogd"
      systemctl start fastcatalogd
      updated "started fastcatalogd"
    fi
  else
    ok "fastcatalogd already running with current files"
  fi

  healthy=0
  for _ in {1..20}; do
    if service_healthy; then
      healthy=1
      break
    fi
    sleep 1
  done
  if [[ "$healthy" -ne 1 ]]; then
    log "Health check failed; restarting fastcatalogd once"
    systemctl restart fastcatalogd
    updated "restarted fastcatalogd after failed health check"
    for _ in {1..20}; do
      if service_healthy; then
        healthy=1
        break
      fi
      sleep 1
    done
  fi
  if [[ "$healthy" -ne 1 ]]; then
    journalctl -u fastcatalogd -n 40 --no-pager >&2 || true
    die "fastcatalogd failed its health check"
  fi
  ok "fastcatalogd is healthy"
fi

# --- nginx -----------------------------------------------------------------

log "Nginx site for ${DOMAIN}"
TMP_NGINX="$(mktemp)"
TMP_NGINX_TLS="$(mktemp)"
TMP_FILES+=("$TMP_NGINX" "$TMP_NGINX_TLS")
sed -E "s|server_name [A-Za-z0-9.-]+;|server_name ${DOMAIN};|" \
  "${REPO_DIR}/deploy/nginx-fastcatalog.conf" > "$TMP_NGINX"
if [[ -n "$TLS_CERT" ]]; then
  awk -v cert="$TLS_CERT" -v key="$TLS_KEY" '
    /# __FC_TLS_LISTEN__/ {
      print "    listen 443 ssl http2;"
      print "    ssl_certificate " cert ";"
      print "    ssl_certificate_key " key ";"
      next
    }
    { print }
  ' "$TMP_NGINX" > "$TMP_NGINX_TLS"
else
  sed '/# __FC_TLS_LISTEN__/d' "$TMP_NGINX" > "$TMP_NGINX_TLS"
fi
mv "$TMP_NGINX_TLS" "$TMP_NGINX"

NGINX_CHANGED=0
if [[ -f "$SITE_AVAILABLE" ]] && cmp -s "$TMP_NGINX" "$SITE_AVAILABLE"; then
  ok "nginx site config matches ${DOMAIN}"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  if [[ -f "$SITE_AVAILABLE" ]]; then missing "nginx site config is outdated"; else missing "nginx site config"; fi
else
  install -m 0644 "$TMP_NGINX" "$SITE_AVAILABLE"
  updated "installed nginx site config for ${DOMAIN}"
  NGINX_CHANGED=1
fi
rm -f "$TMP_NGINX"

if [[ -L "$SITE_ENABLED" && "$(readlink -f "$SITE_ENABLED")" == "$(readlink -f "$SITE_AVAILABLE")" ]]; then
  ok "nginx site is enabled"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "nginx site symlink ${SITE_ENABLED}"
else
  ln -sfn "$SITE_AVAILABLE" "$SITE_ENABLED"
  updated "enabled nginx site"
  NGINX_CHANGED=1
fi

NGINX_CACHE_PARENT=/var/cache/nginx
NGINX_CACHE_DIR=/var/cache/nginx/fastcatalog
if [[ -d "$NGINX_CACHE_DIR" && -w "$NGINX_CACHE_DIR" ]]; then
  ok "nginx cache directory exists"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "nginx cache directory ${NGINX_CACHE_DIR}"
else
  install -d -o www-data -g www-data -m 0755 "$NGINX_CACHE_PARENT"
  install -d -o www-data -g www-data -m 0750 "$NGINX_CACHE_DIR"
  updated "created nginx cache directory ${NGINX_CACHE_DIR}"
fi

if nginx -t >/dev/null 2>&1; then
  ok "nginx config test passes"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "nginx config test fails (run: nginx -t)"
else
  nginx -t
  die "nginx config test failed"
fi

nginx_serves_api() {
  # Verify the *running* nginx serves our site, not a stale config or a
  # conflicting vhost (e.g. the *.sonderbox.cloud catch-all).
  local body
  body="$(curl -sS --max-time 5 -H "Host: ${DOMAIN}" http://127.0.0.1/healthz 2>/dev/null || true)"
  [[ "$body" == *'"status":"ok"'* ]]
}

if [[ "$CHECK_ONLY" -eq 1 ]]; then
  if systemctl is-enabled --quiet nginx 2>/dev/null; then ok "nginx is enabled"; else missing "nginx is not enabled"; fi
  if systemctl is-active --quiet nginx 2>/dev/null; then ok "nginx is active"; else missing "nginx is not active"; fi
  if nginx_serves_api; then
    ok "nginx serves /healthz for ${DOMAIN}"
  else
    missing "nginx is not serving /healthz for ${DOMAIN} on 127.0.0.1 (stale running config or conflicting vhost)"
  fi
else
  if ! systemctl is-enabled --quiet nginx 2>/dev/null; then
    systemctl enable nginx >/dev/null 2>&1 || true
    updated "enabled nginx"
  fi
  if [[ "$NGINX_CHANGED" -eq 1 ]] || ! systemctl is-active --quiet nginx 2>/dev/null || ! nginx_serves_api; then
    systemctl reload-or-restart nginx
    updated "reloaded nginx"
    served=0
    for _ in {1..10}; do
      if nginx_serves_api; then
        served=1
        break
      fi
      sleep 0.5
    done
    if [[ "$served" -ne 1 ]]; then
      log "nginx reload did not activate ${DOMAIN}; restarting nginx"
      systemctl restart nginx
      updated "restarted nginx to activate ${DOMAIN}"
      served=0
      for _ in {1..10}; do
        if nginx_serves_api; then
          served=1
          break
        fi
        sleep 0.5
      done
    fi
    if [[ "$served" -ne 1 ]]; then
      die "nginx reloaded but ${DOMAIN} /healthz on 127.0.0.1 is not answered by fastcatalogd (check conflicting server_name/listen blocks)"
    fi
  else
    ok "nginx already serving ${DOMAIN} with current config"
  fi
fi

# --- nightly backup cron ---------------------------------------------------

log "Nightly backup cron"
TMP_CRON="$(mktemp)"
TMP_FILES+=("$TMP_CRON")
cat > "$TMP_CRON" <<'EOF'
SHELL=/bin/bash
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
15 3 * * * root /bin/bash -c 'set -a; . /etc/fastcatalog/env; set +a; exec /opt/fastcatalog/deploy/backup.sh' >> /var/log/fastcatalog-backup.log 2>&1
EOF

if [[ -f "$CRON_FILE" ]] && cmp -s "$TMP_CRON" "$CRON_FILE"; then
  ok "backup cron installed"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  if [[ -f "$CRON_FILE" ]]; then missing "backup cron is outdated"; else missing "backup cron ${CRON_FILE}"; fi
else
  install -m 0644 "$TMP_CRON" "$CRON_FILE"
  updated "installed backup cron"
fi
rm -f "$TMP_CRON"

if [[ -f /var/log/fastcatalog-backup.log ]]; then
  ok "backup log exists"
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  missing "backup log /var/log/fastcatalog-backup.log"
else
  touch /var/log/fastcatalog-backup.log
  updated "created backup log"
fi

CRON_SVC=""
for svc in cron cronie crond; do
  # Avoid piping into an early-exiting grep under pipefail: consume systemctl's
  # full output in awk, then fall back to the unit file locations.
  unit_name="$(systemctl list-unit-files --no-legend --plain "${svc}.service" 2>/dev/null \
    | awk -v s="${svc}.service" '$1 == s { found = 1 } END { if (found) print s }' || true)"
  if [[ "$unit_name" == "${svc}.service" ]] \
    || systemctl cat "${svc}.service" >/dev/null 2>&1 \
    || [[ -f "/etc/systemd/system/${svc}.service" \
       || -f "/usr/lib/systemd/system/${svc}.service" \
       || -f "/lib/systemd/system/${svc}.service" ]]; then
    CRON_SVC="$svc"
    break
  fi
done
if [[ -z "$CRON_SVC" ]]; then
  if [[ "$CHECK_ONLY" -eq 1 ]]; then
    missing "cron service not found"
  else
    warn "no cron service unit found; backup cron file installed but scheduler not verified"
  fi
elif [[ "$CHECK_ONLY" -eq 1 ]]; then
  if systemctl is-enabled --quiet "$CRON_SVC" 2>/dev/null && systemctl is-active --quiet "$CRON_SVC" 2>/dev/null; then
    ok "${CRON_SVC} is enabled and active"
  else
    missing "${CRON_SVC} is not enabled/active"
  fi
else
  if ! systemctl is-enabled --quiet "$CRON_SVC" 2>/dev/null; then
    systemctl enable "$CRON_SVC" >/dev/null 2>&1 || true
    updated "enabled ${CRON_SVC}"
  fi
  if ! systemctl is-active --quiet "$CRON_SVC" 2>/dev/null; then
    systemctl start "$CRON_SVC"
    updated "started ${CRON_SVC}"
  else
    ok "${CRON_SVC} is running"
  fi
fi

# --- summary ---------------------------------------------------------------

if [[ "$CHECK_ONLY" -eq 1 ]]; then
  if [[ "$MISSING" -eq 0 ]]; then
    printf '\n\033[1;32mVerification passed:\033[0m all required steps are complete.\n'
    exit 0
  fi
  printf '\n\033[1;33mVerification found %s missing/outdated item(s).\033[0m Re-run without --check to fix.\n' "$MISSING"
  exit 1
fi

printf '\n\033[1;32mSetup complete.\033[0m %s change(s) applied.\n' "$CHANGED"
cat <<EOF
  API:        http://${HTTP_ADDR} (behind nginx for ${DOMAIN})
  Health:     curl -s http://${HTTP_ADDR}/healthz && curl -s http://${HTTP_ADDR}/readyz
  Logs:       journalctl -u fastcatalogd -f
  Env:        ${ENV_FILE} (0600 root)
  Backups:    ${CRON_FILE} -> ${STATE_ROOT}/backups

Next manual steps (optional):
  - If the deploy log warned that no active storefront token exists, create one and store it
    in the Netlify server env as FC_API_APP_TOKEN (or reuse FC_API_TOKEN after `api-token grant`).
  - Point DNS at the VPS through Cloudflare (TLS terminates there; nginx listens on 80).
  - Firestore data import: snapshot + fastcatalog-migrate inspect/plan/apply/verify.
  - Sheet import: set FC_SHEET_ID and FC_GOOGLE_CREDENTIALS_FILE in ${ENV_FILE}, then restart fastcatalogd.
  - Astro storefront on this box: deploy web/, enable fastcatalog-astro.service, uncomment the
    upstream in the nginx site.
  - Cloudflare purge: add FC_CLOUDFLARE_ZONE_ID and FC_CLOUDFLARE_API_TOKEN to ${ENV_FILE}.
  - Off-box backups: install rclone and set FC_BACKUP_REMOTE in ${ENV_FILE}.
  - Restore drill: schedule deploy/restore-drill.sh with FC_SCRATCH_URL and FC_SNAPSHOT.

EOF
