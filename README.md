# fastcatalogd

The Go backend for Fast Catalog: HTTP API, authentication, stock ledger, billing,
the job queue and the Firestore → PostgreSQL migrator.

- Design: `docs/architecture.md`
- Plan and status: `docs/plan.md`
- Wire contract: `docs/api-compatibility.md` and `docs/openapi.yaml`
- Route map (old Astro handlers → `/v1`): `docs/API-MAP.md`
- Decisions: `docs/adr/`
- Go standards and quality gates: `docs/go-standards.md`
- Deployment: `deploy/README.md`

This repository is independent of the storefront. The storefront consumes it over
`/v1`; see the web repository's `docs/api-integration.md`.

Phases 1–8 are in place: schema and migrations, the Firestore migrator
(inspect, plan, apply, delta, verify), auth with sessions, devices and RBAC, the
public read API with its cache, the write path (stock ledger, invoices, folios,
clients), the offline sync protocol, the job queue + scheduler + Sheet importer,
metrics, and the deployment artifacts. Production cutover and the Firebase
decommission are pending (see `docs/plan.md`).

## Commands

```sh

# apply migrations (uses FC_DATABASE_URL)
go run ./cmd/fastcatalog-migrate up
go run ./cmd/fastcatalog-migrate status

# run the API
FC_DATABASE_URL=postgres://user:pass@127.0.0.1:5432/fastcatalog go run ./cmd/fastcatalogd
curl -s localhost:8080/healthz
curl -s localhost:8080/readyz

# create the tenant and its first user (password from the env, not the shell history)
FC_BOOTSTRAP_PASSWORD='…' go run ./cmd/fastcatalog-migrate bootstrap \
  --tenant fenixsoft --email owner@example.com --name Owner --role owner

# Firestore snapshot (the migrator's input; run once, resumable)
cd tools && pnpm install && cp .env.example .env
pnpm exec tsx --env-file=.env firestore-snapshot.ts --out /var/lib/fastcatalog/snapshot
cd ..

# login, inspect the session, log out
curl -s -c /tmp/jar -X POST localhost:8080/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"owner@example.com","password":"…"}'
curl -s -b /tmp/jar localhost:8080/v1/auth/me
curl -s -o /dev/null -w '%{http_code}\n' -b /tmp/jar -X POST localhost:8080/v1/auth/logout

# quality gates (format, vet, lint, race tests, vulnerability scan, coverage)
make ci TEST_DATABASE_URL='postgres://postgres@/fastcatalog_test?host=/tmp/opencode/pgsock&port=55432'

# individual gates
make fmt-check vet lint test test-race vuln cover
```

Database tests skip locally when `TEST_DATABASE_URL` is unset, but fail in CI
(`CI=true`) when the variable is missing. The API contract is published in
`docs/openapi.yaml`; `internal/httpapi/openapi_test.go` fails if the registered
routes and the spec drift apart.

`FC_DATABASE_URL` never goes in the repo. Copy `.env.example` to a local `.env`
and export it, or pass `--dsn` to the migrate CLI.

## What the tests enforce

- Every tenant-owned table has `tenant_id` and an index that leads with it.
- No foreign key cascades: history is never deleted by a parent delete.
- A write to `products`, `categories`, `product_images` or `stock_movements`
  bumps `tenant_state.catalog_version`.
- Migrations run up → down → up on a throwaway database.
- SQL string literals in non-test files never read a tenant table without a
  `tenant_id` predicate.
- `/healthz` stays 200 when the database is down; `/readyz` returns 503.
- Anonymous requests to protected routes get 401, the wrong role gets 403, and a
  spoofed `X-Tenant` header cannot change the tenant on a session.
- Session tokens are stored hashed, expire on a fixed TTL and die on logout.
- Login is rate limited behind a trusted-proxy-aware client IP and rejects a
  foreign `Origin`; unsafe cookie requests pass a CSRF check.
- Tenant reads and writes use the authenticated principal; a two-tenant test
  proves a device token cannot touch another tenant.
- A warm public catalog request issues zero database queries; a catalog write
  bumps `catalog_version` and invalidates the snapshot.
- Concurrent invoices never share a folio; a replayed idempotency key does not
  move stock twice; a void restores exactly once.
- Two offline devices can oversell; the second invoice is flagged, stock goes
  negative, and the ledger still balances.
- A truncated Sheet read trips the circuit breaker and changes nothing.
- The OpenAPI document covers every registered route and validates.
- Every application context keeps at least 70% statement coverage.
