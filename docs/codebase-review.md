# Codebase Review — fastcatalog-api

| Field | Value |
| --- | --- |
| Review date | 2026-11-07 |
| Repository | `fastcatalog-api` (`github.com/carloseur24/fastcatalog-api`) |
| Commit reviewed | `5b5bcdd` (`first commit`) |
| Scope | Whole repository: API, domain packages, persistence, jobs, consumer, migrations, deploy |
| Method | `codebase-memory` knowledge graph (950 nodes / 3,709 edges), source inspection, `go build`, `go vet`, `gofmt -l`, `go test ./...` |
| Out of scope | Runtime load testing, penetration testing, production database inspection, storefront repository |

> **Status note (2026-11-07):** this report records the pre-refactor code at
> commit `5b5bcdd`. The findings it lists were addressed by
> `docs/plan-api-refactor.md` (boundaries, tenancy, idempotency, error taxonomy,
> CI and lint gates). Read it as the review that motivated the refactor, not as
> a description of the current tree. Current behaviour lives in
> `docs/architecture.md`, `docs/api-compatibility.md` and `docs/openapi.yaml`.
>
> This is a report only. No application code was changed.

---

## 1. Executive summary

**The code is a good MVP, not yet a reference architecture.**

The service is a **layered monolith**, not a Service-Oriented Architecture in the strict sense: it is one deployable, one process, one shared PostgreSQL database, and modules talk through in-process function calls. There are no published service contracts, no autonomous services, no registry, and no independently deployable units.

That is not automatically a defect. For one storefront, one tenant, ~240 products and one VPS, a strict SOA/microservice split would be over-engineering and would contradict the project's own KISS goal. **The real problem is not the absence of SOA; it is that the monolith's internal boundaries are not enforced.** The HTTP transport package reaches directly into every table, opens transactions, writes products, invoices, clients and settings, and re-implements rules that belong to the domain packages. The modules are names, not services.

The second important finding is **tenant isolation**. The architecture documents say tenant is resolved from the session/device; the implementation resolves it once at startup from `FC_TENANT_SLUG` and every handler uses `s.deps.TenantID`. Multi-tenancy is currently decorative. In a single-tenant deployment this is mostly latent; the moment a second tenant or a device token from another tenant exists, handlers write the wrong tenant's rows.

The third important finding is **money-path concurrency**: idempotency is implemented as a read-then-insert and duplicates are detected inside a non-transactional pre-check in the sync handler. The happy path works and the tests cover replay, but concurrent replays can produce a unique-index error instead of the original invoice, and a database error can be silently interpreted as "not duplicate".

**Verdict: 5/10 as a standards-compliant backend.** Strong KISS and good operational instincts; weak service boundaries, weak contract discipline, and incomplete REST/tenancy semantics.

### 1.1 Top findings (if you read only one table)

| # | Finding | ID | Fix cost |
| --- | --- | --- | --- |
| 1 | Tenant comes from startup config, not the authenticated principal | SEC-01 | S |
| 2 | HTTP handlers own SQL, transactions and business rules | ARCH-01 | L |
| 3 | Products/invoices are written from 3–4 packages; no ownership | ARCH-02 | L |
| 4 | Invoice idempotency is a read-then-insert race; sync masks DB errors | DATA-01 | M |
| 5 | Stock idempotency is check-then-insert, not atomic | DATA-02 | M |
| 6 | Domain and transport depend on `pgx`; no repository ports | ARCH-03, ARCH-04 | L |
| 7 | DB tests skip by default and there is no CI | TEST-01 | M |

### 1.2 Scorecard

| Dimension | Score | Rationale |
| --- | ---: | --- |
| Architecture and boundaries | 4/10 | Modular names, but no enforced boundaries; HTTP owns persistence and orchestration |
| SOLID | 4/10 | SRP and DIP violated in the main write path; ISP violated by the shared `Deps` bag |
| KISS | 7/10 | Standard library, no framework, no ORM, one binary; offset by boilerplate duplication and complexity hotspots |
| REST | 6/10 | Good base (`/v1`, plural resources, problem+json, ETag); action routes, inconsistent pagination, weak PATCH/POST semantics |
| Security (single tenant) | 7/10 | Argon2id, hashed tokens, httpOnly cookies, RBAC, parameterized SQL; rate-limit and CSRF gaps |
| Security (multi-tenant readiness) | 3/10 | Tenant from config, no composite FKs, no RLS, cross-tenant references possible |
| Testability | 5/10 | Good integration intent, but DB tests silently skip and there is no CI |
| Operations / observability | 6/10 | Health/ready, timeouts, JSON logs, metrics; metrics lack labels, request IDs not correlated |
| Documentation accuracy | 4/10 | Architecture and plan describe features that do not exist or behave differently |
| **Overall** | **5/10** | Solid MVP; needs boundary extraction and contract hardening before calling it a standard |

### 1.3 Finding counts

| Severity | Count | Meaning |
| --- | ---: | --- |
| High | 7 | Fix before adding features or a second tenant |
| Medium | 20 | Fix before the production cutover or as part of the next phase |
| Low | 10 | Cleanup, consistency, developer experience |

---

## 2. Architecture verdict: are we using SOA?

### 2.1 What the code actually is

```
cmd/fastcatalogd ──────────────┐
cmd/fastcatalog-migrate ───────┤
                               ▼
internal/httpapi  ──► auth, billing, catalog, jobs, stock
internal/source   ──► stock
internal/migrate  ──► stock
internal/*        ──► pgx / pgxpool / PostgreSQL
```

- One deployable (`fastcatalogd`) contains HTTP, scheduler and workers.
- One shared schema; every package can query any table.
- In-process calls, not service contracts.
- Only two Go interfaces exist in production code (`Pinger` in `httpapi`, `Source` in `source`); `jobs.Handler` is a named function type. Every other dependency is concrete.
- The `codebase-memory` graph reports 13 packages and 3,709 edges; the dominant call boundary is `httpapi -> {auth, jobs, billing, catalog}`. That is an orchestrator, not a set of services.

This is best described as a **package-by-domain layered monolith**. The domain vocabulary (`auth`, `catalog`, `stock`, `billing`, `source`, `jobs`) is good. The enforcement is missing.

### 2.2 SOA principles compliance

| SOA principle | Status | Evidence |
| --- | --- | --- |
| Standardized service contracts | ❌ | No OpenAPI/JSON Schema. Most responses are `map[string]any`; route docs in `docs/architecture.md` are partial and stale. |
| Loose coupling | ❌ | `httpapi` imports concrete domain types and `*pgxpool.Pool`; domain packages import `pgx` directly. Shared database, no schema ownership. |
| Abstraction | ⚠️ | `source.Source` and `httpapi.Pinger` are proper ports. Repositories and application services are absent. |
| Reusability | ❌ | Products are read/written from `httpapi`, `catalog`, `source`, `migrate`; invoice lists are duplicated between `httpapi` and `billing`. |
| Autonomy | ❌ | Single process, single schema, shared connection pool. Intentional for this scale, but not SOA. |
| Statelessness | ⚠️ | Sessions are in PostgreSQL (good). The catalog cache and login limiter are in-process and per-instance (acceptable now, not horizontally scalable). |
| Discoverability | ❌ | No service registry, no OpenAPI, no ADR directory. `codebase-memory` confirms `adr_present: false`. |
| Composability | ⚠️ | `syncBatch` composes `billing.Create` and `billing.Void` (good); the rest composes SQL in handlers. |
| Interoperability | ✅ | HTTP/JSON, `snake_case`, RFC 3339 timestamps, `application/problem+json`. |
| Governance | ❌ | No CI, no import-boundary check, no contract test, no ADR. Rules live in prose. |

### 2.3 Is SOA "the best standard" here?

**No single architecture is universally best, and strict SOA is the wrong first target for this system.** A better standard for this codebase is:

> **Modular monolith + hexagonal (ports and adapters) boundaries + DDD bounded contexts + contract-first REST.**

This keeps the operational simplicity the project already values while giving the benefits people usually want from SOA:

| SOA benefit | How to get it without distribution |
| --- | --- |
| Service contract | One application interface per bounded context + an OpenAPI document for HTTP |
| Autonomy | Each context owns its tables; no cross-context SQL; cross-context calls go through an application service |
| Loose coupling | Repository ports; transport depends on interfaces, not `pgx` |
| Statelessness | Sessions in DB; cache behind an interface so it can become Redis later |
| Discoverability | OpenAPI + `docs/adr/` |
| Composability | Application services orchestrate use cases; handlers only translate HTTP |

Extract a real service only when a trigger appears: a separate team owns it, it needs independent scaling, an external consumer needs a stable contract, or compliance requires isolation. None of those triggers is present today. Splitting now would add network failure modes, distributed transactions and deployment complexity to a 240-product store — the opposite of KISS.

### 2.4 Recommended target architecture

Keep the package names; add the missing layer. Minimal-churn version:

```
cmd/fastcatalogd/                 composition root only
internal/
  httpapi/                        transport: decode, auth, status codes, error mapping
    dto/                          typed request/response structs
  product/                        bounded context: model + service + repository port
    postgres/                     SQL adapter
  catalog/                        read model + snapshot cache
    postgres/
  billing/                        invoices, folios, clients
    postgres/
  stock/                          ledger
    postgres/
  auth/                           identity and access
    postgres/
  jobs/                           queue, scheduler, worker
  source/                         ingestion adapter
  platform/                       config, pool, logging, request ID
```

Dependency rule:

```
cmd -> httpapi -> application services -> domain -> ports
                                      ^
                         adapters (postgres, sheets, cloudflare, node)
```

Hard rules to enforce in CI:

1. `httpapi` may not import `pgx`/`pgxpool`.
2. `domain` packages may not import `net/http`, `pgx`, or `os`.
3. Cross-context data access goes through an exported application service, never through SQL.
4. Every handler is a translation layer: decode -> call service -> map result/error.
5. Every route is represented in the OpenAPI document.

A pragmatic Go pattern for this size is one `service.go` + `repository.go` (+ `postgres.go`) per context, not a full DDD ceremony. Interfaces should be declared where they are consumed, not for every entity.

### 2.5 Bounded-context ownership map (current)

| Context | Packages that touch its data | Ownership verdict |
| --- | --- | --- |
| Identity and access | `auth`, `httpapi` | OK: auth owns sessions/devices; transport calls it |
| Catalog / products | `catalog` (read), `httpapi` (write), `source` (write), `migrate` (write) | ❌ Four writers/readers. No single owner. |
| Inventory | `stock`, `httpapi`, `source`, `migrate` | ⚠️ `stock` owns the ledger, but drift logic is duplicated in `httpapi/jobs.go`. |
| Sales / billing | `billing`, `httpapi`, `migrate` | ❌ `httpapi` lists invoices and clients directly; `billing` owns the write path. |
| Ingestion | `source` | ⚠️ Writes products/categories directly instead of calling the catalog service. |
| Operations / jobs | `jobs`, `httpapi`, `cmd` | OK: queue owns jobs; transport enqueues. |
| Migration | `migrate` | Acceptable: offline tool; still duplicates catalog/invoice SQL. |

This table is the core SOA finding: **service boundaries are not data boundaries.**

---

## 3. Findings

Severity legend: **High** = data integrity, security, or the architecture goal is blocked; **Medium** = production risk or standard violation; **Low** = consistency/cleanup.

### 3.1 High

#### ARCH-01 — The HTTP transport owns persistence and business orchestration

**Severity:** High
**Evidence:**
- `internal/httpapi/admin.go:33-84` (`listProducts` builds SQL, scans rows, builds the JSON payload)
- `internal/httpapi/admin.go:179-249` (`createProduct` opens a transaction, inserts, calls `stock.Apply`, commits)
- `internal/httpapi/admin.go:251-330` (`updatePrice` opens a transaction, reads old prices, updates, inserts `price_changes`)
- `internal/httpapi/admin.go:445-525` (`listClients`, `upsertClient`)
- `internal/httpapi/admin.go:562-598` (`listInvoices`)
- `internal/httpapi/jobs.go:66-118` (sync status reads `sync_runs` and recomputes stock drift)
- `internal/httpapi/sync.go:147-206` (idempotency pre-check and per-item orchestration)
- `internal/httpapi/server.go:31-41` (`Deps` exposes the pool to every handler)

**Impact:** Handlers cannot be unit-tested without PostgreSQL; the same table is queried from four packages; schema changes ripple into the transport layer; business rules are duplicated (`billingError` in `admin.go:787-798` vs. the switch in `sync.go:163-198`; drift query in `jobs.go:100-112` vs. `stock/stock.go:85-108`). This is the single largest violation of both SOA boundaries and SRP.

**Recommendation:** Move each handler's SQL and orchestration into an application service in the owning context. Handlers should only decode, call, and map errors/status. For example:
- `product.Service.List/Get/Create/UpdatePrice/AdjustStock`
- `client.Service.List/Upsert`
- `invoice.Service.List/Get/Create/Void`
- `settings.Service.Get/Patch`
- `audit.Service.List`
- `ops.Service.SyncStatus` (compose `source` and `stock` services)

#### ARCH-02 — No enforced bounded-context ownership; products are written from four packages

**Severity:** High
**Evidence:**
- `internal/catalog/store.go:72-104` reads products
- `internal/httpapi/admin.go:42-48, 102-104, 154-165, 220-225, 288-302, 371-373, 409-416` reads/writes products
- `internal/source/importer.go:123-128, 171-218` writes products and retires them
- `internal/migrate/apply.go:318-370, 647-664` writes products
- Same pattern for invoices: `billing/invoices.go`, `httpapi/admin.go:566-571`, `httpapi/sync.go:148-150`, `migrate/apply.go`, `migrate/verify.go`
- `internal/httpapi/admin.go:1-819` is one file for six resources (819 lines)

**Impact:** No single place defines what a valid product/invoice is. Any schema or rule change requires coordinated edits in 3–4 packages. This is the practical definition of a missing service boundary.

**Recommendation:** Declare table ownership. Only the owning context's repository may issue SQL for its tables. `catalog` becomes a read-model adapter that calls the product query service or owns a dedicated read view; `source` and `migrate` call the product application service instead of writing SQL directly. Add an import/ownership test to CI.

#### SEC-01 — Tenant is fixed at startup, not resolved from the authenticated principal

**Severity:** High (latent in single-tenant deployments; High as soon as a second tenant exists)
**Evidence:**
- `cmd/fastcatalogd/main.go:53-57` resolves one `tenantID` from `FC_TENANT_SLUG`
- `internal/httpapi/server.go:31-41` stores it in `Deps.TenantID`
- `internal/httpapi/admin.go:24` `tenantID()` always returns `s.deps.TenantID`
- Every write uses `s.tenantID()`: `admin.go:213, 280, 359, 501, 642, 675`; `sync.go:46, 150, 162, 186, 215, 238`
- `internal/httpapi/sync.go:84-94` authenticates a device token from any tenant, then `syncBatch` writes to `s.deps.TenantID`
- `internal/auth/service.go:232-258` `AuthenticateDevice` does not restrict the tenant
- The only test (`internal/httpapi/auth_test.go:198-219`) asserts that `/v1/auth/me` returns the session tenant; it never asserts that data access uses it.

**Impact:** The stated model (tenant from session/device) is not implemented. A device token from tenant B acts on tenant A's rows. Foreign keys are not tenant-composite, so cross-tenant references are accepted by PostgreSQL. The documentation claim in `docs/architecture.md:130-131` is false.

**Recommendation:** Derive the tenant from `principal.TenantID` in every handler/service. In single-tenant mode, reject a principal whose tenant differs from the configured tenant (fail closed). Add a two-tenant integration test that attempts cross-tenant reads and writes and expects 404/403. Consider composite FKs `(tenant_id, id)` and RLS as defense in depth.

#### DATA-01 — Idempotency is a read-then-insert race, and sync masks database errors

**Severity:** High (money and stock path)
**Evidence:**
- `internal/httpapi/sync.go:147-156` pre-checks `SELECT id FROM invoices WHERE ... idempotency_key = ...`; `if err == nil` treats *any* non-nil error (including a connection failure) as "not duplicate" and proceeds to create
- `internal/billing/invoices.go:219-223` repeats the same check inside the transaction
- `internal/billing/invoices.go:267-278` relies on the unique index `invoices_tenant_idempotency_key`
- `internal/billing/invoices.go:199-207` requires the key in the body
- `migrations/0001_init.sql:232` defines the unique index

**Impact:** Two concurrent replays can both pass the pre-check; one inserts, the other hits the unique index and returns a generic 500 instead of the original invoice. A transient database error in the pre-check can be interpreted as "not duplicate". For an offline billing system this is the wrong failure mode.

**Recommendation:** Make the insert the arbiter: `INSERT ... ON CONFLICT (tenant_id, idempotency_key) DO NOTHING RETURNING id`, or insert an `idempotency_keys` row first with `ON CONFLICT DO NOTHING` and then read the stored response. Treat only `pgx.ErrNoRows` as "not found"; all other errors must propagate. Accept `Idempotency-Key` as the canonical header (see REST-04). Keep the invoice-body key only as a backward-compatible alias.

#### DATA-02 — Stock idempotency is check-then-insert, not atomic

**Severity:** High (ledger integrity)
**Evidence:**
- `internal/stock/stock.go:32-44` checks `SELECT after FROM stock_movements WHERE tenant_id = $1 AND external_ref = $2`
- `internal/stock/stock.go:60-69` inserts the movement afterwards
- `migrations/0001_init.sql:273-274` has a unique partial index on `(tenant_id, external_ref)`

**Impact:** Two concurrent calls with the same `ExternalRef` both see no row, both lock the product (`FOR UPDATE`), and the second insert fails on the unique index. The operation is therefore not idempotent under concurrency; it turns a retry into an error. The returned `before` value (`existingAfter - movement.Delta`) is also wrong if the stored movement has a different delta.

**Recommendation:** Use a single atomic statement (`INSERT ... ON CONFLICT (tenant_id, external_ref) DO NOTHING RETURNING ...`) and, on conflict, read the existing movement and verify its delta/reason. Alternatively, take a transaction-scoped advisory lock keyed by `(tenant_id, external_ref)` before the check. Add a concurrent replay test.

#### ARCH-03 — Domain packages depend on pgx; there are no repository ports

**Severity:** High (testability and DIP)
**Evidence:**
- `internal/billing/invoices.go:195` takes `*pgxpool.Pool`; `Void` at `:338`; `Get` at `:423`
- `internal/billing/invoices.go:87, 114, 141, 179` take `pgx.Tx`
- `internal/stock/stock.go:27` takes `pgx.Tx`
- `internal/auth/service.go:33-38` stores `*pgxpool.Pool`
- `internal/catalog/cache.go:17-18` stores `*pgxpool.Pool`
- `internal/source/importer.go:50` takes `*pgxpool.Pool`
- The only abstraction is `httpapi.Pinger` (`server.go:25-28`) and `source.Source` (`importer.go:19-22`)

**Impact:** The domain cannot be tested without a database; the transport cannot be tested with fakes; swapping PostgreSQL or adding a read replica requires touching the domain. Every DB test skips when `TEST_DATABASE_URL` is absent (see TEST-01). This is the concrete DIP violation behind the testability score.

**Recommendation:** Define narrow ports at the consumer boundary:
- `type InvoiceRepository interface { Create(ctx, tx, ...); Get(...); ByIdempotencyKey(...) }`
- `type StockRepository interface { Apply(...); Reconcile(...) }`
- `type ProductRepository`, `ClientRepository`, `SessionRepository`, etc.
Implement them in `postgres` adapters. Keep `pgx` types inside adapters. For transactions, pass a `UnitOfWork`/`Tx` interface, not `pgx.Tx`. Do not create an interface for every table; start with the contexts that have real rules (billing, stock, auth).

#### ARCH-04 — Inconsistent transaction and unit-of-work boundaries

**Severity:** High
**Evidence:**
- `internal/billing/invoices.go:209-213` opens its own transaction
- `internal/stock/stock.go:27` expects a caller-owned transaction
- `internal/httpapi/admin.go:206-245, 272-323, 351-397, 494-524, 635-657, 668-689` opens transactions manually
- `internal/httpapi/sync.go:40-59` opens a transaction for folio leasing
- `internal/db/tenant.go:17-35` defines `WithTenant`, the intended helper — **it is never called in production code** (only defined)
- `internal/source/importer.go:85-93` repeats the same `Begin` + `set_config` sequence
- 13 production occurrences of the `set_config('app.tenant_id', ...)` boilerplate

**Impact:** A use case that spans billing + stock + audit cannot choose its transaction boundary consistently. Some operations own their transaction; others expect the caller to provide one. The intended `WithTenant` helper is dead code, so the documented "one repository helper" does not exist (`docs/architecture.md:240-241`).

**Recommendation:** Pick one pattern: application service owns the unit of work and passes a `Repositories`/`Tx` handle to domain functions. Use `db.WithTenant` (or a `UnitOfWork` port) everywhere. Remove the manual `Begin`/`set_config` blocks from handlers. Add a test that a failing audit insert rolls back the invoice and stock movement.

### 3.2 Medium

#### SEC-02 — Tenant foreign keys are not tenant-composite; cross-tenant rows are possible

**Severity:** Medium (High if multi-tenant is activated)
**Evidence:** `migrations/0001_init.sql:203-212` (`invoices.user_id/client_id/device_id`), `:239-247` (`invoice_lines.invoice_id/product_id`), `:256-267` (`stock_movements.product_id/invoice_id`), `:77-90` (`categories.parent_id`), `:184-199` (`folio_ranges.device_id`). All FKs reference only `id`, not `(tenant_id, id)`.

**Impact:** The database permits an invoice in tenant A to reference a user, device, client, product or movement in tenant B. Application filters are the only defense. The query-guard test only checks that the string `tenant_id` appears somewhere in a `FROM` literal; it does not validate referential consistency.

**Recommendation:** Add composite unique keys `(tenant_id, id)` and composite FKs, or enable RLS with policies on `app.tenant_id`. Add a schema test that fails on a single-column tenant FK. This is a data-integrity invariant, not just a query convention.

#### SEC-03 — Login rate limiter is unbounded and blind behind nginx

**Severity:** Medium
**Evidence:**
- `internal/httpapi/limiter.go:10-15` `hits map[string]*bucket` grows forever; entries are only deleted on success or window reuse
- `internal/httpapi/server.go:159-163` key = `clientIP(r) + "|" + email`
- `internal/httpapi/server.go:316-322` `clientIP` uses `RemoteAddr`, ignoring `X-Forwarded-For`/`CF-Connecting-IP`
- `deploy/nginx-fastcatalog.conf:30-33` sets the real IP from Cloudflare, but Go never reads it
- `deploy/nginx-fastcatalog.conf:40-65` proxies all requests from loopback

**Impact:** In production every request appears to come from `127.0.0.1`. The IP dimension is lost; an attacker can rotate emails and bypass the per-IP budget, while a single email can be locked out by 10 attempts from anywhere. The map is a slow memory leak under unique-key traffic.

**Recommendation:** Trust `X-Forwarded-For`/`CF-Connecting-IP` only from known proxies, or move login limiting to nginx `limit_req`. Bound the map, expire entries periodically, and key by both IP and account. Add an eviction test.

#### SEC-04 — CSRF protection is only applied to login and logout

**Severity:** Medium
**Evidence:** `internal/httpapi/server.go:134-137` (login) and `:181-185` (logout) call `sameOrigin`; no other handler does. `sameOrigin` at `:304-314` returns `true` when `Origin` is absent. All cookie-authenticated writes (`POST/PATCH` products, invoices, settings, jobs, sync) rely on `SameSite=Lax` alone.

**Impact:** `SameSite=Lax` blocks most cross-site POSTs in modern browsers, but it is not a complete CSRF control (old browsers, same-site subdomain attacks, some form posts). The code has no explicit token and no Origin check on the routes that change money and stock.

**Recommendation:** Apply an origin/referer check middleware to every unsafe method authenticated by cookie. Or add a double-submit CSRF token. Document the decision in an ADR. Keep `SameSite=Lax` as defense in depth, not as the only control.

#### SEC-05 — Settings are broadly readable and jobs are broadly enqueueable

**Severity:** Medium
**Evidence:**
- `internal/httpapi/server.go:103` registers `GET /v1/settings` with the `reader` role (viewer)
- `internal/httpapi/admin.go:693-713` returns every section with no allowlist
- `internal/httpapi/server.go:107` registers `POST /v1/jobs` as admin
- `internal/httpapi/jobs.go:43-63` accepts any `type` and any raw JSON payload with no allowlist or schema

**Impact:** A viewer can read all tenant settings, including any future secret-bearing section (`billing`, integration config). An admin can enqueue `sheet.import`, `images.optimize`, `google.health`, `listing.generate` or arbitrary unknown types; unknown types go to `dead` and pollute the queue. There is no payload validation.

**Recommendation:** Split settings into public/admin sections and filter by role. Validate job types against the registered handler set and validate payloads with a typed schema per job type. Restrict high-impact job types to owner. Add an audit record for manual enqueues.

#### DATA-03 — `stock-adjust` ignores the product ID in the path

**Severity:** Medium
**Evidence:**
- Route: `internal/httpapi/server.go:93` `POST /v1/products/{id}/stock-adjust`
- Handler: `internal/httpapi/admin.go:332-403`; it reads `product_id`/`sku` from the body and never calls `r.PathValue("id")`
- All other product handlers parse `PathValue("id")` (`admin.go:87, 133, 252`)

**Impact:** A client can call `/v1/products/A/stock-adjust` with body `{"product_id":"B",...}` and adjust B. The path is misleading and the resource identity is ambiguous; this is both a REST violation and a correctness bug.

**Recommendation:** Use `{id}` as the authoritative product identity and remove `product_id`/`sku` from the body, or remove `{id}` from the route and make it a collection-level `POST /v1/stock-movements`. Add a test that path and body disagree.

#### DATA-04 — The importer circuit breaker leaves no audit record

**Severity:** Medium
**Evidence:** `internal/source/importer.go:65-81` returns immediately when the row minimum or drop threshold trips, before the transaction and before the `sync_runs` insert at `:95-100`. `docs/architecture.md:254-260` says every run is recorded and `breaker_tripped` is stored.

**Impact:** The most important failure mode (a truncated or empty sheet) leaves no `sync_runs` row and no snapshot. The owner cannot see that the import was blocked; only server logs contain it. The `breaker_tripped` column is effectively never written by this path.

**Recommendation:** Create a `sync_runs` row before the breaker checks, record `breaker_tripped=true`, the counts and the reason, and commit it even when the import is aborted. Keep the "no product changes" guarantee with a separate transaction.

#### DATA-05 — Documented SKU alias/identity logic is not implemented

**Severity:** Medium
**Evidence:**
- `docs/architecture.md:247-262` describes matching by name/category, writing `sku_aliases`, and preserving SKU history when a SKU changes
- `internal/source/importer.go:170-173` matches only by exact `sku`
- `sku_aliases` is never written anywhere in Go code (only defined at `migrations/0001_init.sql:140-147`)
- `product_skus` is written only by the migrator (`internal/migrate/apply.go:438`), not by the importer or the admin rename path

**Impact:** A renamed SKU in the Sheet creates a new product and leaves the old one `missing_from_source`. Identity churn returns, which is exactly the problem the architecture says it solved. The `sku_aliases` table is dead schema.

**Recommendation:** Implement the documented matching function in the catalog ingestion service, write aliases and SKU history, and add tests for rename, alias reuse and collision. If the rule is intentionally deferred, remove it from the architecture and mark it as a non-goal; do not leave contradictory docs.

#### DATA-06 — `folio_range_id` is always NULL; audit coverage is partial

**Severity:** Medium
**Evidence:**
- `internal/billing/invoices.go:269-272` inserts `folio_range_id` as `NULL`
- `internal/billing/invoices.go:87-110` and `:141-175` allocate/lease ranges but never return the range ID
- `internal/billing/invoices.go:327, 412` writes `audit_log` only for invoice create/void
- No `audit_log` writes for product create/patch, price change, stock adjust, client upsert or settings patch (search: only `billing/invoices.go` inserts audit)
- `internal/httpapi/admin.go:409-411` reads `m.actor_label`, which no runtime path writes (only the migrator populates it, at `internal/migrate/apply.go:741`)

**Impact:** An invoice cannot be traced to its leased folio range, and the audit log cannot answer "who changed this price/stock/settings". `actor_label` is always empty. This contradicts `docs/plan.md:98` ("audit_log writes for every money or stock mutation").

**Recommendation:** Return the range ID from `LeaseRange`/`AllocateFolio` and store it. Add an `audit` application service used by every mutation, with actor, entity, before/after and IP. Either populate `actor_label` or remove it.

#### DATA-07 — Invoice lines trust client-supplied names and prices

**Severity:** Medium (business integrity; possibly intentional for offline bills)
**Evidence:** `internal/billing/invoices.go:27-32` (`LineInput.SKU/Name/UnitPriceMinor`), `:260-265` (subtotal from input), `:310-317` (line insert from input). There is no check that the SKU exists (it may be orphan by design), no check that the price matches the product, no `unit_price_minor >= 0` check, and no maximum quantity/line count beyond the HTTP body limit.

**Impact:** A cashier or a compromised device can issue a bill with arbitrary names and negative prices. The ledger will still balance, but the sales record is not trustworthy. For an internal receipt this may be an accepted risk, but it is not documented as one.

**Recommendation:** Decide explicitly: either the server is authoritative for price/name (look up the product and snapshot it), or the client is authoritative and the API must validate `unit_price_minor >= 0`, `qty` bounds, line count and currency. Record the decision in an ADR and add tests for negative/zero prices and unknown SKUs.

#### REST-01 — Cursor pagination exists only for products

**Severity:** Medium
**Evidence:**
- Products: `internal/httpapi/admin.go:33-48` (`cursor`, `limit`, `next_cursor`)
- Clients: `admin.go:445-456` (limit only)
- Invoices: `admin.go:562-571` (limit only)
- Movements: `admin.go:405-416` (limit only)
- Audit: `admin.go:744-752` (limit only)
- Jobs: `internal/jobs/queue.go:138-158` (limit only)
- `docs/architecture.md:136` says "Pagination: cursor-based (`?cursor=&limit=`), never offset"

**Impact:** Large tenants will receive truncated lists with no way to page. The API contract is inconsistent: one list is pageable, the rest are capped. This is a REST maturity and scalability gap.

**Recommendation:** Standardize a pagination envelope: `{items, next_cursor}` and a stable sort key per resource. Use keyset pagination (`(issued_at, id)`, `(created_at, id)`, `(sku)`). Add a shared helper and tests for first/last/empty pages.

#### REST-02 — PATCH/POST responses do not follow resource semantics

**Severity:** Medium
**Evidence:**
- `PATCH /v1/products/{id}` returns `{"status":"updated"}` (`admin.go:176`), not the updated product or 204
- `PATCH /v1/settings` returns `{"status":"updated"}` (`admin.go:739`)
- `POST /v1/products` returns `{id, sku}` with 201 but no `Location` (`admin.go:248`)
- `POST /v1/invoices` returns 201 but no `Location` (`admin.go:545`)
- `POST /v1/clients` always returns 200, including on creation (`admin.go:524`)
- `POST /v1/folios/lease` returns 201 but no `Location` (`admin.go:656`)
- `POST /v1/auth/device/register` returns 201 but no `Location` (`sync.go:61-66`)
- `POST /v1/jobs` returns 201 but no `Location` (`jobs.go:62`)
- `PATCH /v1/products/{id}` uses `COALESCE`, so a nil field keeps the old value and a non-nil empty string clears it; there is no way to set `category_id` to NULL (`admin.go:153-165`)

**Impact:** Clients cannot follow the standard "create -> Location -> GET" flow, and PATCH cannot express "clear this field". This is a contract consistency problem more than a fatal flaw.

**Recommendation:** Return the representation (or 204) from PATCH. Add `Location` on every 201. Use explicit `null` vs. omitted semantics in PATCH (pointers or a field mask). Consider `PUT` for full replacement of clients/settings.

#### REST-03 — Action-style routes and a path/body identity mismatch

**Severity:** Medium
**Evidence:**
- `POST /v1/products/{id}/price` (`server.go:92`) — an action; the body is a price patch
- `POST /v1/products/{id}/stock-adjust` (`server.go:93`) — an action; path ID ignored (see DATA-03)
- `POST /v1/folios/lease` and `/return` (`server.go:101-102`) — RPC verbs
- `POST /v1/sync/batch` (`server.go:112`) — RPC command (acceptable for a sync protocol, but document it)
- `POST /v1/auth/device/register` (`server.go:111`) — action (acceptable for auth)

**Impact:** The API is a mix of resource-oriented and RPC-oriented endpoints. That is not automatically wrong, but it must be a documented, consistent design choice. Today the docs call the API "REST" without distinguishing commands.

**Recommendation:** Either model them as subresources/commands with an explicit `/commands` or `:action` convention, or convert:
- `PATCH /v1/products/{id}` for prices (or `POST /v1/products/{id}/price-changes`)
- `POST /v1/products/{id}/stock-movements`
- `POST /v1/folio-ranges` / `PATCH /v1/folio-ranges/{id}` for lease/return
- `POST /v1/sync/batches` (plural resource) if you want strict noun phrasing
Document which endpoints are commands and why. Do not leave the path/body mismatch.

#### REST-04 — Idempotency is a body field, not the documented header

**Severity:** Medium
**Evidence:**
- `docs/architecture.md:134-135`: "`Idempotency-Key` required on every unsafe POST that creates money or stock rows"
- `internal/billing/invoices.go:53` `IdempotencyKey string \`json:"idempotency_key"\``
- `internal/billing/invoices.go:199-201` requires the body key
- `internal/httpapi/sync.go:140-145` checks `item.Invoice.IdempotencyKey`
- No handler reads the `Idempotency-Key` header. Stock adjustments (`admin.go:332-403`) have no idempotency key at all.

**Impact:** Integrators following the docs will send the header and get a 400. Retrying a stock adjustment can double-apply. The contract is ambiguous.

**Recommendation:** Read `Idempotency-Key` as the canonical transport header and map it into the service input. Keep the body field only for backward compatibility, with a deprecation note. Require it for invoice create and stock movements. Store the request hash and response (the unused `idempotency_keys` table is designed for this).

#### REST-05 — `GET /v1/sync/catalog` is a full snapshot, not a delta

**Severity:** Medium (documented as a deliberate scope decision in `docs/plan.md:109`)
**Evidence:** `internal/httpapi/sync.go:212-226` returns `snapshot.Products` with no `since` parameter, no tombstones and no cursor. `docs/architecture.md:186-187` promises `GET /v1/sync/catalog?since=` with delta + tombstones.

**Impact:** Every device downloads the whole catalog on every sync. At 245 products this is fine; at 5,000 it is wasteful and increases the offline sync window. The API contract and implementation disagree.

**Recommendation:** Keep the full snapshot as the documented fallback, but rename it (`GET /v1/sync/catalog-snapshot`) or implement `?since=<version>` with tombstones. The `catalog_version` infrastructure and `missing_from_source`/`retired` statuses already provide the data needed. Add an ETag to avoid re-downloading an unchanged snapshot.

#### REST-06 — Client "upsert" is a POST with ambiguous status

**Severity:** Medium
**Evidence:** `internal/httpapi/admin.go:483-525`: `POST /v1/clients` inserts or updates based on `id_number`, returns 200 in both cases; no client ID in the path; no `GET /v1/clients/{id}` or `PATCH /v1/clients/{id}` exists. `docs/architecture.md:170` lists `GET/POST/PATCH /v1/clients, /v1/clients/{id}`.

**Impact:** A client cannot be fetched or updated by ID. `POST` is not idempotent in the HTTP sense (it creates on first call, updates on second), and the response does not tell the caller which happened.

**Recommendation:** Model clients as a normal collection: `POST` creates (201 + Location), `PUT /v1/clients/{id}` upserts, `PATCH` partially updates, `GET` reads. If upsert-by-document is required for the biller, expose it as a dedicated command (e.g., `POST /v1/clients:upsert`) and document the semantics.

#### OPS-01 — The worker is single-threaded and never reclaims expired leases

**Severity:** Medium
**Evidence:**
- `internal/jobs/worker.go:46-67` runs one claim/execute loop; no goroutine pool
- `internal/jobs/worker.go:82-97` renews leases, but `Claim` (`queue.go:49-73`) only selects `status = 'queued'`
- If a worker dies while a job is `running`, no query moves it back to `queued` when `lease_until` passes; `Complete`/`Fail` update by `id` only, so a stale worker can still overwrite a job claimed by another worker
- `docs/architecture.md:335-341` describes a worker pool, concurrency limits and leases
- `internal/jobs/scheduler.go:54-105` selects due schedules without `FOR UPDATE SKIP LOCKED`; two instances would double-fire

**Impact:** Throughput is one job at a time; a crashed worker can strand a job in `running` forever; two API instances would duplicate scheduled jobs. This is an operational correctness gap, not a style issue.

**Recommendation:** Run N worker goroutines (configurable, per-tenant/type limits), reclaim `running` jobs whose `lease_until < now()` in the claim query, and include `locked_by = $worker` + `lease_until > now()` in `Complete`/`Fail` conditions. Protect the scheduler tick with `FOR UPDATE SKIP LOCKED` or an advisory lock. Add a test with a fake expired lease.

#### OPS-02 — Cache purge is registered but never triggered by writes

**Severity:** Medium
**Evidence:** `cmd/fastcatalogd/main.go:122-129` registers `cache.purge`; `jobs.Enqueue` is called only from the admin API (`internal/httpapi/jobs.go:57`) and tests. No write path enqueues `cache.purge`. `docs/architecture.md:324` says writes enqueue a purge job (Cloudflare tags).

**Impact:** The in-process catalog cache is invalidated directly (`s.invalidate()`), but Cloudflare is only purged if an admin manually enqueues a job. With `s-maxage=60` the staleness window is bounded, but the documented invalidation path does not exist.

**Recommendation:** Enqueue `cache.purge` from the catalog/stock write service after commit (or use an outbox row in the same transaction). Make the job idempotent and debounced per tenant. Add a test that a product update produces one purge job.

#### OPS-03 — Metrics and logs are too thin for the documented alerts

**Severity:** Medium
**Evidence:**
- `internal/httpapi/metrics.go:13-24` tracks only total requests, 5xx count and total duration; no route/status labels, no queue depth, no dead jobs, no sync failures, no oversold count, no DB pool stats
- `internal/httpapi/server.go:336-352` logs method/path/duration but not status, tenant, user or request ID in error logs
- `s.fail` (`admin.go:782-785`) logs the error without the request ID; the request logger runs after the handler and is not in the context
- `docs/architecture.md:411-412` promises alerts on 5xx rate, queue depth, dead jobs, sync failures and oversold count

**Impact:** The alerts described in the architecture cannot be implemented from the exposed metrics. Debugging a 500 requires correlating by timestamp, not request ID.

**Recommendation:** Add a request-scoped logger/context carrying `request_id`, `tenant_id`, `user_id`, route and status. Add Prometheus counters/histograms with bounded labels, plus gauges for queue depth, dead jobs, last sync status, oversold invoices and DB pool saturation. Keep the no-dependency approach if desired; the standard library is enough.

#### TEST-01 — Database tests silently skip; there is no CI

**Severity:** Medium
**Evidence:**
- All DB test helpers call `t.Skip` when `TEST_DATABASE_URL` is unset: `internal/db/helpers_test.go:10-19`, `internal/auth/service_test.go:20-22`, `internal/billing/invoices_test.go:28-30`, `internal/httpapi/auth_test.go:34-36`, `internal/jobs/jobs_test.go:22-24`, `internal/migrate/migrate_test.go:72-74`, `internal/source/importer_test.go:76-78`, `internal/stock/stock_test.go:18-20`
- `internal/catalog` has **0 tests** (`find` confirms no `*_test.go`)
- `go test ./...` is green with no database, but most of the important tests are skipped
- No `.github/` directory exists in this repository; `docs/plan.md` claims GitHub Actions CI/CD
- `Makefile:12-13` requires a pre-existing scratch cluster at `/tmp/opencode/pgsock:55432`

**Impact:** The local green build is not evidence that the ledger, auth, migrations or sync work. A regression can merge with all checks passing. The catalog cache (the core read path) has no unit tests.

**Recommendation:** Add a CI workflow with a PostgreSQL service container, run `make test` against it, and fail if DB tests are skipped. Add unit tests for `catalog.Filter`, `Page`, `Snapshot.Build`, the cache TTL/invalidation and the limiter. Add `go vet`, `gofmt -l`, `staticcheck`/`golangci-lint` and `govulncheck` to CI.

#### TEST-02 — The tenant query guard is a heuristic that gives false confidence

**Severity:** Medium
**Evidence:** `internal/db/query_guard_test.go:45` matches `\bFROM\s+([a-z_][a-z0-9_]*)`; `:50-95` only inspects string literals containing `FROM`; the check at `:91` merely asks whether the word `tenant_id` appears anywhere in the literal. It does not inspect `INSERT`, `UPDATE`, `DELETE`, `JOIN` without `FROM`, subqueries, dynamic SQL, or whether the predicate is actually on the scanned table.

**Impact:** A query like `SELECT ... FROM products, categories WHERE tenant_id = $1` passes even if one table is not tenant-filtered. Writes are not checked at all. The test's name suggests a stronger invariant than it provides.

**Recommendation:** Keep it as a fast lint, but add a real integration test with two tenants for every repository method. Use `EXPLAIN`/RLS or a database role that cannot see other tenants. Add a schema test for composite tenant FKs. Document the guard as a heuristic, not a guarantee.

### 3.3 Low

#### KISS-01 — Duplicated tenant/transaction boilerplate; `db.WithTenant` is dead code

**Severity:** Low
**Evidence:** 13 production `Begin` + `set_config` blocks (see ARCH-04). `db.WithTenant` is defined at `internal/db/tenant.go:17-35` and never called. `nullString` is defined three times (`httpapi/admin.go:814-819`, `billing/invoices.go:546-551`, `source/importer.go:283-288`). `billing.Get` (`invoices.go:423-463`) and `getTx` (`:480-517`) duplicate ~40 lines. The drift query is duplicated in `httpapi/jobs.go:100-112` and `stock/stock.go:85-108`. Error mapping is duplicated in `admin.go:787-798` and `sync.go:163-198`.

**Recommendation:** Use `db.WithTenant` everywhere, extract shared helpers into small packages (`platform/pgutil`, `httpapi/apierr`), and make `billing` expose one read function with an executor abstraction (`Queryer`) used by both pool and tx. This is a high-value, low-risk cleanup.

#### KISS-02 — Complexity hotspots are concentrated in the write path

**Severity:** Low
**Evidence (graph metrics):**

| Function | File | Lines | Complexity | Cognitive |
| --- | --- | ---: | ---: | ---: |
| `run` | `cmd/fastcatalog-migrate/main.go` | 125 | 34 | 69 |
| `Apply` | `internal/migrate/apply.go` | 124 | 29 | 29 |
| `run` | `cmd/fastcatalogd/main.go` | 139 | 29 | 35 |
| `Verify` | `internal/migrate/verify.go` | 154 | 28 | 35 |
| `inspectIssues` | `internal/migrate/inspect.go` | 119 | 28 | 43 |
| `Create` | `internal/billing/invoices.go` | 141 | 27 | 41 |
| `Import` | `internal/source/importer.go` | 110 | 20 | 24 |
| `Void` | `internal/billing/invoices.go` | 83 | 16 | 20 |

`cmd/fastcatalogd.run` is a composition root; some complexity is expected, but 139 lines with workers, scheduler, source setup and HTTP setup is hard to review. `billing.Create` is a single function doing validation, idempotency, folio allocation, client upsert, invoice insert, stock, lines, audit and reload. `source.Import` does fetch, breaker, hash, transaction, sync run, upsert, retire and snapshot.

**Recommendation:** Extract use-case functions (`validateCreateInput`, `resolveFolio`, `applyLines`, `recordAudit`) and test them independently. Split `cmd` wiring into `newHTTPServer`, `newWorker`, `newScheduler`. For the migrator, split per aggregate (products, invoices, movements) — it already has some helpers, but `Apply`/`Verify` still orchestrate too much.

#### KISS-03 — Untyped `map[string]any` responses; no OpenAPI contract

**Severity:** Low
**Evidence:** `internal/httpapi/admin.go:73-77, 114-119, 400-402, 435-438, 475-478, 591-595, 772-775`; `internal/httpapi/jobs.go:93-97, 114-117`; `internal/httpapi/sync.go:61-66, 221-225, 243-246`. Only `billing.Invoice`, `billing.Line` and `catalog.Product` are typed. No `openapi.yaml`/`swagger.json` exists.

**Impact:** A field rename can silently break the storefront; there is no generated client or contract test; API docs drift (see DOC-01). `map[string]any` also makes tests assert on JSON strings instead of types.

**Recommendation:** Define typed request/response DTOs per resource. Publish an OpenAPI 3.1 document (hand-written or generated with `oapi-codegen`) and validate responses in tests. This is also the "standardized service contract" SOA principle applied in-process.

#### KISS-04 — Importer and money parsing are fragile

**Severity:** Low
**Evidence:**
- `internal/source/importer.go:227` `strings.ReplaceAll(slugify(name), "-", "-")` is a no-op
- `internal/source/parse.go:99-112` parses `"1.234,56"` by deleting dots and replacing commas with dots; a plain `"1234.56"` becomes `123456` (100× too large)
- `internal/source/importer.go:267-273` hashes `%.2f` floats, so a tiny parse difference changes the snapshot hash
- `internal/source/importer.go:134-151` inserts the snapshot *after* product writes; the breaker path never gets here
- `internal/source/parse.go:55-70` computes `slugify(section)` twice and can return an empty prefix

**Impact:** A formatting change in the Sheet silently corrupts prices or hashes. The no-op is a clear sign the code was not reviewed. These are low-frequency but high-blast-radius because they feed the catalog.

**Recommendation:** Parse prices with a decimal library or explicit thousands/decimal separator rules; add table-driven tests for both `1.234,56` and `1234.56`; replace the no-op with the intended slug normalization; hash the raw values, not a float format; add a prefix fallback (`GEN`) when the section is empty.

#### KISS-05 — HTTP robustness is inconsistent across handlers

**Severity:** Low
**Evidence:**
- `listProducts` checks `rows.Err()` (`admin.go:79-82`); `listMovements` (`:423-440`), `listClients` (`:463-480`), `listInvoices` (`:578-597`), `listAudit` (`:759-777`) and `syncStatus` (`jobs.go:79-112`) do not
- `decodeJSON` (`server.go:294-302`) does not check `Content-Type`, does not reject trailing JSON, and maps a too-large body to 400 rather than 413
- `publicProduct` (`catalog.go:107-124`) sets `ETag`/public cache headers before the 404 lookup, so the 404 is cacheable for 60 s
- `sameOrigin` (`server.go:304-314`) permits a missing `Origin` and ignores the scheme
- `writeJSON` ignores encode errors (`server.go:355-362`)
- `statusRecorder` (`metrics.go:54-69`) does not implement `http.Flusher`/`Hijacker`/`Pusher`

**Impact:** Inconsistent error handling and caching semantics; a failed row iteration can be reported as a successful partial list. The 404 caching can hide a newly created product for up to a minute. The recorder limitation matters only if streaming is added.

**Recommendation:** Standardize a `readRows` helper that always checks `rows.Err()`. Require `application/json` on writes and use `http.MaxBytesReader` + 413. Set cache headers only on success. Use an Origin/Referer check with a trusted-proxy policy. If streaming is planned, implement the optional interfaces in the recorder.

#### KISS-06 — Cache and limiter edge behavior

**Severity:** Low
**Evidence:**
- `internal/catalog/cache.go:46-60` holds the mutex while running four database queries; every public request for that tenant blocks, and a canceled request cannot abort while waiting for the lock
- `internal/catalog/cache.go:78-93` never resets the backoff after a successful reconnect
- `internal/httpapi/limiter.go:28-41` never evicts expired buckets
- `internal/httpapi/limiter.go:8-15` explicitly assumes one API instance; horizontal scaling changes semantics

**Impact:** A slow database stall serializes all public reads; a reconnect loop can keep a 30 s delay after recovery; the limiter grows without bound. This is acceptable at current scale but should be documented as a single-instance constraint.

**Recommendation:** Load outside the lock with per-tenant singleflight; honor `ctx` while waiting; reset backoff on success; add periodic limiter eviction. If horizontal scaling is ever planned, move the cache/limiter to PostgreSQL/Redis or make them pluggable ports.

#### KISS-07 — Config and deployment drift

**Severity:** Low
**Evidence:**
- `internal/config/config.go:22-27` defines `SheetWriteEnable`, `KEK` and `RepoRoot`; `SheetWriteEnable`/`KEK` are only validated, never used; `RepoRoot` is never read; `internal/jobs/node.go:38` reads `FC_REPO_ROOT` directly instead of using `Config`
- `config.IsProduction` (`config.go:111`) only matches `"production"`; `"prod"` silently disables secure cookies (`main.go:147`)
- `deploy/nginx-fastcatalog.conf:67-69` proxies only `/healthz`; `/readyz` and `/metrics` are not explicitly routed (they fall into `location /`, currently 503)
- `deploy/nginx-fastcatalog.conf:56-65` proxies all authenticated API traffic without a `limit_req` zone

**Impact:** Dead configuration is confusing and can hide a missing feature (Sheet write-back). A typo in `FC_ENV` weakens cookies. Readiness and metrics may be unreachable behind nginx.

**Recommendation:** Remove or implement unused config fields; pass `Config` into `jobs` instead of reading env directly; normalize/validate `FC_ENV`; add explicit nginx locations for `/readyz` and `/metrics` (restrict the latter); add a login `limit_req` zone.

#### KISS-08 — Dead or unused schema and helpers

**Severity:** Low
**Evidence:**
- `idempotency_keys` table (`migrations/0001_init.sql:379-388`) is never used; invoices use their own key column
- ~~`api_tokens` table (`migrations/0004_api_tokens.sql`) is never used by Go code~~
  (now wired as scoped application tokens; see `fastcatalog-migrate api-token`)
- `source_connections` (`migrations/0001_init.sql:334-347`) is never used; the Sheet config comes from env
- `sku_aliases` (`:140-147`) is never written
- `product_skus` is written only by the migrator
- `auth.Rotate` (`service.go:174-194`), `auth.RevokeDevice` (`:262-274`) and `auth.ErrForbidden` (`:18`) are unused in production
- `/v1/admin/ping` (`server.go:70, 216-222`) is a debug route left in the production mux

**Impact:** Dead schema and dead code increase the maintenance surface and make the architecture look more complete than it is. `idempotency_keys` in particular duplicates the invoice key mechanism.

**Recommendation:** Either wire these features (idempotency table, API tokens, source connections, SKU aliases) or delete them and mark them as future work. Remove the debug route or gate it to non-production. Add a dead-code check (`staticcheck U1000`) to CI.

#### KISS-09 — Documentation contradicts the implementation

**Severity:** Low (but high cost for onboarding)
**Evidence and exact drift:**

| Document claim | Reality |
| --- | --- |
| `docs/architecture.md:130-131` tenant from session/device | Fixed `Deps.TenantID` (`main.go:53-57`, `admin.go:24`) |
| `docs/architecture.md:134-135` `Idempotency-Key` required | Body field only (`billing/invoices.go:53, 199-201`) |
| `docs/architecture.md:136` cursor pagination everywhere | Only products (`admin.go:33-48`); other lists limit-only |
| `docs/architecture.md:186-187` `GET /v1/sync/catalog?since=` delta + tombstones | Full snapshot (`sync.go:212-226`); `docs/plan.md:109` calls it intentional |
| `docs/architecture.md:240-241` repository helper every query goes through | No repository layer; `db.WithTenant` unused; SQL in `httpapi` |
| `docs/architecture.md:247-262` SKU aliases / name matching | Importer matches exact SKU only (`importer.go:170-173`) |
| `docs/architecture.md:254-260` every import run recorded | Breaker path returns before `sync_runs` (`importer.go:65-81`) |
| `docs/architecture.md:294-305` session 12 h sliding, rotated on login | `Authenticate` does not extend; `Rotate` unused |
| `docs/architecture.md:324` writes enqueue a Cloudflare purge | Only a manual job exists; no write enqueues it |
| `docs/architecture.md:335-341` worker pool, concurrency limits | One worker loop (`worker.go:46-67`) |
| `docs/architecture.md:161-179` admin route table | Many routes missing (categories, images, invoice PDF, descriptions, admin drive, biller health/settings) |
| `docs/architecture.md:194-196` RLS deferred, repository filters | No RLS, no repository; query-guard heuristic only |
| `docs/plan.md:66` repository helper | Unused `db.WithTenant` |
| `docs/plan.md:72` tenant isolation test | Test only checks `/auth/me`, not data access (`auth_test.go:198-219`) |
| `docs/plan.md:98` audit every money/stock mutation | Only invoice create/void (`billing/invoices.go:327, 412`) |
| `docs/architecture.md:117` dependencies include `google.golang.org/api/sheets` | `go.mod` uses `golang.org/x/oauth2` + raw HTTP (`source/sheets.go`) |
| `docs/architecture.md:119-121` in-repo ~90-line migration runner | `internal/db/migrate.go` is 290 lines and parses goose markers |
| `README.md:57-78` "what the tests enforce" | Most DB tests skip without `TEST_DATABASE_URL`; no CI |

**Recommendation:** Treat the docs as a specification and reconcile them before the cutover. Add an ADR folder and update `docs/architecture.md` to distinguish "implemented", "planned" and "non-goal". Add a docs test (link check + route list generated from the mux) if possible.

#### KISS-10 — Smaller correctness and consistency items

**Severity:** Low
**Evidence / items:**
- `internal/billing/invoices.go:255-256` ignores `json.Marshal` errors for client/receipt snapshots
- `internal/httpapi/admin.go:800-812` silently clamps invalid limits to a fallback instead of returning 400
- `internal/httpapi/admin.go:483-524` accepts any client name/email length; no validation beyond `name != ""`
- `internal/httpapi/server.go:294-302` has no maximum field count/depth protection beyond 1 MB
- `internal/httpapi/admin.go:562-598` returns internal `stock_status` and `oversold` in a list; fine, but no filter by date/client
- `internal/httpapi/admin.go:744-777` audit list omits actor, before/after and IP, which makes the audit log less useful than the table supports
- `internal/billing/invoices.go:276` computes clock skew as `issued_at - now`; the sign convention should be documented and tested
- `internal/jobs/queue.go:111` `time.Minute << (attempts-1)` can overflow for very large attempts (bounded by max 5 today; safe but implicit)
- `internal/httpapi/metrics.go:24` sums milliseconds in an `int64`, which is not a histogram and cannot produce p95
- `internal/httpapi/server.go:135-137` login checks Origin, but a missing Origin is accepted; non-browser clients must be allowed intentionally
- `internal/httpapi/server.go:137` CSRF response code `403` with code `csrf` is fine; consider `419`/documented code

**Recommendation:** Handle these as cleanup tickets after the high/medium items. None is urgent, but together they make the API feel inconsistent.

---

## 4. SOLID analysis

| Principle | Verdict | Evidence | Recommendation |
| --- | --- | --- | --- |
| **S**ingle Responsibility | ❌ | `admin.go` is 819 lines / six resources; `billing.Create` does nine jobs (`invoices.go:195-335`); `source.Import` does seven (`importer.go:50-159`); `cmd/fastcatalogd.run` wires everything (`main.go:38-176`) | Split by use case/resource; keep handlers translation-only |
| **O**pen/Closed | ⚠️ | Adding a route requires editing `server.go:58-114`; adding a job type uses a registry (`worker.go:41-43`, `main.go:79-132`) which is good; `syncBatch` uses a switch (`sync.go:138-203`) | Keep the job registry; consider a route table grouped by context; avoid switch growth by dispatching commands to handlers |
| **L**iskov Substitution | ✅ | Interfaces are narrow and substitutable: `Pinger` (`server.go:25-28`), `Source` (`importer.go:19-22`); `Handler` is a named function type (`worker.go:12-13`). No inheritance traps found. | Preserve this; do not widen these interfaces |
| **I**nterface Segregation | ❌ | `Deps` (`server.go:31-41`) forces every handler and test to depend on the pool, auth, catalog, limiter and tenant, even when unused. `httpapi` tests need a full server for a health check (`server_test.go:20-28`). | Per-group dependency structs (`publicDeps`, `adminDeps`, `syncDeps`) or constructor injection of the service interfaces each group needs |
| **D**ependency Inversion | ❌ | High-level handlers call `*pgxpool.Pool` directly; domain functions take `pgx.Tx`; `auth.Service` and `catalog.Cache` are concrete in `Deps`. Only `Pinger`/`Source` are abstracted. | Define repository/service ports at consumer boundaries; implement in `postgres` adapters; keep `pgx` out of `httpapi` and domain models |

**Most valuable SOLID fix:** DIP + SRP for the product/invoice write paths. Everything else improves once those two are addressed.

---

## 5. KISS analysis

### 5.1 What is genuinely good

- **No framework, no ORM, no code generation.** `go.mod` has seven direct dependencies; the HTTP layer uses Go 1.22 `net/http` patterns. This is the right call for the team size.
- **One binary, embedded migrations.** `cmd/fastcatalogd` + `migrations` embed; deployment is a static binary and a systemd unit.
- **Explicit SQL.** Easier to audit than ORM-generated SQL, especially for tenant filters and `FOR UPDATE SKIP LOCKED`.
- **Ledger + projection.** `stock_movements` is the truth; `products.quantity` is a projection (`stock/stock.go:24-72`). This is the correct inventory model.
- **Money in minor units + rate snapshot.** `billing/invoices.go` and the schema consistently use `bigint` minor units; no floats in the invoice path (the importer's float parsing is the exception).
- **No cascading deletes; retire instead.** `ON DELETE RESTRICT` and status fields are consistent in the schema and docs.
- **Small read model.** `catalog.Snapshot` + in-memory cache is simple and appropriate for 240 products.
- **Good HTTP hygiene.** `problem+json`, `ETag`, `Cache-Control`, request IDs, body limit, timeouts, graceful shutdown.
- **Good security primitives.** Argon2id with per-user salt, SHA-256 token hashes, httpOnly/SameSite cookies, RBAC, parameterized SQL, constant-time password comparison.

### 5.2 Where KISS is violated

| Theme | Cost | Fix |
| --- | --- | --- |
| Duplicated tenant transaction boilerplate (13×) | Every new write copies six lines and can forget `set_config` | Use `db.WithTenant` |
| Duplicated helpers (`nullString` 3×, `Get`/`getTx`, drift query, error mapping) | Drift between copies | One helper per concept |
| 819-line `admin.go` | Hard to review, merge conflicts, no clear ownership | Split by resource |
| Untyped `map[string]any` DTOs | Contract drift, weak tests | Typed DTOs + OpenAPI |
| Custom goose-marker parser (290 lines) | Reimplements a solved problem | Use `goose`/`tern` or simplify the file format |
| Per-row importer updates + per-row triggers (`0002_catalog_version.sql:5-30`) | N updates + N notifications per import | Statement-level trigger or batch update; suppress notify during bulk loads |
| `map`-based limiter with no eviction | Unbounded memory | Eviction + trusted proxy |
| Two idempotency mechanisms (`idempotency_keys` and `invoices.idempotency_key`) | Confusing contract | Pick one; likely the invoice key + a generic table for other endpoints |

**KISS verdict:** Keep the stdlib/no-ORM direction. Remove duplication and enforce boundaries; do not replace it with a framework.

---

## 6. REST audit

### 6.1 What is REST-correct

- Base path `/v1`; plural nouns for collections; path parameters for identity.
- Correct use of `GET`, `POST`, `PATCH`; `204` for logout and folio return.
- `201 Created` for products, invoices, devices, folios and jobs.
- `application/problem+json` with a stable `code`.
- `ETag` from `catalog_version` and conditional `304`.
- `Cache-Control` split between public and `no-store` for authenticated routes.
- Idempotency concept for invoice creation (implementation needs work).
- No HATEOAS — acceptable for an internal API, but then document that it is a pragmatic REST API, not Level 3.

### 6.2 Route-by-route assessment

| Route | Verdict | Issue |
| --- | --- | --- |
| `GET /healthz`, `/readyz` | ✅ | `/readyz` not exposed by nginx |
| `GET /metrics` | ⚠️ | Unauthenticated if exposed; no `limit_req`/allowlist |
| `POST /v1/auth/login` | ✅ | Origin check; no CSRF token; rate-limit key blind to proxy |
| `POST /v1/auth/logout` | ✅ | 204; Origin check |
| `GET /v1/auth/me` | ✅ | Returns principal; fixed tenant not used for data |
| `POST /v1/auth/device/register` | ⚠️ | 201, no Location; no refresh route (`docs` promises one) |
| `GET /v1/public/tenant` | ⚠️ | Fixed tenant, not Host-resolved |
| `GET /v1/public/version` | ✅ | ETag/cache |
| `GET /v1/public/categories` | ✅ | Full list; fine for size |
| `GET /v1/public/catalog` | ✅ | Cursor, filter, ETag; in-memory filter |
| `GET /v1/public/catalog/{sku}` | ⚠️ | 404 gets public cache headers (`catalog.go:113-116`) |
| `GET /v1/products` | ✅ | Cursor; but response is untyped |
| `POST /v1/products` | ⚠️ | 201, no Location; no `Idempotency-Key` |
| `GET /v1/products/{id}` | ✅ | 400 on malformed UUID; acceptable |
| `PATCH /v1/products/{id}` | ❌ | Returns `{"status":"updated"}`; cannot clear nullable fields |
| `POST /v1/products/{id}/price` | ⚠️ | Action route; should be PATCH or a price-change resource |
| `POST /v1/products/{id}/stock-adjust` | ❌ | Path ID ignored; body carries the real ID (DATA-03) |
| `GET /v1/stock/movements` | ⚠️ | Limit only; no cursor/date filter |
| `GET /v1/clients` | ⚠️ | Limit only; no cursor |
| `POST /v1/clients` | ❌ | Upsert-via-POST; 200 on create; no Location |
| `GET /v1/invoices` | ⚠️ | Limit only; no cursor/date/status filter beyond status |
| `POST /v1/invoices` | ⚠️ | 201, no Location; idempotency in body; no header |
| `GET /v1/invoices/{id}` | ✅ | Typed `billing.Invoice` |
| `POST /v1/invoices/{id}/void` | ⚠️ | Action route; acceptable as a command, document it |
| `POST /v1/folios/lease` | ⚠️ | RPC verb; no Location; no range ID |
| `POST /v1/folios/return` | ⚠️ | RPC verb; 204 |
| `GET /v1/settings` | ⚠️ | Viewer can read all sections |
| `PATCH /v1/settings` | ⚠️ | Single section/value; returns status string |
| `GET /v1/audit` | ⚠️ | Limit only; omits actor/before/after |
| `GET /v1/jobs` | ⚠️ | Limit only |
| `POST /v1/jobs` | ⚠️ | Any type/payload; no allowlist |
| `GET /v1/jobs/{id}` | ✅ | Typed `jobs.Job` |
| `GET /v1/sync/status` | ⚠️ | Duplicates stock drift logic |
| `POST /v1/sync/batch` | ⚠️ | Command endpoint; acceptable, but idempotency race |
| `GET /v1/sync/catalog` | ❌ | Full snapshot despite `?since=` contract |
| `POST /v1/sync/heartbeat` | ✅ | Simple presence update |

### 6.3 Missing routes from the documented contract

`docs/architecture.md:161-179` lists these targets that do not exist:

- `POST /v1/auth/device/refresh`
- `GET/POST/PATCH /v1/categories`, `/v1/categories/{id}`
- `GET/PATCH /v1/clients/{id}`
- `POST /v1/products/{id}/images`, `POST /v1/products/{id}/images/{imageId}/rotate`
- `POST /v1/invoices/{id}/pdf`
- `POST /v1/descriptions/queue`, `GET /v1/descriptions/status`, `POST /v1/descriptions/{id}/approve`
- `GET/POST /v1/admin/drive/upload-folder`, `/v1/admin/biller/health`, `/v1/admin/biller/settings`, `/v1/admin/catalog-source`, `/v1/admin/drive/debug`, `/v1/admin/drive/images`
- `GET /v1/sync/catalog?since=` delta/tombstones

Some are explicitly out of scope in `docs/plan.md`; the report lists them because the architecture document presents them as the contract. Mark them as planned/non-goal.

### 6.4 REST score: 6/10

The foundation is good. The deductions are for inconsistent pagination, action-style endpoints, weak PATCH/create semantics, body-vs-header idempotency and a full-snapshot endpoint presented as a delta.

---

## 7. Security and tenancy summary

### 7.1 Strengths

- Argon2id `m=64MiB, t=3, p=2` (`auth/password.go:28-34`), per-user salt, constant-time comparison.
- Session/device tokens are random 32-byte values; only SHA-256 hashes are stored (`auth/password.go:119-134`).
- Cookie flags: `httpOnly`, `SameSite=Lax`, `Secure` in production (`server.go:224-238`).
- RBAC by route group and minimum role (`server.go:78-114`, `auth/rbac.go`).
- `X-Tenant` is ignored; tenant comes from the session/device in auth (`auth_test.go:198-219`) — but see SEC-01 for data access.
- Parameterized SQL everywhere; no string interpolation of user values (except `ILIKE` concatenation inside SQL, still parameterized at `admin.go:454`).
- 1 MB body limit and `DisallowUnknownFields` (`server.go:294-302`).
- Login origin check and rate limiting.
- No secrets in the repo; `.env.example` placeholders.

### 7.2 Gaps

- Tenant from fixed config, not principal (SEC-01).
- No composite tenant FKs/RLS (SEC-02).
- Rate limiter blind to real IP and unbounded (SEC-03).
- CSRF only on login/logout (SEC-04).
- Settings readable by viewers; job types unrestricted (SEC-05).
- No `Content-Security-Policy`, `X-Content-Type-Options`, `Referrer-Policy` at the app layer; nginx may add some, but they are not in the config.
- `SecureCookie` inferred from `FC_ENV == "production"`; a typo weakens cookies (KISS-07).
- No session sliding/rotation; `Rotate` exists but is not wired.
- No account lockout policy beyond the in-memory limiter.
- No audit for product/stock/settings changes.
- `GET /metrics` unauthenticated if exposed.
- No dependency/vulnerability scan in CI.

---

## 8. Testing, build and operations

### 8.1 What was executed

| Command | Result |
| --- | --- |
| `go build ./...` | ✅ Pass |
| `go vet ./...` | ✅ Pass |
| `gofmt -l .` | ✅ No files reported |
| `go test ./...` | ✅ Pass, but DB tests skipped without `TEST_DATABASE_URL` |
| `go version` | `go1.22.2 linux/amd64` |
| `staticcheck` / `golangci-lint` / `govulncheck` | Not installed / not configured |
| `.github/` | Absent |

### 8.2 Test inventory

| Package | Tests | Notes |
| --- | ---: | --- |
| `internal/httpapi` | 23 | Best coverage; health/ready unit tests, DB-backed auth/catalog/sync tests |
| `internal/auth` | 13 | Hashing, login, sessions, devices, tenant scoping |
| `internal/migrate` | 7 | Snapshot/apply/verify/delta; DB-backed |
| `internal/db` | 6 | Migrations, schema, query guard; DB-backed |
| `internal/jobs` | 6 | Queue, scheduler, Cloudflare; DB-backed |
| `internal/source` | 5 | Parse/import/breaker; DB-backed |
| `internal/billing` | 5 | Folio concurrency, idempotency, void; DB-backed |
| `internal/stock` | 3 | Ledger/drift; DB-backed |
| `internal/config` | 4 | Env validation; pure unit |
| `internal/catalog` | **0** | No tests for cache/filter/page/build |
| `cmd/*` | **0** | No tests for wiring/CLI |

### 8.3 Gaps

- No CI; the "green" local run is shallow.
- No two-tenant integration test for data access.
- No concurrent idempotency test.
- No test for the breaker being recorded in `sync_runs`.
- No test for `adjustStock` path/body disagreement.
- No test for `PATCH` clearing fields.
- No benchmark for the p95 gate in `docs/plan.md:86`.
- No contract tests / OpenAPI validation.
- No fuzz tests for `decodeJSON`, price parsing or SKU generation.
- No `govulncheck`/dependency scan.

### 8.4 Operations

- Graceful shutdown with 15 s timeout (`main.go:170-175`); server timeouts set (`main.go:149-152`).
- `/healthz` always 200; `/readyz` pings DB with a 2 s timeout (`server.go:119-132`).
- JSON logs via `slog`; request log lacks status/tenant/user (`server.go:336-352`).
- Metrics are process-wide counters; no queue/DB/business metrics (`metrics.go`).
- Backup/restore scripts exist (`deploy/backup.sh`, `deploy/restore-drill.sh`); alerting is unchecked in `docs/plan.md:162`.
- nginx caches `/v1/public/` for 10 s (app says 60 s), proxies `/v1/` uncached, and currently returns 503 for `/` until Astro is wired (`deploy/nginx-fastcatalog.conf:40-83`).
- systemd units exist for the API and Astro (`deploy/*.service`); no worker unit because workers run in-process.

---

## 9. Prioritized remediation roadmap

This is a recommendation, not an implementation. Effort is approximate for one developer familiar with the code.

### Phase 0 — Quick wins (1–2 days, highest impact)

| Item | Findings | Effort |
| --- | --- | --- |
| Derive tenant from `principal.TenantID`; reject mismatches | SEC-01 | S |
| Fix `stock-adjust` path/body identity | DATA-03 | S |
| Make invoice idempotency atomic and stop masking DB errors | DATA-01, DATA-02 | M |
| Add `Location` on 201; return representation/204 from PATCH | REST-02 | S |
| Read `Idempotency-Key` header; keep body alias | REST-04 | S |
| Fix rate limiter (trusted proxy + eviction) | SEC-03 | S |
| Add `rows.Err()` everywhere; no-store 404s; content-type check | KISS-05 | S |
| Reconcile docs with code; mark planned/non-goal | KISS-09 | S |
| Add a CI workflow with PostgreSQL and fail on skipped DB tests | TEST-01 | M |

### Phase 1 — Boundary extraction (1–2 weeks, structural)

1. Introduce application services for products, clients, invoices, settings and ops.
2. Move SQL from `httpapi` into `postgres` adapters; declare repository ports.
3. Replace `Deps.Pool` with service interfaces per route group.
4. Use `db.WithTenant` (or a `UnitOfWork` port) for every transaction.
5. Add typed DTOs and an OpenAPI document; validate responses in tests.
6. Add an import-boundary test:
   - `internal/httpapi` must not import `pgx`/`pgxpool`
   - `internal/<domain>` must not import `net/http`
   - cross-context imports only through exported service interfaces

**Definition of done:** no SQL string literal in `internal/httpapi`; every handler ≤ ~40 lines; all money/stock writes go through one service transaction; `go test` can run without a database for the unit layer.

### Phase 2 — Hardening (1 week)

1. Worker concurrency, expired-lease reclaim, stale-worker guards, scheduler locking (OPS-01).
2. Enqueue `cache.purge` from write services; debounce per tenant (OPS-02).
3. Audit every mutation; store before/after/actor/IP (DATA-06).
4. Composite tenant FKs and/or RLS; two-tenant integration test (SEC-02).
5. Metrics with bounded labels; request-scoped logger with request ID (OPS-03).
6. Session sliding/rotation; remove or wire `Rotate`/`RevokeDevice` (KISS-08).
7. Backfill the importer breaker record and alias logic, or mark them non-goals (DATA-04, DATA-05).

### Phase 3 — Optional service extraction (only if a trigger appears)

Do **not** start here. Split only if one of these becomes true:

- A second team needs independent deployment/ownership.
- Ingestion (Sheet/LLM/image) needs independent scaling or failure isolation.
- A public/partner API needs a stable, versioned contract.
- Compliance requires data isolation.

The first candidates are **ingestion** (external I/O, slow, failure-prone) and **billing** (money, audit, external devices). Catalog reads can stay in the monolith behind a cache for a long time.

---

## 10. Acceptance criteria for "standard backend design"

Use these as a checklist in the next architecture review:

- [ ] `go list` dependency rules are enforced by a test: no `pgx` in `httpapi`/domain; no `net/http` in domain; no cross-context SQL.
- [ ] Every HTTP route is in an OpenAPI 3.1 document; response shapes are typed; contract tests pass.
- [ ] Every write use case has one explicit transaction boundary and one audit record.
- [ ] Every mutation that creates money/stock accepts `Idempotency-Key` and is concurrency-safe.
- [ ] Tenant comes from the authenticated principal; a two-tenant test proves isolation for reads and writes.
- [ ] Every list endpoint supports cursor pagination with a stable sort.
- [ ] `PATCH` returns the representation (or 204); every `201` has `Location`.
- [ ] 80%+ unit coverage on domain rules; DB integration tests run in CI against PostgreSQL.
- [ ] Metrics cover request rate/latency/errors by route, queue depth, dead jobs, sync status, oversold count and DB pool.
- [ ] Logs carry `request_id`, `tenant_id`, `user_id`, route, status and latency.
- [ ] Docs distinguish implemented, planned and non-goal; ADRs record the modular-monolith decision and the tenancy model.
- [ ] A security scan (`govulncheck`) and a linter (`staticcheck`/`golangci-lint`) run in CI.

---

## 11. What is already good (do not lose it)

1. **The domain vocabulary is right.** `auth`, `catalog`, `stock`, `billing`, `source`, `jobs` are the correct bounded contexts for this business. The fix is enforcement, not renaming.
2. **The ledger design is solid.** `stock_movements` + projection + `external_ref` uniqueness + nightly reconciliation is the right inventory model.
3. **Money handling is mostly disciplined.** Integer minor units, rate snapshot, line snapshots. The only float is in ingestion (`source/parse.go`), which is fixable.
4. **No hard deletes and no cascades.** The schema uses `ON DELETE RESTRICT` and status transitions. This is exactly what a billing system needs.
5. **The HTTP foundation is good.** Standard library, `/v1`, problem+json, ETag, cache headers, request IDs, timeouts, graceful shutdown.
6. **Security primitives are correct.** Argon2id, token hashing, httpOnly/SameSite cookies, RBAC, parameterized SQL.
7. **The test intent is strong.** Folio concurrency, idempotency replay, ledger balance, breaker behavior and tenant query guard are the right things to test. They need to actually run in CI.
8. **The deployment is appropriately simple.** One binary, systemd, nginx, PostgreSQL. This is the right operational shape for the scale.

---

## Appendix A — Route inventory vs. documented contract

| Implemented | Documented but missing | Notes |
| --- | --- | --- |
| `POST /v1/auth/login`, `/logout`, `GET /me` | `POST /v1/auth/device/refresh` | `Rotate` exists but is not exposed |
| `POST /v1/auth/device/register` | — | 201, no Location |
| `GET /v1/public/{tenant,version,categories,catalog,catalog/{sku}}` | — | Fixed tenant; product 404 cache |
| `GET/POST/PATCH /v1/products`, `/v1/products/{id}` | product image routes | No DELETE by design |
| `POST /v1/products/{id}/price` | — | Action route |
| `POST /v1/products/{id}/stock-adjust` | — | Path ID ignored |
| `GET /v1/stock/movements` | — | Limit only |
| `GET/POST /v1/clients` | `GET/PATCH /v1/clients/{id}` | Upsert semantics |
| `GET/POST /v1/invoices`, `GET /v1/invoices/{id}`, `POST /{id}/void` | `POST /v1/invoices/{id}/pdf` | No PDF endpoint |
| `POST /v1/folios/lease`, `/return` | — | RPC verbs |
| `GET/PATCH /v1/settings` | — | Viewer read-all |
| `GET /v1/audit` | — | Limit only; partial fields |
| `GET/POST /v1/jobs`, `GET /v1/jobs/{id}` | — | No type allowlist |
| `GET /v1/sync/status` | — | Duplicates drift logic |
| `POST /v1/sync/batch`, `GET /v1/sync/catalog`, `POST /v1/sync/heartbeat` | `?since=` delta | Full snapshot |
| `/healthz`, `/readyz`, `/metrics` | — | `/readyz`/`/metrics` not in nginx |
| — | categories CRUD, descriptions, admin drive/biller routes, catalog-source | Listed in `docs/architecture.md:161-179` |

## Appendix B — Review limitations

- No production/staging database was inspected; tenant-cardinality and data-volume assumptions come from the docs and fixtures.
- Database-backed tests were skipped because no `TEST_DATABASE_URL` was available in this environment. The report distinguishes static findings from behaviors that are only covered by those tests.
- No runtime load, penetration or failure-injection testing was performed.
- The storefront/consumer repository was out of scope; contract drift was assessed from this repository's docs and handlers.
- The `codebase-memory` graph was used for structure, complexity and dependency evidence; all consequential claims were verified against source.

---

*End of report.*
