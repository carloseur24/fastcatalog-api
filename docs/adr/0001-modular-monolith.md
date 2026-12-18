# ADR 0001: Modular monolith with bounded contexts

Status: accepted (2026-11-07)

## Context

One storefront, one tenant, ~240 products and one VPS. A microservice split
would add deployment, network and consistency costs without a matching benefit.
The risk found in review was not a lack of services but unenforced boundaries:
the HTTP package reached into every table.

## Decision

Keep one deployable and one PostgreSQL database, but enforce context boundaries
inside it:

- `internal/httpapi` is transport only: decode, authorize, call a service, map
  the result.
- `internal/product`, `internal/billing`, `internal/stock`, `internal/auth`,
  `internal/settings`, `internal/audit`, `internal/sync` and `internal/ops` own
  their rules and expose typed services/ports.
- PostgreSQL adapters live in `<context>/postgres`.
- Cross-context calls go through exported ports; no context imports
  `internal/httpapi`.

The import-boundary test in `internal/architecture` enforces the rules that can
be checked automatically.

## Consequences

- One process to deploy and one database to back up.
- A context can be extracted into its own service later without rewriting the
  HTTP layer.
- More files and interfaces than a flat package; accepted for testability and
  reviewability.
