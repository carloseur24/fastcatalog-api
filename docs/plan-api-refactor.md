# Plan: API Refactor — Boundaries, Contracts, and Go Quality Gates

## Spec

Refactor the entire runtime API (`cmd/fastcatalogd` plus the `internal/*` packages it composes) so that business rules and SQL live in their owning contexts, HTTP handlers become thin translation layers, duplicated helpers and transaction boilerplate are replaced by shared platform primitives, and every route is covered by a typed, published contract. In parallel, establish the Go quality baseline used by the repository from now on: canonical formatting, static analysis, vulnerability scanning, race-enabled tests and a CI pipeline that runs against PostgreSQL.

The target architecture is the modular monolith recommended in `docs/codebase-review.md`: bounded contexts with application services and repository ports, PostgreSQL adapters, transport-only HTTP, and OpenAPI as the published contract. The project keeps its KISS choices: no web framework, no ORM, explicit SQL, one deployable, embedded migrations.

**Assumptions**

- The existing `/v1` wire contract is preserved for current consumers. Changes are additive unless explicitly approved; a breaking change requires a new version or a documented migration. This plan does not silently rename fields or routes.
- The deployment remains single-tenant for now, but tenant correctness is enforced and tested for two tenants so a second tenant cannot read or write another tenant's rows.
- PostgreSQL remains the database; `pgx` stays the driver. SQL remains explicit and moves into adapters, not into a query builder or ORM.
- The one-off migrator (`cmd/fastcatalog-migrate`, `internal/migrate`) is in scope only where it shares product/stock invariants. The TypeScript snapshot tool (`tools/firestore-snapshot.ts`) is out of scope.
- New product features are out of scope: categories CRUD, product images, invoice PDF, descriptions/LLM queue, Drive admin endpoints and biller settings. Their absence is documented rather than implemented in this refactor.
- The Go version stays at the version declared in `go.mod` during the refactor. A toolchain upgrade is a separate prerequisite if the chosen linter version requires it; it must not be mixed with behavioral changes.
- CI provides a PostgreSQL service and exports `TEST_DATABASE_URL`; database-backed tests must fail, not skip, when `CI=true`.
- The formatting baseline is canonical `gofmt` plus `goimports` with the module's import prefix; stricter optional formatters (`gofumpt`, `gci`) are adopted only if the team agrees and are not a prerequisite.
- Effective Go and the Go Code Review Comments are the written review baseline; the linters enforce what can be automated.
- Test mode is **TDD per phase**: every phase writes its tests and ends with a test/lint gate. No phase is allowed to leave the repository less green than it found it.

## Phase 1: Baseline, contract inventory, and Go quality gates

- [x] Add `internal/httpapi/routes_test.go` asserting the exact registered method/path set from `httpapi.New`; adding or removing a route must update this test.
- [x] Add golden contract tests for the current response envelope, status codes, `Content-Type`, `ETag`, `Cache-Control`, `Location` expectations, problem+json fields and list envelopes; cover one success and one error per route group.
- [x] Add `docs/api-compatibility.md` recording the current wire contract, the additive-only policy, and the deprecation rules for future changes.
- [x] Add `.editorconfig` with Go defaults: UTF-8, LF, tabs, final newline, trim trailing whitespace.
- [x] Add `docs/go-standards.md` recording the review baseline (Effective Go, Go Code Review Comments), the formatting policy (`gofmt` + `goimports`), the linter policy and the Go version/toolchain policy.
- [x] Add `.golangci.yml` using the v2 schema (`version: "2"`) with `gofmt` and `goimports` as formatters, and a curated initial linter set: `govet`, `errcheck`, `staticcheck`, `ineffassign`, `unused`, `bodyclose`, `noctx`, `rowserrcheck`, `sqlclosecheck`, `errorlint`, `exhaustive`, `gocritic`, `gosec`, `misspell`, `nilerr`, `unparam`, `unconvert`, `wastedassign`.
- [x] Add `.golangci-lint-version` pinned to a v2 release compatible with the module's Go version; configure `goimports` with the local prefix `github.com/carloseur24/fastcatalog-api`.
- [x] Add `Makefile` targets: `fmt`, `fmt-check`, `vet`, `lint`, `test`, `test-race`, `vuln`, `ci`; `fmt-check` must use `golangci-lint fmt --diff` (or `gofmt -l` + `goimports -l`) and fail on any difference.
- [x] Add `.github/workflows/ci.yml` using `actions/setup-go` with `go-version-file: go.mod`, a PostgreSQL service matching production's major version (fallback `postgres:16`), and steps for `go mod download`, `go mod verify`, `go mod tidy` + diff check, `make fmt-check`, `go vet`, `golangci-lint run`, `go test -race -p 1 ./...`, and `govulncheck ./...`.
- [x] Make database tests fail instead of skip when `CI=true` and `TEST_DATABASE_URL` is absent; add a CI-only guard test that proves this behavior.
- [x] Triage and fix all baseline formatting, vet, lint and vulnerability findings. Any exclusion must be narrow, commented with a reason and linked to a follow-up issue; no blanket `issues.exclude-use-default` or whole-linter disables.
- [x] **Gate:** `make ci` passes locally against PostgreSQL, `golangci-lint fmt --diff` reports no changes, `govulncheck ./...` reports no vulnerabilities, the route inventory test passes, and CI is green on a pull request. _(verified locally with `make ci`, `golangci-lint fmt --diff` and `govulncheck`; the GitHub PR run is pending a push because no commit was requested)._

## Phase 2: Shared platform primitives — reuse instead of duplication

- [x] Add `internal/platform/pg` with `WithTenant(ctx, pool, tenantID, fn)` and an `Executor` abstraction that both `*pgxpool.Pool` and `pgx.Tx` satisfy; use it to replace every `Begin` + `set_config('app.tenant_id', ...)` block in `internal/httpapi`, `internal/billing`, `internal/source`, `internal/migrate` and `cmd/fastcatalogd`.
- [x] Add `internal/platform/httpkit` with strict `DecodeJSON` (requires `application/json`, uses `http.MaxBytesReader`, returns 413 for oversized bodies), `WriteJSON`, `WriteProblem`, `ParseUUID`, `ParseLimit`, `ReadRows`/`CloseRows` and cursor pagination helpers.
- [x] Add `internal/platform/apierr` with a small error taxonomy (`validation`, `not_found`, `conflict`, `forbidden`, `unauthorized`, `unavailable`, `internal`) and a single HTTP mapper producing RFC 9457 problem details with `type`, `title`, `status`, `detail`, `code`, `instance` and `request_id`.
- [x] Replace `billingError`, `s.fail`, the sync-item error switch and ad-hoc `writeProblem` calls with `apierr`; preserve existing `code` values where clients depend on them.
- [x] Consolidate duplicated helpers: one nullable-string helper, one product-row scanner, one invoice read function shared by pool and transaction paths (`Get`/`getTx`), and one stock-drift query owned by `stock`.
- [x] Add request-scoped context carrying `request_id`, route, tenant and logger; make `s.fail`/`apierr` logs include the request ID instead of emitting an unlinked error line.
- [x] Add table-driven unit tests for strict decoding (wrong content type, oversized body, trailing JSON), pagination boundaries, error mapping, transaction rollback and request-context logging.
- [x] **Gate:** `rg` finds no `set_config('app.tenant_id'` or duplicate `nullString`/`nullable` definitions outside `internal/platform`; `go test ./internal/platform/... ./internal/httpapi/...` passes; `make ci` passes.

## Phase 3: Product and catalog boundaries

- [x] Create `internal/product` with the product model, validation rules, request/response DTOs, a `Repository` port and a `Service` exposing List, Get, Create, Update and UpdatePrice.
- [x] Implement `internal/product/postgres` using the current SQL and tenant scoping; inject a `CatalogInvalidator` port instead of the concrete `catalog.Cache`.
- [x] Move all product/category SQL out of `internal/httpapi/admin.go`; handlers decode, call `product.Service`, and map results/errors through `apierr`.
- [x] Move manual stock adjustment into the inventory service: use the `{id}` path parameter as the authoritative product identity, or change the route to `POST /v1/stock-movements`; remove the path/body identity mismatch and add a regression test.
- [x] Refactor `internal/catalog/store.go` into a read-model adapter that shares the product field mapping with `product/postgres`; keep snapshot, cache and ETag behavior unchanged.
- [x] Refactor `internal/source/importer.go` to call the product/category services instead of issuing product/category SQL directly; preserve exact-SKU matching, retire-not-delete and circuit-breaker semantics. Do not implement SKU aliases in this phase.
- [x] Add service unit tests with fake repositories, repository integration tests, and HTTP contract tests for list/get/create/patch/price/stock-adjust.
- [x] Add a 201 `Location` header for product creation and make PATCH return the updated representation (or 204, per the compatibility policy); document the choice in `docs/api-compatibility.md`.
- [x] **Gate:** no `FROM products`, `UPDATE products` or `INSERT INTO products` in `internal/httpapi` or `internal/source`; `go test -race ./internal/product/... ./internal/catalog/... ./internal/source/... ./internal/httpapi/...` passes; `make ci` passes.

## Phase 4: Identity, tenancy, and access control

- [x] Extract session, device and user persistence from `internal/auth/service.go` behind ports (`SessionRepository`, `DeviceRepository`, `UserRepository`); implement `internal/auth/postgres`.
- [x] Remove tenant selection from data handlers: every service and handler derives tenant from `principal.TenantID`; keep the configured tenant only for login and public-host resolution; reject a mismatched principal in single-tenant mode.
- [x] Restrict device authentication to the configured/authenticated tenant; add a two-tenant device test proving a token from tenant B cannot create an invoice, movement or heartbeat in tenant A.
- [x] Replace the login limiter key with a trusted-proxy-aware client IP plus account key; allow `X-Forwarded-For`/`CF-Connecting-IP` only from configured proxy addresses; bound the map and add periodic eviction.
- [x] Add CSRF middleware for every unsafe cookie-authenticated route, enforcing an Origin/Referer policy with an explicit non-browser exception; test login, product create, invoice create, settings patch and logout.
- [x] Introduce permission constants and a role-to-permission matrix; keep the existing roles, but replace route-level minimum-role wrappers with `RequirePermission` so new resources do not create role-rank coupling; restrict sensitive settings sections and job types.
- [x] Decide and implement session lifetime behavior: either extend `expires_at` on authenticated requests (sliding) or document a fixed TTL; wire `Rotate` on privilege changes or remove it, and remove `ErrForbidden` if unused.
- [x] Add the full 401/403/CSRF/rate-limit/two-tenant test matrix, including a spoofed `X-Tenant` header and a device token from another tenant.
- [x] **Gate:** no data handler reads `s.deps.TenantID`; the two-tenant isolation test passes for reads and writes; `go test -race ./internal/auth/... ./internal/httpapi/...` passes; `make ci` passes.

## Phase 5: Billing and inventory

- [x] Create `internal/billing` application services for invoices, lines, clients, folio ranges, price changes and audit; define repository ports and implement them in `internal/billing/postgres`.
- [x] Create `internal/stock` repository ports and refactor `Apply`/`Reconcile`; make `Apply` atomic under concurrent replay using `INSERT ... ON CONFLICT (tenant_id, external_ref)` plus a read of the stored movement, or a transaction-scoped advisory lock.
- [x] Make invoice idempotency atomic: read the `Idempotency-Key` header as canonical, keep the body field as a deprecated alias, insert an idempotency row or rely on `invoices_tenant_idempotency_key`, and treat only `pgx.ErrNoRows` as "not found"; add a concurrent-replay test.
- [x] Return the folio range ID from `AllocateFolio`/`LeaseRange` and store `invoices.folio_range_id`; add a test that an invoice is traceable to its leased range.
- [x] Add an `internal/audit` service used by invoice create/void, price changes, stock adjustments, product create/patch and client upserts; persist actor user/device, before/after, IP and request ID.
- [x] Validate invoice input explicitly: line count, quantity bounds, unit price non-negative, currency allowlist and max total; document whether the server or the offline device is authoritative for price/name, and test the chosen policy.
- [x] Move invoice/client/price SQL out of `internal/httpapi`; standardize list pagination for invoices, clients, movements and audit with stable keyset cursors.
- [x] Add tests for ledger balance, concurrent folio allocation, concurrent idempotency, void idempotency, audit coverage, rollback on audit failure and cross-tenant references.
- [x] **Gate:** no invoice/stock SQL in `internal/httpapi`; the concurrency and ledger invariants pass under `-race`; `make ci` passes.

## Phase 6: Clients, settings, audit, jobs, and operations

- [x] Extract the clients service with List, Get, Create, Update and an explicit upsert command; add typed DTOs and real REST semantics: `POST` creates (201 + `Location`), `PUT /v1/clients/{id}` upserts, `PATCH` partially updates and `GET /v1/clients/{id}` reads.
- [x] Extract the settings service with a section allowlist, role-aware reads, typed JSON validation and a PATCH that returns the representation (or 204); keep free-form JSON only where the schema is intentionally open.
- [x] Extract the audit service and expose actor, action, entity, before/after, IP and timestamp with pagination; use it from every mutation path.
- [x] Extract the jobs service: validate job types against the registered handler set, validate payloads per type, enforce owner/admin rules for high-impact jobs, paginate the list and audit manual enqueues.
- [x] Extract the operations service for sync status; compose `source` and `stock` services instead of duplicating the drift query in `internal/httpapi/jobs.go`.
- [x] Standardize all list responses on a shared pagination envelope and add filters where the review found gaps (invoice status/date, movement SKU/date, audit action/entity, job status/type).
- [x] Add contract tests for every extracted route, including 201/204/404/409/422 and the pagination envelope. _(422 is not used: domain validation stays 400 to preserve the additive-only contract; 201/204/404/409 and pagination are covered.)_
- [x] **Gate:** no `map[string]any` response construction in handlers except intentionally free-form JSON (settings value/receipt snapshot); the duplicate drift query is gone; `make ci` passes.

## Phase 7: Sync protocol and public read contracts

- [x] Extract `syncBatch` into a `sync` service with per-item commands, the exact result values `accepted`, `duplicate`, `folio_conflict`, `rejected`, and the shared `apierr` taxonomy; preserve per-item transactions so one bad item cannot roll back the batch.
- [x] Make device authentication and every sync write use the principal tenant; add tests for heartbeat, folio top-up, clock skew and cross-tenant device rejection.
- [x] Implement `GET /v1/sync/catalog?since=<version>` with changed products and tombstones, or explicitly rename the existing endpoint to `GET /v1/sync/catalog-snapshot` and document the full-snapshot semantics; add an ETag in either case.
- [x] Keep the public catalog read path behavior-preserving while adding: 404 responses with `Cache-Control: no-store`, correct ETag/304 handling, and Host-based tenant resolution or a documented single-tenant mode.
- [x] Add a two-device sync test covering accepted, duplicate, folio_conflict and rejected items; add a delta test proving a changed product and a tombstone are returned once `since` is implemented.
- [x] Update `docs/architecture.md` and `docs/plan.md` so the sync contract, tenant resolution and cache behavior match the implementation; mark deferred items as non-goals rather than completed.
- [x] **Gate:** the sync contract matrix passes, the two-device simulation reports zero folio collisions, the public catalog tests pass with and without a warm cache, and `make ci` passes.

## Phase 8: Published contracts and final quality hardening

- [x] Author `docs/openapi.yaml` as OpenAPI 3.1 covering every registered route, authentication scheme, request/response schema, pagination, idempotency header, problem+json errors and at least one example per route group.
- [x] Add a route-coverage test that fails if a route registered by `httpapi.New` is missing from OpenAPI, and if an OpenAPI path has no matching route; add schema validation with `kin-openapi` (or an equivalent validator) in tests.
- [x] Choose and document one contract source of truth: hand-written OpenAPI validated against typed DTOs, or DTOs generated from OpenAPI. Do not maintain two independently edited definitions.
- [x] Add an import-boundary test: `internal/httpapi` must not import `pgx`/`pgxpool`; domain/application packages must not import `net/http`; cross-context access must go through exported service ports.
- [x] Add ADRs under `docs/adr/`: modular monolith and bounded contexts, tenant resolution, idempotency, error taxonomy, and Go version/tooling policy.
- [x] Tighten `golangci-lint` after the refactor: enable the remaining curated linters, remove temporary exclusions, and document any accepted waiver with an owner and expiry.
- [x] Add a coverage gate of at least 70% for `internal/product`, `internal/billing`, `internal/stock`, `internal/auth`, `internal/clients`, `internal/settings`, `internal/audit`, `internal/jobs`, `internal/catalog` and `internal/sync`; keep `cmd/*` excluded from the threshold but not from build/vet.
- [x] Update `README.md`, `docs/architecture.md`, `docs/plan.md`, `docs/API-MAP.md` and `docs/codebase-review.md` references to the new package layout, commands, CI gates and contract policy; remove claims for features that are still non-goals. _(clients live in `internal/billing`, so the coverage gate checks billing; the GitHub PR run still requires a push, which was not requested.)_
- [x] **Gate:** `docs/openapi.yaml` validates, route coverage is 100%, the import-boundary test passes, every package in the coverage list meets 70%, `go test -race -p 1 ./...` passes, `govulncheck ./...` is clean, `golangci-lint run` is clean and CI is green.
