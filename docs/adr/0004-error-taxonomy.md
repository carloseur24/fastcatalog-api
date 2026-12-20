# ADR 0004: Error taxonomy and problem details

Status: accepted (2026-11-07)

## Context

Handlers wrote ad-hoc `{code, title, status}` maps and domain packages had their
own sentinel errors. Logs were not correlated with responses.

## Decision

- `internal/platform/apierr` defines the taxonomy: validation, not_found,
  conflict, forbidden, unauthorized, unavailable, internal, rate_limited.
- One mapper writes RFC 9457 `application/problem+json` with `type`, `title`,
  `status`, `detail`, `code`, `instance` and `request_id`.
- Existing wire codes (`bad_request`, `not_found`, `csrf`, `no_folios`,
  `invalid_credentials`, `rate_limited`, `unavailable`, `internal`) are
  preserved.
- Domain packages return typed errors or sentinels; the transport maps them.
- The request middleware puts the request ID, route, tenant, IP and logger in
  the context, so problem responses and logs share the same ID.

## Consequences

- Clients get a stable error shape.
- A 500 log line can be correlated with the response's `request_id`.
- New codes are additive; removing a code is a breaking change.
