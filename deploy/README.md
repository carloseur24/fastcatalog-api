# Deployment

The API is one static binary behind nginx. PostgreSQL is the existing cluster on
the VPS, with a dedicated database and role. Astro stays on Netlify until the
cutover; after that it runs on the same box behind the same nginx.

```
/opt/fastcatalog/
  bin/fastcatalogd
  bin/fastcatalog-migrate
  scripts/            # legacy Node adapter scripts (listing.generate only)
  docs/
  web/                # Astro standalone build, only after cutover
/etc/fastcatalog/
  env                 # 0600
  google-service-account.json
/var/lib/fastcatalog/
  backups/
  snapshot/           # Firestore snapshot used by verify
```

## First deploy

The assisted path is `deploy/vps-setup.sh` (root, idempotent, Debian/Ubuntu):

```sh
# from a checkout on the VPS, after `make build` (or with Go installed there)
sudo bash deploy/vps-setup.sh --domain api.example.com --owner-email owner@example.com
# non-interactive (e.g. first bootstrap in CI, password passed via env):
sudo FC_BOOTSTRAP_PASSWORD='…' bash deploy/vps-setup.sh \
  --domain api.example.com --owner-email owner@example.com --non-interactive
```

It installs packages and PostgreSQL 16, creates `fastcatalog_app`/`fastcatalog`,
the `fastcatalog` user and directories, installs the binaries, writes
`/etc/fastcatalog/env` (0600), runs migrations, bootstraps the owner, enables
`fastcatalogd`, installs the nginx site and the nightly backup cron. It skips
optional pieces (Firestore import, Sheet credentials, Astro, Cloudflare purge,
restore drill, rclone) and preserves an existing env file and owner user.

**HTTPS origin (Cloudflare Full mode):** by default the nginx site only listens
on port 80 (Cloudflare Flexible). If Cloudflare connects to the origin on 443
(Full / Full strict), pass the origin certificate and key once; their paths are
persisted in `/etc/fastcatalog/env` as `FC_TLS_CERT` / `FC_TLS_KEY` so later
deploys keep the 443 listener:

```sh
sudo bash deploy/vps-setup.sh \
  --domain api-fastcatalog.sonderbox.cloud \
  --owner-email owner@example.com \
  --tls-cert /etc/ssl/sonderbox.cloud.pem \
  --tls-key /etc/ssl/sonderbox.cloud.key
```

Manual equivalent:

```sh
# 1. Database (run as a role that can create databases, once)
createdb -O fastcatalog_app fastcatalog

# 2. Schema
sudo -u fastcatalog /opt/fastcatalog/bin/fastcatalog-migrate up

# 3. Tenant + owner
sudo -u fastcatalog env FC_BOOTSTRAP_PASSWORD='…' \
  /opt/fastcatalog/bin/fastcatalog-migrate bootstrap \
  --tenant fenixsoft --email owner@example.com --name Owner --role owner

# 3b. Storefront server-to-server token (shown once; store it in the Astro
#     server env as FC_API_APP_TOKEN, never as a PUBLIC_* variable)
sudo -u fastcatalog /opt/fastcatalog/bin/fastcatalog-migrate api-token create \
  --tenant fenixsoft --name storefront --scopes short-links:write
# Rotate later with the same command name `rotate`; the old secret stops at once.
# If the storefront already has a `storefront` token (e.g. FC_API_TOKEN for the
# product mirror), `api-token grant --name storefront --scopes short-links:write`
# adds the scope while keeping the existing secret. The deploy workflow runs
# this grant and writes FC_SHORT_BASE_URL (default: the storefront origin)
# automatically, so merging the short-link PR needs no VPS edit.

# 4. Service
sudo systemctl daemon-reload
sudo systemctl enable --now fastcatalogd
curl -s localhost:8080/healthz
curl -s localhost:8080/readyz

# 5. nginx
sudo cp deploy/nginx-fastcatalog.conf /etc/nginx/sites-available/fastcatalog
sudo ln -sf /etc/nginx/sites-available/fastcatalog /etc/nginx/sites-enabled/fastcatalog
sudo nginx -t && sudo systemctl reload nginx
```

## One-off Firestore import

Firebase is a **migration source only**: the Go API has no Firebase/Firestore
dependency and never reads it at runtime. After the import the catalog flows
from PostgreSQL (writes/admin) and the Sheet importer, and Firestore can stay
read-only and be retired.

`scripts/import-firestore.sh` runs the whole one-off import locally and on the
VPS. Snapshot credentials stay on the machine that runs it — only the NDJSON
snapshot is copied. It reads `FIRESTORE_PROJECT_ID`,
`FIRESTORE_CLIENT_EMAIL`, `FIRESTORE_PRIVATE_KEY` from the environment or
auto-discovers an env file in this order: `--env-file`, `FIRESTORE_ENV_FILE`,
`tools/.env`, `./.env`, `../fastcatalog/.env`, `../fast-catalog/.env`:

```sh
# full flow: snapshot locally, validate, rsync, inspect -> apply -> verify
VPS_HOST=104.207.82.39 VPS_PORT=2222 VPS_USER=user \
  ./scripts/import-firestore.sh
# snapshot only (validate counts, no VPS access)
./scripts/import-firestore.sh --local-only
# re-run the VPS import with an existing snapshot
./scripts/import-firestore.sh --skip-snapshot
# resume an interrupted snapshot
./scripts/import-firestore.sh --resume
```

The script validates the manifest (all collections complete, non-empty
catalog), takes a `pg_dump` of the current database into
`/var/lib/fastcatalog/backups/pre-import-*.dump`, installs the snapshot at
`/var/lib/fastcatalog/snapshot`, and runs `inspect`, `apply` and `verify` as
`fastcatalog`. `verify` must pass; `apply` is idempotent. Snapshot generation
can take a while and uses Firestore reads — `--resume` continues from the last
document id.

## Sheet synchronization

The Go API scheduler owns the recurring Sheet → PostgreSQL import. Migration
`0006` seeds `sheet.import` on Mon–Fri at 08, 11, 14, 17 and 20
`America/Caracas`; the worker reads the Sheet read-only, upserts Sheet-owned
product fields, writes stock movements for quantity deltas, retires missing
products as `missing_from_source`, and guards against truncated reads with
`FC_IMPORT_MIN_ROWS` / `FC_IMPORT_MAX_DROP_PCT`. Every run is recorded in
`sync_runs` and exposed by `GET /v1/sync/status`. `FC_SHEET_WRITE_ENABLED` stays
`false` (no write-back to the Sheet).

`scripts/configure-sheet-sync.sh` configures the VPS from the local storefront
`.env` in one shot: it builds the service-account JSON locally, uploads it to
`/etc/fastcatalog/google-service-account.json` (0640 root:fastcatalog), writes
`FC_SHEET_ID`, `FC_SHEET_RANGE` and `FC_GOOGLE_CREDENTIALS_FILE` into
`/etc/fastcatalog/env`, restarts `fastcatalogd` and triggers a `sheet.import`
job through the API (reusing an already queued/running import instead of
creating a duplicate):

```sh
# reads SHEET_ID, SHEET_RANGE, GOOGLE_SERVICE_ACCOUNT_EMAIL/PRIVATE_KEY from
# ../fastcatalog/.env (or pass --env-file <path>)
VPS_HOST=104.207.82.39 VPS_PORT=2222 VPS_USER=user \
  FC_OWNER_EMAIL=owner@example.com ./scripts/configure-sheet-sync.sh

# validate the local env without touching the VPS
./scripts/configure-sheet-sync.sh --validate-only
# configure only, trigger later
./scripts/configure-sheet-sync.sh --skip-trigger
```

The owner password for the API login is prompted hidden (or
`FC_OWNER_PASSWORD` for non-interactive runs). This replaces the temporary
GitHub Actions `import-sheets.yml` schedule that wrote Sheet changes to
Firestore.

### Go workers (`images.optimize`, `google.health`)

The scheduler also owns `google-health` (daily 07:00) and `optimize-images`
(weekdays 08:30, 11:30, 14:30, 17:30, 20:30 America/Caracas). Both run in
process inside `fastcatalogd` (`internal/workers`) — no Node runtime, native
sharp binary, or `node_modules` on the VPS.

Required keys in `/etc/fastcatalog/env` (0600 root):

- `GOOGLE_OAUTH_CLIENT_ID`, `GOOGLE_OAUTH_CLIENT_SECRET`,
  `GOOGLE_OAUTH_REFRESH_TOKEN` — catalog owner; `images.optimize` in apply mode
  requires OAuth because a service account has no Drive storage quota.
- `GOOGLE_SERVICE_ACCOUNT_EMAIL`, `GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY` — used
  for the read-only Sheet probe and dry-run Drive reads.
- `GOOGLE_DRIVE_CATALOG_FOLDER_ID`, optional `GOOGLE_DRIVE_BILLS_FOLDER_ID`
  (defaults to the production bills folder), `SHEET_ID`, `SHEET_RANGE`.
- `FC_API_URL=http://127.0.0.1:8080`,
  `IMAGE_OPTIMIZATION_MANIFEST=/var/lib/fastcatalog/image-optimization.csv`.

`images.optimize` runs in apply mode by default when enqueued as a job
(`payload {\"apply\":false}` for a dry run); it maps manifest SKUs from the Go
API public catalog and writes only `_optimized/` renditions. `google.health` is
read-only (`files.get` + `values.get`). Both use pure-Go image processing and
Google REST calls, so the old CPU-only VPS does not need x86-64-v2 or Node.

## CI/CD

`.github/workflows/ci.yml` runs the Go quality gates (`make ci`). `deploy.yml`
builds the binaries, rsyncs the tree to `/opt/fastcatalog/src`, and runs
`deploy/vps-setup.sh --non-interactive` on the VPS after CI succeeds on `main`
(or manually via `workflow_dispatch`). Required secrets: `VPS_HOST`, `VPS_USER`
(sudo-capable), `VPS_SSH_KEY`. Optional: `VPS_DOMAIN` (default
`api-fastcatalog.sonderbox.cloud`), `VPS_PORT` (22), `VPS_TENANT` (fenixsoft),
and for the very first deploy only `VPS_OWNER_EMAIL`, `VPS_OWNER_NAME` and
`VPS_BOOTSTRAP_PASSWORD` (the script skips owner bootstrap once an active owner
exists; `--owner-email` is optional and defaults to checking that some owner
exists).

Verify an existing setup without changing anything:

```sh
sudo bash deploy/vps-setup.sh --check \
  --domain api-fastcatalog.sonderbox.cloud --owner-email owner@example.com
```

It prints `[ok]`, `[missing]` or `[updated]` per step and exits non-zero when
anything is missing/outdated. A normal run only touches missing/outdated pieces
(apt only installs missing packages, services restart only when binaries, unit
or env changed).

Manual deploy over SSH after a green build: `rsync` the binaries, run
`fastcatalog-migrate up` (it takes an advisory lock), then
`systemctl restart fastcatalogd`. Never copy `env` or credentials into the repo.

## Cutover runbook

Preconditions: a second snapshot exists, `verify` passes on a rehearsal
database, and the biller is idle or offline.

1. Announce the window (30–60 min, night).
2. Freeze writes: stop the admin/biller (or take the app read-only).
3. `tsx --env-file=.env tools/firestore-snapshot.ts --out /var/lib/fastcatalog/snapshot-2`
4. `fastcatalog-migrate delta --snapshot /var/lib/fastcatalog/snapshot-2`
5. `fastcatalog-migrate verify --snapshot /var/lib/fastcatalog/snapshot-2` → must pass.
6. `pg_dump -Fc` to the backup directory (rollback artifact).
7. Flip nginx: point the storefront at the VPS (or switch Astro to
   `@astrojs/node` and enable `fastcatalog-astro.service`).
8. Set Firestore to read-only; keep it for 30 days.
9. Watch: 5xx rate, `jobs` depth, `sync_runs`, `oversold` count.

## Rollback

- Restore the pre-cutover dump into `fastcatalog`.
- Point DNS/nginx back at the previous Astro release.
- Firestore was never written after the freeze, so the old system is intact.

## What is not automated yet

- Cloudflare tag purge: the API invalidates its own cache and sends
  `s-maxage`/`stale-while-revalidate`; a purge call needs `CF_ZONE_ID` and
  `CF_API_TOKEN` and is a five-line job handler.
- Sheet `CANTIDAD` write-back: deliberately disabled (`FC_SHEET_WRITE_ENABLED`).
- Admin write routes in Astro still call Firestore; the Go write API exists and is
  tested, but the panel has not been pointed at it yet.
