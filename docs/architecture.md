# Fast Catalog — Go API + PostgreSQL architecture

Status: implemented through phase 8 of the plan. The Go API, the schema, the
migrator and the storefront read path are in place and tested; the production
cutover (phase 9) and the Firebase decommission (phase 10) are pending because
they need the VPS, DNS and the owner's freeze window.
Companion plan: `docs/plan.md`.

## 1. Scope

**What changes**

- Firestore is replaced by PostgreSQL on the existing VPS cluster.
- A Go service (`fastcatalogd`) becomes the only backend: HTTP API, authentication,
  caching, scheduling and job execution.
- Astro SSR moves onto the same VPS and reads/writes exclusively through the Go API.
- GitHub Actions keeps CI/CD. It stops being the runtime scheduler.

**What does not change**

- The Google Sheet stays the volatile input for catalog master data.
- The Drive tree stays the binary store; storefront image URLs stay as they are.
- The admin UI, storefront UI, facturador UX, folio semantics, PDF generation and
  the Node scripts' behaviour stay as they are.
- No image CDN, no public keyed API, no fiscal invoicing, no self-serve tenant
  onboarding in this phase.

## 2. Decisions

| #   | Decision                                                             | Consequence                                                                                    |
| --- | -------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| 1   | Postgres is the durable record; the Sheet is a volatile source       | Importer never deletes on absence; it retires and quarantines                                  |
| 2   | Product identity is owned by our layer, not the Sheet                | IDs minted in Go; invoice lines snapshot sku/name/price; products retire, never cascade-delete |
| 3   | Tenant #1 is `fenixsoft`; every table is tenant-scoped               | Shared schema + `tenant_id`; settings live in the DB, not env                                  |
| 4   | Source adapters: `google_sheets` now; `excel_upload`, `manual` later | Ingestion is an interface, not a hardcoded Sheets job                                          |
| 5   | Astro SSR runs on the same VPS behind nginx                          | API calls over loopback, no cross-network hop                                                  |
| 6   | Folios are leased in ranges per registered device                    | Offline billing cannot collide; unused folios returned on sync                                 |
| 7   | Money is integer minor units + rate snapshot per invoice             | No float drift; a reprinted bill keeps its rate                                                |
| 8   | Go orchestrates; remaining Node scripts stay                         | `images.optimize` and `google.health` run natively in Go; other queue rows keep the Node adapter |
| 9   | Offline oversell is accepted and flagged                             | Ledger stays truthful; owner gets an alert                                                     |
| 10  | Internal API only in phase 1                                         | No API keys, quotas or public contract to defend                                               |
| 11  | Drive hotlinks stay                                                  | No media work in this phase; URLs unchanged                                                    |
| 12  | Individual users + registered devices                                | Real `actor` in the ledger; RBAC per tenant                                                    |
| 13  | Cloudflare in front; nginx caches; Go caches in-process              | Three layers, each with a distinct job                                                         |
| 14  | Internal receipts, not fiscal invoices                               | No control numbers, no immutability guarantees beyond the ledger                               |
| 15  | Short cutover freeze (30–60 min at night)                            | One-shot migrator + delta run; rollback = restore + revert deploy                              |
| 16  | Deployment: GitHub Actions → SSH → systemd; nginx in front           | No Docker on the VPS; Postgres is the existing shared cluster                                  |

## 3. Current state (evidence)

| Area           | Today                                                                                                      | Where                                                                      |
| -------------- | ---------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------- |
| Catalog reads  | Raw Firestore REST with a public API key, from browser and SSR                                             | `src/lib/firestore-rest.ts:5-7`                                            |
| Catalog writes | Service-account REST                                                                                       | `src/lib/firestore-admin.ts:35-63`                                         |
| Grid           | Fetches the entire catalog per session, filters client-side                                                | `src/components/CatalogGrid.tsx:138-146`                                   |
| Admin          | Loads the whole catalog                                                                                    | `src/components/AdminPanel.tsx:39`                                         |
| Biller         | Pulls all products, all invoices, up to 1000 clients, filters in memory                                    | `src/pages/api/admin/products.ts:42`, `invoices.ts:52-58`, `clients.ts:56` |
| Stock          | Per invoice line: ledger claim → Sheet `CANTIDAD` → Firestore, and re-reads the whole Sheet range per line | `src/lib/stock-apply.ts:161-196`, `:168`                                   |
| Import         | Matches by derived SKU, re-keys legacy docs to new UUIDs, deletes orphans                                  | `src/lib/FirestoreClient.ts:106-124`, `ImportOrchestrator.ts:122-148`      |
| Identity       | UUID doc id minted from name+category                                                                      | `src/lib/product-id.ts:1-35`                                               |
| SKU aliases    | Written only by the admin rename route                                                                     | `src/pages/api/admin/product.ts:452`                                       |
| Cache          | In-process product cache 5 min / 24 h stale; sitemap 300 s; no catalog cache headers                       | `src/lib/product-cache.ts:21-22`, `sitemap.xml.ts:8`                       |
| Auth           | Shared password in the browser; server checks `x-admin-password`                                           | `AdminPanel.tsx:71-78`, `src/lib/admin-auth.ts:14-30`                      |
| Open routes    | `update-product-image` and `update-tenant-settings` are unauthenticated                                    | `src/pages/api/update-product-image.ts:71-79`                              |
| Biller storage | localStorage drafts, IndexedDB PDF blobs, local outbox                                                     | `FacturadorTab.tsx:179-187,971`, `bill-store.ts:5-19`                      |
| Folios         | Lowest free 0001–9999, reservation doc, 10-min stale reclaim, delete frees the folio                       | `docs/agent/FACTURADOR.md:36-42`                                           |
| Idempotency    | Invoice doc id = client UUID, `movementId` per line, deterministic PDF filename                            | `invoice-pdf.ts:130-163`                                                   |
| Images         | Drive ids only; `lh3.googleusercontent.com/d/{id}=w{size}`                                                 | `drive-images.ts:56-72`                                                    |
| Crons          | Import 5×/weekday, optimize at :30, health 07:00                                                           | `.github/workflows/*.yml`                                                  |
| Queue          | `jobs` drained hourly and on demand                                                                        | `netlify/functions/process-jobs*.ts`                                       |

## 4. Target topology

```
                        Cloudflare (TLS, cache, WAF)
                                   |
                                  nginx  (VPS, shared with the Laravel apps)
                    ______________|________________
                   |              |                |
        /  → Astro SSR     /v1/ → fastcatalogd    /img, /api/drive-thumbnail
        (node, :4321)      (go, :8080)             → Astro (unchanged)
                   |              |
                   +------ loopback ------+
                                  |
                     PostgreSQL (existing cluster)
                     database `fastcatalog`, role `fastcatalog_app`

        fastcatalogd also runs: scheduler, job workers, cache invalidation
        Go workers: images.optimize + google.health; remaining Node scripts via adapter
```

Astro and Go share the box, so an SSR page pays a loopback round trip (sub-millisecond),
not a WAN hop. That is the entire reason for moving Astro.

## 5. Service layout

```
cmd/
  fastcatalogd/          # api + scheduler + workers
  fastcatalog-migrate/   # inspect | plan | apply | verify | delta
internal/
  config/                # env, validation, fail-fast on missing secrets
  httpapi/               # routes, middleware, problem+json errors, metrics
  auth/                  # argon2id, sessions, device tokens, RBAC, permissions
  auth/postgres/         # session, device and user ports
  audit/                 # append-only mutation audit + paginated reads
  billing/               # invoices, lines, folios, clients, price changes
  billing/postgres/      # invoice/client/folio repository adapter
  catalog/               # storefront projection + snapshot cache
  product/               # product model, validation, service, ports
  product/postgres/      # admin product repository + importer adapter
  settings/              # settings allowlist, role-aware reads, validation
  sync/                  # offline batch protocol
  ops/                   # sync status read model
  stock/                 # ledger, projections, reconciliation
  stock/postgres/        # movement/ledger repository adapter
  source/                # sheet adapter, parser, importer, circuit breaker
  jobs/                  # queue, schedules, node adapter, cloudflare purge
  migrate/               # snapshot reader, mapping, verify, delta
  db/                    # pool, migrations, tenant-scoped query helpers
  platform/              # pg, httpkit, apierr, reqctx, keyset, textutil
migrations/              # embedded SQL, applied by the in-repo runner
tools/                   # firestore-snapshot.ts (migration input)
deploy/                  # nginx, systemd, backup, restore drill
```

Dependencies: `pgx/v5`, `golang.org/x/crypto/argon2`, `google.golang.org/api/sheets`.
Routing uses the Go `http.ServeMux` method/pattern syntax; no framework. No ORM: explicit
SQL, one file per aggregate. Migrations are applied by a ~90-line runner in
`internal/db` (advisory lock + `schema_migrations`), so the build pulls in no
database driver beyond pgx.

## 6. API contract

Base path `/v1`. JSON, `snake_case`, RFC 3339 UTC. IDs are UUIDv7 (time-ordered).
Errors are `application/problem+json` with a stable `code`.

Conventions:

- **Tenant**: every data route uses the authenticated principal's `tenant_id`;
  `X-Tenant` is ignored. Login resolves the tenant by slug and public routes use
  the configured single-tenant slug. Host-based tenant resolution is a non-goal
  until a second public host exists; a mismatched principal is rejected in
  single-tenant mode.
- **Auth**: `fc_session` httpOnly cookie for browsers; `Authorization: Bearer` for
  devices and workers.
- **Idempotency**: `Idempotency-Key` required on every unsafe POST that creates
  money or stock rows.
- **Pagination**: cursor-based (`?cursor=&limit=`), never offset.
- **Caching**: public GETs return `ETag: W/"<catalog_version>"` and
  `Cache-Control: public, s-maxage=60, stale-while-revalidate=600`. The device
  snapshot (`/v1/sync/catalog-snapshot`) returns the same weak ETag and answers
  `If-None-Match` with `304`. Problem responses are always `Cache-Control: no-store`.

Public (anonymous, cacheable):

| Method | Path                              | Purpose                             |
| ------ | --------------------------------- | ----------------------------------- |
| GET    | `/v1/public/tenant`               | storefront settings, theme, contact |
| GET    | `/v1/public/catalog`              | paginated storefront projection     |
| GET    | `/v1/public/catalog/{sku}`        | single product                      |
| GET    | `/v1/public/categories`           | category tree                       |
| GET    | `/v1/public/version`              | `catalog_version` for cheap polling |
| GET    | `/healthz`, `/readyz`, `/metrics` | ops                                 |

Auth:

| Method | Path                       | Purpose                    |
| ------ | -------------------------- | -------------------------- |
| POST   | `/v1/auth/login`           | email + password → session |
| POST   | `/v1/auth/logout`          | revoke session             |
| GET    | `/v1/auth/me`              | user, tenant, role         |
| POST   | `/v1/auth/device/register` | device + folio range lease |

Admin (session + RBAC):

| Method         | Path                                    | Purpose                          |
| -------------- | --------------------------------------- | -------------------------------- |
| GET/POST/PATCH | `/v1/products`, `/v1/products/{id}`     | CRUD; retire, never delete       |
| POST           | `/v1/products/{id}/price`               | price change + history row       |
| POST           | `/v1/products/{id}/stock-adjust`        | manual movement                  |
| GET            | `/v1/stock/movements`                   | ledger query                     |
| GET/POST/PATCH | `/v1/categories`, `/v1/categories/{id}` | category tree                    |
| GET/POST/PATCH | `/v1/clients`, `/v1/clients/{id}`       | clients                          |
| GET            | `/v1/invoices`, `/v1/invoices/{id}`     | list/detail                      |
| POST           | `/v1/invoices`                          | online sale                      |
| POST           | `/v1/invoices/{id}/void`                | void + restock                   |
| POST           | `/v1/folios/lease`, `/v1/folios/return` | range management                 |
| GET/PATCH      | `/v1/settings`                          | tenant settings                  |
| GET            | `/v1/sync/status`                       | last runs, drift, oversold       |
| POST           | `/v1/descriptions/queue`                | replaces the current route       |
| GET/POST       | `/v1/jobs`, `/v1/jobs/{id}`             | queue inspection and manual runs |
| GET            | `/v1/audit`                             | audit log                        |

Offline sync:

| Method | Path                      | Purpose                                   |
| ------ | ------------------------- | ----------------------------------------- |
| POST   | `/v1/sync/batch`                | batched invoices + voids, per-item result |
| GET    | `/v1/sync/catalog-snapshot`     | full catalog snapshot + weak ETag          |
| GET    | `/v1/sync/catalog`              | deprecated alias for the snapshot          |
| POST   | `/v1/sync/heartbeat`            | presence + clock skew measurement          |

The 18 existing `/api/admin/*` handlers are inventoried in Phase 1 and mapped
one-to-one; the route table above is the target, not a guess at the old names.

## 7. Data model

Shared schema, `tenant_id` on every tenant-owned table, composite indexes leading
with `tenant_id`. RLS is deferred (single tenant in practice) but the repository
layer always filters by tenant, and a test asserts it.

| Table                | Key columns                                                                                                                                                                                                                                                                       | Notes                                                                            |
| -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| `tenants`            | `id`, `slug`, `name`, `status`                                                                                                                                                                                                                                                    | tenant #1 = `fenixsoft`                                                          |
| `tenant_settings`    | `tenant_id`, `section`, `value jsonb`, `updated_at`                                                                                                                                                                                                                               | replaces `config/tenant`, `config/admin-settings`                                |
| `users`              | `id`, `tenant_id`, `email`, `password_hash`, `role`, `status`                                                                                                                                                                                                                     | unique `(tenant_id, lower(email))`                                               |
| `sessions`           | `id`, `user_id`, `token_hash`, `expires_at`, `ip`, `user_agent`                                                                                                                                                                                                                   | fixed 12 h TTL; no sliding renewal                                               |
| `devices`            | `id`, `tenant_id`, `user_id`, `name`, `status`, `last_seen_at`                                                                                                                                                                                                                    | registered once                                                                  |
| `device_tokens`      | `device_id`, `token_hash`, `expires_at`, `revoked_at`                                                                                                                                                                                                                             | 30-day TTL for offline                                                           |
| `folio_ranges`       | `tenant_id`, `device_id`, `start_folio`, `end_folio`, `next_folio`, `status`                                                                                                                                                                                                      | lease/return/reclaim                                                             |
| `products`           | `id`, `tenant_id`, `sku`, `name`, `slug`, `category_id`, `status`, `quantity`, `price_ves_minor`, `price_bcv_minor`, `price_usd_minor`, `condition`, `facts`, `listing`, `image_adjustments`, `availability`, `warranty_days`, `entry_date`, `superseded_by_id`, `legacy_id`                                                                                                            | `status` ∈ active, missing_from_source, retired, draft; quantity may go negative; `slug` is unique per tenant when set |
| `product_slug_aliases` | `id`, `tenant_id`, `slug`, `product_id`, `created_at`                                                                                                                                                                                                                            | historical slug → product; create-only, never reused                              |
| `product_skus`       | `product_id`, `sku`, `valid_from`, `valid_to`                                                                                                                                                                                                                                     | rename history                                                                   |
| `sku_aliases`        | `tenant_id`, `alias_sku`, `product_id`                                                                                                                                                                                                                                            | importer writes these now                                                        |
| `categories`         | `id`, `tenant_id`, `slug`, `name`, `parent_id`, `drive_folder_id`, `sort_order`                                                                                                                                                                                                   |                                                                                  |
| `product_images`     | `id`, `product_id`, `drive_file_id`, `url`, `media_type`, `poster_url`, `alt`, `role`, `sort_order`, `renditions jsonb`                                                                                                                                                                                                     | replaces the `drive_file_ids` array                                              |
| `stock_movements`    | `id`, `tenant_id`, `product_id`, `delta`, `before`, `after`, `reason`, `actor_user_id`, `actor_device_id`, `invoice_id`, `external_ref`                                                                                                                                           | immutable ledger; unique `(tenant_id, external_ref)`                             |
| `invoices`           | `id`, `tenant_id`, `folio`, `folio_range_id`, `device_id`, `user_id`, `client_id`, `client_snapshot jsonb`, `currency`, `subtotal_minor`, `total_minor`, `rate_snapshot numeric(18,6)`, `issued_at`, `status`, `stock_status`, `oversold`, `pdf_drive_file_id`, `idempotency_key` | unique `(tenant_id, folio)`, unique `(tenant_id, idempotency_key)`               |
| `invoice_lines`      | `invoice_id`, `position`, `product_id`, `sku`, `name_snapshot`, `unit_price_minor`, `qty`, `line_total_minor`                                                                                                                                                                     | snapshot: never join to products for display                                     |
| `clients`            | `id`, `tenant_id`, `id_number`, `name`, `phone`, `address`, `email`, `notes`, `last_invoice_at`, `invoice_count`                                                                                                                                                                  | unique `(tenant_id, id_number)`                                                  |
| `price_changes`      | `id`, `tenant_id`, `product_id`, `before_minor`, `after_minor`, `actor_user_id`, `source`, `created_at`                                                                                                                                                                           | append-only                                                                      |
| `jobs`               | `id`, `tenant_id`, `type`, `payload`, `status`, `attempts`, `run_after`, `lease_until`, `last_error`, `result`                                                                                                                                                                    | queue; `SKIP LOCKED`                                                             |
| `job_schedules`      | `id`, `tenant_id`, `name`, `cron`, `timezone`, `job_type`, `enabled`, `next_run_at`                                                                                                                                                                                               | replaces the workflow crons                                                      |
| `source_connections` | `id`, `tenant_id`, `kind`, `config jsonb`, `credentials_encrypted bytea`, `status`, `last_sync_at`                                                                                                                                                                                | adapter config                                                                   |
| `sync_runs`          | `id`, `tenant_id`, `source_connection_id`, `status`, `rows_seen`, `rows_created`, `rows_updated`, `rows_missing`, `breaker_tripped`, `report jsonb`                                                                                                                               | every import is auditable                                                        |
| `source_snapshots`   | `id`, `sync_run_id`, `content_hash`, `row_count`, `raw jsonb`                                                                                                                                                                                                                     | enables diffing and "stalled" detection                                          |
| `idempotency_keys`   | `tenant_id`, `key`, `request_hash`, `response jsonb`, `created_at`                                                                                                                                                                                                                | replay safety                                                                    |
| `audit_log`          | `id`, `tenant_id`, `actor_user_id`, `action`, `entity`, `entity_id`, `before`, `after`, `created_at`                                                                                                                                                                              |                                                                                  |
| `migration_runs`     | `id`, `phase`, `started_at`, `finished_at`, `counts jsonb`, `checksums jsonb`                                                                                                                                                                                                     | migrator audit                                                                   |

Rules that are not obvious from the table:

- **No hard deletes** for products, invoices, clients or movements. Deletion is a
  status change. FKs are `ON DELETE RESTRICT`.
- **Stock truth is the ledger.** `products.quantity` is a projection updated in the
  same transaction as the movement; a nightly job compares the projection with the ledger and reports drift.
- **Money** never touches `float`. Minor units are `bigint`; the rate is snapshotted
  per invoice, so a reprint is stable.
- **Invoice lines are snapshots.** A product rename or retirement cannot alter a
  historical bill.
- **A slug is identity, not marketing copy.** It is generated once from the
  product name (lowercase ASCII, accents folded, single hyphens, ≤80 chars) and
  is unique per tenant. A slug change is recorded in `product_slug_aliases` by a
  database trigger before the new value is written; an old URL never resolves to
  a different product. The public API exposes canonical and alias lookups as
  separate 200 responses and leaves the `301` to the storefront.
- **Orphan SKUs still get an anchor.** A stock movement whose SKU no longer exists
  gets a retired placeholder product (`legacy_id` null, invisible to the storefront)
  so the ledger never drops a row. Invoice lines keep the SKU text and leave
  `product_id` null.
- **Tenant isolation** is enforced in one place: the repository helper that every
  query goes through, plus a test that scans for `FROM` without `tenant_id`.

## 8. Ingestion and Sheet volatility

The Sheet is an input that can lie. Rules, in order:

1. **Match by SKU, but never derive identity from it.** If a row's SKU is new but
   the name/category matches an existing active product, the importer records a
   `sku_aliases` row and updates the product's SKU history instead of minting a
   second product.
2. **Absence is not deletion.** A row missing from a successful, complete read
   marks the product `missing_from_source`. It keeps its stock, history and FKs.
   It disappears from the storefront, not from the database.
3. **A failed or implausible read is a stall, not an empty sheet.** If the read
   errors, returns fewer than `FC_IMPORT_MIN_ROWS`, or drops more than
   `FC_IMPORT_MAX_DROP_PCT` of rows versus the last snapshot, the run stops,
   records `breaker_tripped`, leaves every product untouched, and alerts. The job
   is retried; it does not crash the scheduler.
4. **Every run is recorded** in `sync_runs` + `source_snapshots`, so the owner can
   see what changed and when.
5. **The importer never writes the Sheet.** The only Sheet write in the system is
   the stock projection, and it is a separate, explicitly authorized job.

Sheet writes: today the biller writes `CANTIDAD` per line. In the target design
Postgres is authoritative, so that write becomes a **debounced projection job**
(one batched `values.batchUpdate` per few minutes, not one per line). It is gated
behind `FC_SHEET_WRITE_ENABLED`, off by default until the owner authorizes it.

## 9. Offline billing protocol

1. **Registration (online).** `POST /v1/auth/device/register` returns `device_id`,
   a 30-day token, and a leased folio range (default 100).
2. **Sale (offline).** The device uses its leased folio, generates a UUIDv7
   `idempotency_key`, decrements its local stock estimate, and appends to the
   existing outbox. No server call is required to issue a bill.
3. **Sync (online).** `POST /v1/sync/batch` with up to 50 invoices/voids. Each item
   is processed in its own transaction and returns `accepted | duplicate |
folio_conflict | rejected`:
   - `duplicate` when the idempotency key already exists (returns the original result).
   - `folio_conflict` when the folio is outside a range leased to that device.
   - stock movements are applied; negative stock is allowed and sets `oversold`.
4. **Catalog snapshot.** `GET /v1/sync/catalog-snapshot` returns the full
   snapshot and a weak ETag; the device replaces its local copy wholesale.
   A `since` delta and tombstones are explicitly deferred: at ~245 products the
   full snapshot is cheaper than a versioned change log.
5. **Range management.** Below 20 remaining folios the device tops up online. If
   it runs out offline, new bills are blocked with an explicit message — the device
   never invents a folio.
6. **Clock skew.** `issued_at` is the device clock; the server records
   `received_at` and flags invoices whose skew exceeds 72 h.
7. **Oversell policy.** Both sales are accepted, stock goes negative, the invoice is
   flagged, and an alert job notifies the owner. Nothing is silently rejected —
   the paper bill already exists.
8. **Voids offline** are queued actions with their own idempotency key, not edits.

## 10. Auth and RBAC

- Argon2id (`t=3, m=64MiB, p=4`) with per-user salt; passwords never leave the server.
- Session cookie: `httpOnly`, `Secure`, `SameSite=Lax`, fixed 12 h TTL; authenticated requests do not extend it. Token rotation was removed (unused).
- Roles: `owner`, `admin`, `cashier`, `viewer`. Enforced by a permission matrix; sensitive settings sections and high-impact jobs are owner-only.
- Devices are first-class: a device belongs to a user, has its own token, and can be
  revoked without logging the user out everywhere.
- Application tokens are `api_tokens` rows: tenant-bound, hashed at rest,
  scoped (`short-links:write`, `jobs:run`), and created/rotated/listed/revoked
  with `fastcatalog-migrate api-token`. They authenticate as `Authorization: Bearer`
  on routes that opt in and carry no browser role.
- The two unauthenticated write routes are removed in the same phase that introduces
  auth; leaving them would be a hole in the new perimeter.
- Bootstrap: `fastcatalog-migrate bootstrap --tenant fenixsoft --email …` creates the
  tenant and the first owner. No shared password anywhere.

## 11. Caching and distribution

Three layers, each with one job:

| Layer               | Scope                                    | TTL                        | Invalidation                                             |
| ------------------- | ---------------------------------------- | -------------------------- | -------------------------------------------------------- |
| In-process snapshot | per tenant, entire storefront projection | until notified             | `pg_notify` on any catalog/stock write + 60 s safety TTL |
| nginx `proxy_cache` | `/v1/public/*`                           | 10 s, `use_stale` on error | TTL only                                                 |
| Cloudflare          | public GETs and anonymous HTML           | `s-maxage=60, swr=600`     | tag purge via API job on write                           |

Mechanics:

- `tenant_state.catalog_version` is a `bigint` bumped in the same transaction as any
  catalog or stock write; a trigger calls `pg_notify('catalog_changed', tenant_id)`.
- `fastcatalogd` keeps an `atomic.Pointer[Snapshot]` per tenant. A listener rebuilds
  it on notify; readers never block and never query per request.
- `ETag` is derived from `catalog_version`, so crawlers and agents get cheap `304`s.
- Writes enqueue a `cache.purge` job (Cloudflare tags `tenant:{id}`, `catalog:{id}`).
- Admin and biller responses are `Cache-Control: no-store`.
- Storefront HTML from Astro: `s-maxage=300, swr=3600` for anonymous product/category
  pages; bypass for authenticated requests.

The admin grid's "fetch everything and filter in the browser" behaviour stays for
now (240 products), but it reads a cached snapshot endpoint instead of Firestore,
which removes the 240-read cost per keystroke.

## 12. Jobs and scheduler

- Postgres queue: `SELECT … FOR UPDATE SKIP LOCKED`, lease with heartbeat, exponential
  backoff (1 m, 5 m, 15 m, 1 h), max 5 attempts, then `dead` + alert.
- Schedules are rows, seeded for tenant 1: import 08/11/14/17/20 Mon–Fri
  `America/Caracas`; optimize images at :30; Google health at 07:00; stock
  reconciliation at 23:00; cache purge on demand.
- The worker pool runs inside `fastcatalogd` (goroutines), so there is no second
  daemon to supervise.
- **Node adapter**: for legacy scripts, the Go worker writes the payload to a temp
  file, runs `node --import tsx scripts/<name>.ts --payload <file>` with a timeout,
  captures a JSON result on stdout, and records it in `jobs.result`. Exit codes and
  stderr are kept for the admin UI.
- Ported to Go: the Sheet importer, stock reconciliation, cache purge, health probes,
  `google.health`, and `images.optimize` (pure-Go image processing and Google REST,
  no Node/native sharp runtime). `listing.generate` still uses the Node adapter.
- Concurrency limits per tenant and per job type, so one image batch cannot starve
  invoice sync.

## 13. Astro changes

- `output: 'server'` with `@astrojs/node` (standalone), systemd unit, nginx upstream.
- `src/lib/firestore-rest.ts`, `firestore-service.ts`, `firestore-admin.ts` are
  replaced by `src/lib/api-client.ts` (server) and `src/lib/api-browser.ts` (islands),
  both thin `fetch` wrappers with zod validation of responses.
- Public pages keep their current HTML shape (JSON-LD, meta, `llms.txt`, sitemap,
  well-known files) — only the data source changes, which is what preserves AEO.
- Islands call `/v1` same-origin through nginx with `credentials: 'include'`.
- `prerender = false` stays where it is; no ISR in this phase.
- The build keeps working if the API is down for static assets, but data routes fail
  loudly rather than silently rendering empty pages.

## 14. Migration

**Source of truth for the migration is a snapshot taken once, not a live crawl.**
`tools/firestore-snapshot.ts` reads every collection once into NDJSON with a
resumable cursor and a manifest carrying counts and a per-file SHA-256. Every
later step — inspect, plan, apply, verify — reads only the local snapshot, so
verification costs no quota and can be re-run freely. The measured snapshot is
532 documents, roughly 1% of the daily free tier. A `gcloud firestore export`
remains the fallback if the project ever outgrows a single pass.

Steps:

1. **Snapshot.** `tsx --env-file=.env tools/firestore-snapshot.ts --out <dir>`;
   re-run with `--resume` if the quota dies mid-pass. Checksummed and immutable.
2. **Inspect.** `fastcatalog-migrate inspect --snapshot <dir>` prints
   per-collection counts, field shapes, stale references, folio gaps and a hash
   per collection.
3. **Plan.** `plan --snapshot <dir>` maps into the relational schema against a
   scratch database and prints every row that will not link. No writes.
4. **Apply.** Ordered: tenants → settings → categories → products → images → sku
   history → clients → folios → invoices → lines → stock movements → price
   changes. Every row carries `legacy_id`. Upserts are idempotent.
5. **Verify.** Counts, `sum(quantity)`, `sum(invoice.total)`, folio set equality,
   the expected number of historical lines without a product, settings sections,
   and a manual spot-check of a few invoices against their Drive PDFs.
6. **Freeze and delta.** Stop writes (biller idle or offline, admin read-only),
   take a second snapshot, run `delta` to apply the difference, verify again,
   flip nginx.
7. **Rollback.** Firestore stays intact and read-only for 30 days. A pre-apply
   `pg_dump` plus the previous Astro release restores the old system.

Dropped: the `jobs` collection (ephemeral queue). `invoice_folios` becomes historical
folio allocation rows plus the initial per-device ranges.

## 15. Operations

- **Deploy**: GitHub Actions builds `fastcatalogd` (static, `CGO_ENABLED=0`) and the
  Astro output, ships over SSH, runs `fastcatalog-migrate up` under an advisory lock,
  restarts the two systemd units.
- **Postgres**: existing cluster, new database `fastcatalog` and role
  `fastcatalog_app`. No extensions required (`gen_random_uuid` is core in PG 13+;
  IDs are generated in Go anyway). `statement_timeout=5s`,
  `idle_in_transaction_session_timeout=30s`, connection budget shared with the
  Laravel apps.
- **Backups**: nightly `pg_dump -Fc` to object storage, weekly restore drill into a
  scratch database. The drill is a gate, not a wish.
- **Monitoring**: `/metrics` (Prometheus text) + `node_exporter` + external uptime
  check; alerts on 5xx rate, queue depth, dead jobs, sync failures, oversold count.
- **Secrets**: `/etc/fastcatalog/env`, mode 0600, systemd `EnvironmentFile`. Google
  credentials for tenant 1 come from env; the `source_connections` table is
  AES-GCM-encrypted with `FC_KEK` so later tenants can bring their own.

## 16. Non-goals (explicitly deferred)

- Self-serve tenant onboarding, billing, per-tenant Google OAuth.
- `excel_upload` and `manual` source adapters (the interface exists; no UI).
- Public keyed API, marketplace/agent access, quotas.
- Image object storage or a media CDN (Drive hotlinks stay).
- Fiscal invoice requirements (control numbers, immutability).
- Real-time push to the admin (SSE/WebSocket); refresh-on-save is enough.
- Server-side search; the client keeps Fuse.js over the snapshot.
- Postgres RLS as an enforced boundary.

## 17. Risks

| Risk                                        | Mitigation                                                              |
| ------------------------------------------- | ----------------------------------------------------------------------- |
| Firestore quota blocks the export           | Billing-enabled export first; it is the first gate of the plan          |
| Importer deletes orphans today              | Retire-only rule lands before any data moves                            |
| SKU derived from name churns identity       | `sku_aliases` written by the importer; products retire; lines snapshot  |
| Offline device exhausts its folio range     | Lease 100, top up at 20, hard block with a clear message                |
| Shared Postgres with Laravel apps           | Dedicated DB/role, connection budget, statement timeouts, no extensions |
| Single VPS is a SPOF                        | Nightly dumps off-box + weekly restore drill; acceptable for a store    |
| Workers killed mid-run                      | Leases + retries + idempotent jobs; `--apply` only after a dry run      |
| Auth migration locks the owner out          | Bootstrap CLI + break-glass token + session TTL, tested in rehearsal    |
| Astro SSR on Node increases memory pressure | Measure in staging; `max-old-space-size` + restart policy               |

## 18. Open questions

1. Does the Google Cloud project have billing enabled, and is `gcloud` authenticated
   for the export? (Blocking for Phase 2.)
2. How many invoices, clients and stock movements exist? The quota prevented counting.
3. Which PostgreSQL major version runs on the VPS, and how much connection headroom
   is left for the Laravel apps?
4. Does the owner authorize the debounced `CANTIDAD` write-back job? If not, the
   Sheet's stock column becomes stale by design and must be labelled as such.
5. Cloudflare: is DNS for the storefront domain already on Cloudflare, and is there
   API-token access for cache purge?
