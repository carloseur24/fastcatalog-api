# Plan: In-Tree URL Shortener for WhatsApp Estados Dynamic Links

## Spec

Provide a lightweight, conflict-free in-tree URL shortener in `fastcatalog-api` so the admin panel's WhatsApp Estados designer (`fastcatalog:src/components/EstadosTab.tsx`) can shorten dynamic batch catalog search links (`/q/{terms}`) and product links (`/product/{slug}`) into compact, friendly URLs (`/s/{slug}`) for shared WhatsApp status captions.

The implementation follows the project's Modular Monolith and Hexagonal/Ports & Adapters standards:
- Slugs are deterministically encoded from PostgreSQL auto-increment sequence IDs using `github.com/sqids/sqids-go` with a custom friendly alphabet stripping visually ambiguous characters (`0`, `O`, `I`, `l`) and enforcing a minimum 6-character length.
- Short links are tenant-isolated in table `short_links` with deduplication per tenant (shortening the exact same URL returns the existing slug).
- The redirect endpoint `GET /s/{slug}` performs a public HTTP 302 (Found) redirect to avoid permanent browser/CDN caching and records click counters asynchronously.
- The creation endpoint `POST /v1/short-links` is authenticated (`products:read` permission) and constructs full short URLs using configured `FC_SHORT_BASE_URL` or dynamic request host fallback.

**Assumptions**
- Test mode is **TDD per phase**: each phase writes unit/integration tests and ends with a concrete, checkable pass/fail verification gate before the next phase begins.
- Database access uses direct `pgx/v5` through `internal/platform/pg` with explicit SQL in the adapter (`internal/shortener/postgres`), keeping `internal/shortener` purely domain-focused with zero HTTP or database driver imports.
- Frontend integration (`fastcatalog`) will consume `POST /v1/short-links` when building WhatsApp captions; frontend changes are tracked in its respective repo once the API endpoint is published.
- Out of scope: custom vanity aliases (`/promo-2026`), link expiration timestamps, and advanced geo/IP analytics.

## Phase 1: Database Migration and Schema Guardrails
- [x] Create migration file `migrations/0011_short_links.sql` defining table `short_links` (`id bigserial PRIMARY KEY`, `tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE RESTRICT`, `slug text NOT NULL`, `original_url text NOT NULL`, `clicks bigint NOT NULL DEFAULT 0`, `created_at timestamptz NOT NULL DEFAULT now()`, `updated_at timestamptz NOT NULL DEFAULT now()`).
- [x] Add unique index `short_links_slug_key` on `(slug)` for $O(1)$ redirect lookups and unique index `short_links_tenant_original_url_key` on `(tenant_id, original_url)` for tenant isolation and idempotent link reuse.
- [x] Add index `short_links_tenant_created_idx` on `(tenant_id, created_at DESC)` and include down migration dropping the table.
- [x] **Gate:** `go test ./internal/db/...` passes against the PostgreSQL test database, confirming migration applies cleanly, rolls back, and satisfies all schema guards (`TestEveryTenantTableHasTenantID`, `TestEveryTenantTableHasTenantLeadingIndex`, `TestNoForeignKeyCascades`).

## Phase 2: Core Domain and Sqids Slug Generator
- [x] Add `github.com/sqids/sqids-go` dependency to `go.mod` and run `go mod tidy`.
- [x] Create `internal/shortener/generator.go` with `Generator` configured with unambiguous alphabet `abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789` and min length 6, exposing `EncodeID(uint64) (string, error)` and `DecodeSlug(string) (uint64, error)`.
- [x] Create `internal/shortener/model.go` defining domain types (`ShortLink`, `CreateLinkInput`) and strict URL validation (HTTP/HTTPS scheme, valid host, max 2048 chars, reject recursive `/s/` self-redirects).
- [x] Create `internal/shortener/ports.go` declaring `Repository` interface (`GetOrCreate`, `GetBySlug`, `RecordClick`).
- [x] Create `internal/shortener/service.go` implementing `Shorten` and `Resolve` with async click recording and base URL resolution.
- [x] Add unit tests in `internal/shortener/generator_test.go` and `internal/shortener/service_test.go` with in-memory repository testing round-trip encoding, validation, and collision-free slug generation.
- [x] **Gate:** `go test -race ./internal/shortener/...` passes with all domain unit tests green.

## Phase 3: PostgreSQL Storage Adapter
- [x] Create `internal/shortener/postgres/repository.go` implementing `shortener.Repository` using `internal/platform/pg.DB` and `platformpg.Executor`.
- [x] Implement `GetOrCreate`: query existing `(tenant_id, original_url)` first; on miss, advance `short_links_id_seq`, encode ID to Sqids slug in Go, and insert `(id, tenant_id, slug, original_url)` with conflict handling.
- [x] Implement `GetBySlug` for public slug resolution and `RecordClick` using background context to increment `clicks`.
- [x] Add integration tests in `internal/shortener/postgres/repository_test.go` verifying insert, duplicate URL reuse, slug retrieval, click tracking, and cross-tenant isolation.
- [x] **Gate:** `go test -race ./internal/shortener/postgres/...` passes against the PostgreSQL test database.

## Phase 4: Configuration and Architecture Boundaries
- [x] Update `internal/config/config.go` adding `ShortBaseURL` loaded from `FC_SHORT_BASE_URL` (optional custom short domain or prefix, e.g. `https://s.fenixsoft.com/`).
- [x] Update `internal/config/config_test.go` asserting `ShortBaseURL` environment loading and defaults.
- [x] Update `internal/architecture/boundary_test.go` ensuring `internal/shortener` is included in domain boundaries (no `net/http`, no `httpapi`, and no `jackc/pgx` imports).
- [x] **Gate:** `go test ./internal/config/... ./internal/architecture/...` passes.

## Phase 5: HTTP Transport, OpenAPI Contract, and Server Composition
- [x] Register `POST /v1/short-links` (protected with `auth.PermissionProductsRead`) and `GET /s/{slug}` (public redirect) in `internal/httpapi/routes.go`.
- [x] Implement handlers in `internal/httpapi/shortener.go`: `createShortLink` (decodes JSON, calls service, returns 201 with `{slug, short_url, original_url}`) and `redirectShortLink` (calls service, returns 302 Found `Location` header or 404).
- [x] Add `Shortener *shortener.Service` to `httpapi.Deps` in `internal/httpapi/server.go` and initialize repository, generator, and service in `cmd/fastcatalogd/main.go`.
- [x] Update route registry in `internal/httpapi/routes_test.go` (`contractRoutes`) to include both routes.
- [x] Update `docs/openapi.yaml` documenting `POST /v1/short-links` and `GET /s/{slug}` with request/response schemas.
- [x] Add HTTP contract and integration tests in `internal/httpapi/shortener_test.go` asserting 201 response payload, 400 validation error, 302 redirect header, 404 not found, and click tracking.
- [x] **Gate:** `go test -race ./internal/httpapi/...` passes, `TestOpenAPICoversEveryRoute` passes, and full repository check `go test -race ./...` is green.
