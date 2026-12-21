# ADR 0003: Idempotency

Status: accepted (2026-11-07)

## Context

Offline devices retry. Invoice creation was a read-then-insert check, and stock
movements were check-then-insert, so concurrent replays could race the unique
index or double-apply stock.

## Decision

- `POST /v1/invoices` treats `Idempotency-Key` as canonical; the JSON
  `idempotency_key` field is a deprecated alias.
- The unique index `invoices_tenant_idempotency_key` is the authority. The
  insert uses `ON CONFLICT DO NOTHING`; a conflict rolls the transaction back
  and returns the stored invoice.
- `billing.CreateWithResult` reports the duplicate flag used by the sync
  protocol (`duplicate` vs `accepted`).
- Stock movements use a transaction-scoped advisory lock on
  `(tenant_id, external_ref)` before the read, with the unique index as a
  backstop. A replay returns the stored `before`/`after`.

## Consequences

- Concurrent replays return the same invoice and apply stock once.
- Folio allocation is rolled back on a duplicate insert, so retries do not burn
  folios.
