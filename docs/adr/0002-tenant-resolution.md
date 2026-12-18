# ADR 0002: Tenant resolution

Status: accepted (2026-11-07)

## Context

The original implementation resolved the tenant once at startup from
`FC_TENANT_SLUG` and every handler used that value. A session or device token
from another tenant would have operated on the configured tenant's rows.

## Decision

- Every authenticated data route derives the tenant from
  `principal.TenantID`.
- `X-Tenant` is never read.
- Login resolves the tenant by slug.
- Public storefront routes use the configured tenant slug. Host-based
  resolution is a documented single-tenant mode until a second public host
  exists.
- When `Deps.TenantID` is set (production single-tenant mode), a principal from
  another tenant is rejected with `403`.

The test suite runs a two-tenant scenario with the pin removed to prove reads,
writes and device heartbeats stay inside the principal's tenant.

## Consequences

- A leaked device token can only touch its own tenant.
- Multi-tenant public hosts remain a future change; the contract says so.
