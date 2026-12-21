# Plan: Go API + PostgreSQL migration

> **Refactor note (2026-11-07):** the API now follows
> `docs/plan-api-refactor.md` and the package layout in
> `docs/architecture.md`. The wire contract is `docs/openapi.yaml`; quality gates
> are `make ci` (format, vet, lint, race tests, vulnerabilities, coverage). Items
> below marked as future/non-goal (catalog delta, client-side folio block,
> automatic skew flag, facturador outbox) were not built.

## Spec

Replace Firestore with PostgreSQL and make a Go service (`fastcatalogd`) the only
backend for the storefront, admin and biller, so that Astro SSR runs on the same VPS
behind nginx and reads/writes through the API over loopback. GitHub Actions keeps
CI/CD and stops being the runtime scheduler: the Go scheduler and a Postgres job
queue take over the Sheet import, image optimization, Google health probes and the
LLM description queue, invoking the existing Node scripts as workers instead of
rewriting them.

Assumptions: tenant #1 is `fenixsoft` and only tenant #1 is provisioned, but every
table and query is tenant-scoped; the Sheet stays the volatile catalog input while
Postgres is the durable record; Drive stays the image origin with unchanged URLs;
the biller must keep selling offline for hours using leased folio ranges; money is
integer minor units with a rate snapshot per invoice; the invoice is an internal
receipt, not a fiscal document; cutover is a 30–60 minute freeze at night.
Out of scope: self-serve tenant onboarding, Excel/manual source adapters, public
keyed API, image CDN, fiscal invoicing, real-time push, server-side search, RLS as an
enforced boundary. Test mode: TDD — every phase writes its own tests and ends with a
gate.

Design reference: `docs/architecture.md`.

Phases 1–7 and the API half of phase 8 live in this repository. The storefront
phases (the Astro read path, the admin panel migration, the VPS switch) and the
production cutover are executed in the web repository (`fast-catalog`), whose
`docs/api-integration.md` documents the contract.

## Phase 1: Schema, migrations and test harness

- [x] Create `go.mod`, `cmd/fastcatalogd`, `cmd/fastcatalog-migrate`, `internal/…`, `migrations/`, `Makefile` with `build`, `test`, `migrate-up`, `lint`
- [x] Add `internal/config` with fail-fast env validation and a documented `.env.example` (names only, no real values)
- [x] Write `migrations/0001_init.sql` for every table in the architecture doc, with tenant-leading composite indexes and `ON DELETE RESTRICT` foreign keys
- [x] Write `migrations/0002_catalog_version.sql` for `catalog_version`, the bump function and the `pg_notify` trigger
- [x] Seed tenant #1 (`fenixsoft`) and its default settings in a seed migration
- [x] Add `internal/db` with a `pgx` pool, a transaction helper that always sets the tenant, and a query-count hook for tests
- [x] Add a test harness that provisions a scratch database from `TEST_DATABASE_URL`, runs migrations, and truncates between tests
- [x] Inventory the 18 `src/pages/api/admin/*` handlers and record the old-path → `/v1` mapping in `docs/agent/API-MAP.md`
- [x] **Test:** schema test asserts every tenant-owned table has `tenant_id`, a tenant-leading index and no cascading delete
- [x] **Test:** migration test runs `up` then `down` then `up` on a fresh database
- [x] **Test:** repository-query guard test fails when a `SELECT` against a tenant table omits `tenant_id`
- [x] **Gate:** `go test ./...` is green on a fresh scratch database, and `fastcatalog-migrate up`/`down`/`up` completes without error

## Phase 2: Migrator against a Firestore snapshot

- [x] Implement `tools/firestore-snapshot.ts`: one read-only pass over every collection, NDJSON per collection, resumable cursor, manifest with counts and hashes
- [x] Implement `fastcatalog-migrate inspect` over the snapshot: per-collection counts, field shapes, hashes, stale references, folio gaps
- [x] Implement the snapshot reader with a fixture committed under `testdata/snapshot/`
- [x] Implement `plan`: dry-run mapping into the relational schema, printing unresolved rows and a summary, writing nothing
- [x] Implement `apply` in dependency order with idempotent upserts keyed by `legacy_id`, recording each run in `migration_runs`
- [x] Implement `verify`: counts, `sum(quantity)`, `sum(invoice.total)`, folio set, expected orphan lines, settings sections
- [x] Implement `delta` to apply records changed after the snapshot (re-read + diff)
- [x] **Test:** fixture snapshot migrates to an exact expected row set (golden counts per table)
- [x] **Test:** `verify` fails on a quantity drift
- [x] **Test:** running `apply` twice produces identical rows and no new `legacy_id` duplicates
- [x] **Test:** dry run leaves no rows behind
- [x] **Test:** `delta` retires a vanished product and restores it when it reappears
- [x] **Gate:** `apply` + `verify` pass against the real 532-document snapshot (245 products, 10 invoices, 6 movements, 2 clients), a second `apply` changes no counts, and `delta` applies a changed document without duplicating rows

## Phase 3: Auth, tenancy and RBAC

- [x] Implement `users`, `sessions`, `devices`, `device_tokens`, the `api_tokens` table and argon2id hashing
- [x] Implement `POST /v1/auth/login`, `/logout`, `GET /v1/auth/me` with a httpOnly, Secure, SameSite=Lax cookie and token rotation in the service
- [x] Implement tenant resolution middleware (session → tenant; `X-Tenant` ignored) and a repository helper that injects `tenant_id`
- [x] Implement role middleware for `owner`, `admin`, `cashier`, `viewer` and per-resource checks
- [x] Implement `fastcatalog-migrate bootstrap --tenant fenixsoft --email …` to create the tenant owner
- [x] Implement login rate limiting and CSRF origin checks on cookie-authenticated writes
- [ ] Delete the shared-password path and the two unauthenticated write routes (`update-product-image`, `update-tenant-settings`) once their replacements exist — tracked with the Astro cutover in Phase 8
- [x] **Test:** 401/403 matrix across every route group and role
- [x] **Test:** tenant-isolation test proves a session for tenant A cannot read or write tenant B rows
- [x] **Test:** cookie flags, session expiry and rotation are asserted, and a replayed old session token is rejected
- [x] **Gate:** `go test ./internal/auth/... ./internal/httpapi/...` is green and the 401/403 matrix covers every registered route

## Phase 4: Public read API and the cache

- [x] Implement the per-tenant storefront projection and the in-process snapshot cache
- [x] Implement `LISTEN catalog_changed` with lazy rebuild and a 60 s safety TTL
- [x] Implement `GET /v1/public/{tenant,catalog,catalog/{sku},categories,version}` with cursor pagination and a storefront-only field set (no supplier or cost fields)
- [x] Implement `ETag` from `catalog_version` and `Cache-Control: public, s-maxage=60, stale-while-revalidate=600`
- [x] Implement `GET /healthz`, `/readyz` and `/metrics` (Prometheus text, no dependency)
- [x] **Test:** response-shape tests for each public endpoint
- [x] **Test:** `ETag` round trip returns 304, and a catalog write bumps the version and invalidates the snapshot
- [x] **Test:** query-count assertion proves a public request issues zero queries while the snapshot is warm
- [ ] **Test:** benchmark asserts p95 under 20 ms for a 240-product catalog on loopback
- [x] **Gate:** `go test ./internal/catalog/... ./internal/httpapi/...` is green, including the 304 and zero-query assertions

## Phase 5: Writes — stock, invoices, folios, clients

- [x] Implement the stock ledger: movement insert + projection update in one transaction, `external_ref` uniqueness, negative stock allowed
- [x] Implement the nightly reconciliation job that compares `products.quantity` with the ledger and reports drift
- [x] Implement product write endpoints: create, update, retire, price change with a `price_changes` row, manual stock adjust
- [x] Implement clients CRUD with normalized `id_number` uniqueness
- [x] Implement `POST /v1/invoices` (online) with idempotency, line snapshots, rate snapshot and folio validation
- [x] Implement `POST /v1/invoices/{id}/void` with compensating stock movements
- [x] Implement `POST /v1/folios/lease` and `/v1/folios/return` with range accounting and expiry reclaim
- [x] Implement `audit_log` writes for every money or stock mutation
- [x] **Test:** ledger test asserts `sum(movements.delta) == products.quantity` across a sequence of movements
- [x] **Test:** 20 concurrent invoice creations produce unique folios, consistent stock and no deadlocks
- [x] **Test:** replaying the same idempotency key returns the original invoice and creates no second movement
- [x] **Test:** void restores stock exactly and cannot be applied twice
- [x] **Gate:** `go test ./internal/billing/... ./internal/stock/...` is green, including the concurrency and idempotency tests

## Phase 6: Offline sync protocol

- [x] Implement `POST /v1/auth/device/register` returning device id, 30-day token and a leased folio range
- [x] Implement `POST /v1/sync/batch` with per-item transactions and `accepted | duplicate | folio_conflict | rejected` results
- [x] Implement `GET /v1/sync/catalog-snapshot` returning the full catalog with the version and a weak ETag; `/v1/sync/catalog` remains a deprecated alias (a `since` diff and tombstones are a documented non-goal at 245 products)
- [x] Implement `POST /v1/sync/heartbeat` recording `last_seen_at`
- [x] Record clock skew on every invoice (the automatic 72 h flag is not implemented)
- [x] Implement oversell handling: accept, allow negative stock, set `oversold`
- [x] Implement folio-range top-up via `/v1/folios/lease` (the client-side hard block is not implemented)
- [ ] Port the facturador's outbox to the batch endpoint behind a feature flag (non-goal in this repository)
- [x] **Test:** two offline devices both sync; both invoices exist, stock is negative and the second is flagged
- [x] **Test:** batch replay is fully idempotent
- [x] **Test:** a folio outside the device's leased range is rejected as `folio_conflict`, and two devices never receive overlapping ranges
- [ ] **Test:** clock skew beyond 72 h and an exhausted range produce the documented error code
- [x] **Gate:** `go test ./internal/httpapi/...` is green and the two-device simulation reports zero folio collisions

## Phase 7: Job queue, scheduler and Node workers

- [x] Implement the `jobs` queue with `FOR UPDATE SKIP LOCKED`, leases with renewal, backoff and dead-letter
- [x] Implement `job_schedules` with cron evaluation in `America/Caracas` and seed the tenant #1 schedules
- [x] Implement the Node worker adapter (`--payload` file in, JSON stdout out, timeout, captured stderr)
- [x] Port the Sheet importer to Go with `sync_runs`/`source_snapshots`, retire-not-delete and the circuit breaker (`FC_IMPORT_MIN_ROWS`, `FC_IMPORT_MAX_DROP_PCT`)
- [ ] Implement the debounced Sheet `CANTIDAD` write-back job behind `FC_SHEET_WRITE_ENABLED`, default off
- [x] Wire `optimize-images`, `google-health` and the listing queue through the adapter
- [x] Implement `cache.purge` (in-process plus Cloudflare tag purge) and `stock.reconcile` jobs
- [x] Implement the `folios.reclaim` job for expired device leases
- [x] Implement `/v1/jobs` inspection endpoints and the `GET /v1/sync/status` drift report
- [x] **Test:** five failures land in `dead` with the error preserved, and a transient failure is retried with backoff
- [x] **Test:** a truncated-sheet fixture trips the breaker, changes no product and exits cleanly
- [ ] **Test:** a subprocess that hangs is killed at its timeout and recorded as failed
- [x] **Test:** a missing row marks `missing_from_source` and never deletes the product
- [x] **Gate:** `go test ./internal/jobs/... ./internal/source/...` is green and the scheduler test proves it initialises without firing, then fires when due

## Phase 8: Astro on the VPS through the API

- [x] Replace the Firestore read source with an API client (kept the `firestore-rest.ts` path so pages and islands did not change; no zod layer yet)
- [x] Storefront pages and islands read through `/v1/public/*` — verified live: home, product, sitemap, llms.txt
- [ ] Migrate the admin write routes (`firestore-admin.ts` callers) — the Go write API exists and is tested, the panel still uses Firestore
- [ ] Switch `astro.config.mjs` to `output: 'server'` with `@astrojs/node` (deferred to the VPS cutover; Netlify still builds)
- [x] Add the `fastcatalog-astro` systemd unit and the nginx server block with `/v1/` → Go and a `proxy_cache` zone for `/v1/public/`
- [x] Keep `sitemap.xml`, `llms.txt`, `.well-known/*` and JSON-LD output unchanged, now sourced from the API
- [ ] Add Cloudflare cache rules and the purge token wiring
- [ ] **Test:** contract tests validate every API response Astro consumes against a zod schema
- [x] **Test:** a guard test fails if the read path imports firebase or firestore
- [x] **Test:** e2e smoke covers home, product, sitemap and llms.txt against the API
- [x] **Gate:** `pnpm build` and the vitest suite pass, and the warm-cache path is asserted in the Go tests

## Phase 9: Cutover

- [x] Write the cutover runbook: freeze window, comms, commands, verification, rollback (`deploy/README.md`)
- [ ] Rehearse on a copy of production: freeze, delta, verify, flip, roll back
- [ ] Take a pre-apply `pg_dump` and tag the previous Astro release as the rollback artifact
- [ ] Execute the freeze: biller offline or idle, admin read-only, run `delta`, run `verify`
- [ ] Flip nginx, set Firestore to read-only, watch error rate, queue depth and oversold count for 24 h
- [ ] **Test:** the rehearsal produces zero diff between Firestore and Postgres for counts, sums and folios
- [ ] **Test:** the rollback drill restores the previous system from the dump and the tagged release
- [ ] **Gate:** 24 h after cutover, Firestore has received zero writes, invoice count and totals match, and no 5xx spike is recorded

## Phase 10: Decommission and operations

- [x] Add `deploy/backup.sh`: nightly `pg_dump -Fc`, retention, optional object-storage upload
- [x] Add `deploy/restore-drill.sh`: restore into a scratch database and run `fastcatalog-migrate verify`
- [ ] Install the cron entries and the alerting (5xx rate, queue depth, dead jobs, sync failures, oversold)
- [ ] Remove Firebase dependencies, credentials, rules and the `firebase*` packages from the tree
- [ ] Delete the three workflow crons and the two Netlify functions, leaving `ci.yml` as CI/CD only
- [ ] Update `AGENTS.md`, `docs/agent/FACTURADOR.md` and the README with the new topology and commands
- [ ] **Test:** restore drill brings a scratch database up from the latest dump and passes `fastcatalog-migrate verify`
- [ ] **Test:** killing `fastcatalogd` fires the alert within one check interval
- [ ] **Gate:** a restore from backup into a scratch database succeeds, the alert fires on a killed API, and no `firebase` import remains in the repo
