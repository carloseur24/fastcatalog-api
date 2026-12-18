# API compatibility policy

## 0. Contract source of truth

The single published definition is **hand-written `docs/openapi.yaml`**. The
typed Go DTOs and handlers are the implementation; `internal/httpapi/openapi_test.go`
validates the spec and fails if a registered route is missing from it (or vice
versa). Do not maintain a second independently edited definition. Generated
clients, if added later, must be generated from this file.

This document records the `/v1` wire contract as implemented by
`internal/httpapi` and the rules that govern changes to it. The route inventory
is enforced by `internal/httpapi/routes_test.go`; the response shapes and
headers below are enforced by
`internal/httpapi/contract_test.go`.

## 1. Compatibility promise

The `/v1` contract is **additive-only** for existing consumers:

- Adding a route, an optional request field, a response field, or a response
  header is allowed.
- Adding an alternative authentication scheme to an existing route is allowed
  when the existing credential keeps working; removing a scheme is breaking.
- Removing or renaming a route, field or header; changing a field's type or
  meaning; changing a success status code; or tightening validation on a
  previously accepted request is **breaking**.
- A breaking change requires either a new major path (`/v2`) or an explicitly
  approved migration plan recorded in this file before the change ships.
- Clients must ignore unknown response fields. The server currently rejects
  unknown **request** fields (`400 bad_request`), so adding a request field is
  only compatible for clients that do not send it.

## 2. Common conventions

### Success responses

- `Content-Type: application/json; charset=utf-8`
- `Cache-Control: no-store`, except the public catalog routes (section 3.1).
- `X-Request-Id` is always returned; an incoming `X-Request-Id` is echoed.

### Error responses

Errors use RFC 9457 `application/problem+json; charset=utf-8` with:

```json
{
  "type": "about:blank",
  "title": "invalid product id",
  "status": 400,
  "detail": "optional human-readable explanation",
  "code": "bad_request",
  "instance": "/v1/products/not-a-uuid",
  "request_id": "6f4f0f0e-..."
}
```

`type`, `title`, `status` and `code` are always present. `detail` appears when
the handler has more context; `instance` is the request path; `request_id`
matches the `X-Request-Id` response header and log line. Clients must ignore
unknown problem members.

| `code` | Typical status | Meaning |
| --- | --- | --- |
| `bad_request` | 400 | Malformed JSON, invalid UUID, failed validation |
| `unauthorized` | 401 | Missing, invalid or expired session/device token |
| `invalid_credentials` | 401 | Wrong login credentials |
| `forbidden` | 403 | Authenticated but role does not allow the action |
| `csrf` | 403 | `Origin` does not match the request host |
| `not_found` | 404 | Row does not exist in the caller's tenant |
| `no_folios` | 409 | The tenant folio pool is exhausted |
| `payload_too_large` | 413 | Request body exceeds 1 MiB |
| `unsupported_media_type` | 415 | Request body is not `application/json` |
| `rate_limited` | 429 | Login attempt budget exhausted |
| `unavailable` | 503 | Optional dependency (auth or catalog) is not configured |
| `internal` | 500 | Unexpected server failure |

Request bodies must be sent with `Content-Type: application/json`; unknown
fields and trailing JSON values are rejected with `400 bad_request`. Bodies
over 1 MiB are rejected with `413 payload_too_large`.

Unknown routes return the standard library's plain-text `404`; they are not
part of the problem+json contract.

### Authentication

- Browser users authenticate with the `fc_session` cookie
  (`HttpOnly`, `SameSite=Lax`, `Secure` when configured).
- Sessions have a fixed 12-hour TTL. Authenticated requests do not extend it;
  the user logs in again after expiry. Cookie-authenticated unsafe requests
  must pass the Origin/Referer check (the non-browser exception is a request
  with neither header).
- Devices authenticate with `Authorization: Bearer <token>` on `/v1/sync/*`.
- Applications authenticate with `Authorization: Bearer <api-token>` on routes
  that advertise the `apiToken` scheme. Tokens are tenant-bound, scoped, hashed
  at rest, and revocable; they carry no browser role. Current scopes are
  `short-links:write`, `jobs:run` and `products:write` (the last one is accepted
  by `PATCH /v1/products/{id}` for the storefront migration mirror).
- `X-Tenant` is not an input. Tenant always comes from the authenticated
  principal, except the public routes and login, which use the configured
  tenant.

### Pagination

- Lists return `{"items": [...]}`. Products, invoices, clients, movements,
  audit and the public catalog add `next_cursor`; the public catalog also adds
  `version` and `total`.
- Cursors are opaque keyset values. Clients must pass them back unchanged.
- `limit` defaults and caps: products 50/500, movements 50/500, clients
  100/500, invoices 50/500, audit 100/500, jobs 50/500, public catalog 24/100.

## 3. Route contracts

### 3.0 Probes and metrics

| Route | Success | Notes |
| --- | --- | --- |
| `GET /healthz` | `200 {"status":"ok"}` | Liveness only |
| `GET /readyz` | `200 {"status":"ready"}` | `503 {"status":"unavailable","reason":"database"}` when PostgreSQL is down |
| `GET /metrics` | `200 text/plain; version=0.0.4` | Prometheus counters |

### 3.1 Public catalog (no authentication)

| Route | Success | Notes |
| --- | --- | --- |
| `GET /v1/public/tenant` | `200` tenant object | |
| `GET /v1/public/version` | `200 {"version":n}` | |
| `GET /v1/public/categories` | `200 {"version":n,"items":[...]}` | |
| `GET /v1/public/catalog` | `200 {"version","total","items","next_cursor"}` | `category` and `q` filters |
| `GET /v1/public/catalog/{sku}` | `200` product | `404 not_found` for an unknown SKU |
| `GET /v1/public/catalog/by-slug/{slug}` | `200` product | `404 not_found` for an unknown canonical slug |
| `GET /v1/public/catalog/by-alias/{alias}` | `200` product | `404 not_found` for an unknown historical slug |

All seven return a weak `ETag: W/"v<version>"` and
`Cache-Control: public, s-maxage=60, stale-while-revalidate=600`, and answer a
matching `If-None-Match` with `304 Not Modified`. The ETag is the tenant-wide
catalog version, not a per-resource hash. The by-slug and by-alias responses also
carry `X-Canonical-Slug: <current-slug>`; they always return `200` with the
current product and never an HTTP redirect. The storefront page layer owns the
`301` from an alias to the canonical URL.

### 3.2 Authentication and administration

| Route | Auth | Success |
| --- | --- | --- |
| `POST /v1/auth/login` | none | `200` principal + session cookie; `401 invalid_credentials`; `429 rate_limited`; `403 csrf` |
| `POST /v1/auth/logout` | session | `204` |
| `GET /v1/auth/me` | session | `200` principal |
| `GET /v1/admin/ping` | admin | `200 {"tenant_id","role"}` |

### 3.3 Products and stock

| Route | Auth | Success |
| --- | --- | --- |
| `GET /v1/products` | viewer | `200 {"items","next_cursor"}`; `status` filter, `limit`, `cursor` |
| `POST /v1/products` | admin | `201` product with `Location: /v1/products/{id}` |
| `GET /v1/products/{id}` | viewer | `200` product |
| `PATCH /v1/products/{id}` | admin session or app token (`products:write`) | `200` updated product representation |
| `POST /v1/products/{id}/price` | admin | `200 {"before_usd_minor","after_usd_minor"}` |
| `POST /v1/products/{id}/stock-adjust` | cashier | `200 {"product_id","before","after"}`; `{id}` is authoritative, and a supplied `product_id` must match |
| `GET /v1/stock/movements` | viewer | `200 {"items","next_cursor"}`; `sku` filter, `limit`, `cursor` |

Product creation accepts `sku`, `name`, optional `description`, `slug`,
`category_id`, `item_type`, `unit`, `quantity`, and the three minor-unit
prices. `quantity` is applied as an opening stock movement. When `slug` is
omitted the server generates a unique, normalized slug from `name`; a supplied
slug is normalized to lowercase ASCII with single hyphens and bounded to 80
characters. A duplicate canonical slug or a slug reserved by a historical alias
returns `409 already_exists`.

`PATCH /v1/products/{id}` accepts the Firestore-owned fields the storefront
edits, so the API mirrors the product document rather than only the Sheet
columns: `catalog_name`, `search_keywords`, `condition`, `facts`, `listing`,
`availability`, `warranty_days`, `entry_date` and `image_adjustments`, plus
`sku` (a rename records the old SKU as an alias). Maps
replace the stored JSONB when present (`{}` clears); omitted or `null` leaves
the column untouched. `image_adjustments` is keyed by Drive file id, capped at
20 entries, its crop is clamped to the same 5% minimum and `[0,1]` bounds as the
storefront, its filters clamp to 50–150 (brightness/contrast) and 0–200
(saturation), and an invalid key or entry returns `400 bad_request`. Invalid
`availability` values and negative `warranty_days` also return `400`. The
response is the same product representation the public read model uses, minus
private fields.

### 3.4 Clients, invoices and folios

| Route | Auth | Success |
| --- | --- | --- |
| `GET /v1/clients` | viewer | `200 {"items","next_cursor"}`; `q` search, `limit`, `cursor` |
| `POST /v1/clients` | cashier | `201` client with `Location: /v1/clients/{id}` |
| `GET /v1/clients/{id}` | viewer | `200` client |
| `PUT /v1/clients/{id}` | cashier | `200` client (idempotent upsert by id) |
| `PATCH /v1/clients/{id}` | cashier | `200` updated client |
| `GET /v1/invoices` | viewer | `200 {"items","next_cursor"}`; `status` filter, `limit`, `cursor` |
| `POST /v1/invoices` | cashier | `201` invoice |
| `GET /v1/invoices/{id}` | viewer | `200` invoice |
| `POST /v1/invoices/{id}/void` | admin | `200` invoice (idempotent; `status:"void"`) |
| `GET /v1/folios/next` | viewer | `200 {"next_folio"}` |
| `POST /v1/folios/lease` | admin | `201 {"start_folio","end_folio"}` |
| `POST /v1/folios/return` | admin | `204` |

Invoice creation requires an idempotency key and at least one line; the
canonical source is the `Idempotency-Key` header, and the JSON
`idempotency_key` field is a deprecated alias used when the header is absent.
Lines carry `sku`, `name`, `unit_price_minor` and a positive `qty`; the server
recomputes line totals and the invoice subtotal. The device is authoritative
for the price and name it charged offline; the server enforces the currency
allowlist (`USD`, `VES`), 1–100 lines, quantity 1–1000 per line, non-negative
prices and a maximum total. `folio` is optional and must belong to the caller's
leased range (or the tenant pool for cookie users). A replayed key returns the
stored invoice. Exhausted folios return `409 no_folios`.

### 3.5 Settings, audit, jobs and sync status

| Route | Auth | Success |
| --- | --- | --- |
| `GET /v1/settings` | viewer | `200 {"sections":{...}}` |
| `PATCH /v1/settings` | admin | `200 {"section","value"}`; writable sections: storefront, shipping, notifications, billing, security, integrations |
| `POST /v1/settings` | admin | `200 {"section","value"}` (legacy alias for PATCH) |
| `GET /v1/audit` | admin | `200 {"items","next_cursor"}`; `action`, `entity`, `limit`, `cursor` |
| `GET /v1/jobs` | admin | `200 {"items","next_cursor"}`; `status`, `type`, `limit`, `cursor` |
| `POST /v1/jobs` | admin | `201 {"id","type"}` |
| `GET /v1/jobs/{id}` | admin | `200` job; `404 not_found` |
| `GET /v1/sync/status` | admin | `200 {"runs":[...],"stock_drift":n}` |

### 3.6 Device registration and offline sync

| Route | Auth | Success |
| --- | --- | --- |
| `POST /v1/auth/device/register` | cashier session | `201 {"device_id","token","folio_start","folio_end"}` |
| `POST /v1/sync/batch` | device bearer | `200 {"results":[...]}` |
| `GET /v1/sync/catalog-snapshot` | device bearer | `200 {"version","generated_at","products"}` (full snapshot, weak `ETag`, `304` on match) |
| `GET /v1/sync/catalog` | device bearer | deprecated alias for `catalog-snapshot` |
| `POST /v1/sync/heartbeat` | device bearer | `200 {"server_time","device_id"}` |

`POST /v1/sync/batch` accepts 1–50 items. Each result carries `index`, optional
`idempotency_key`, `status`, optional `invoice_id` and optional `error`.
`status` is one of `accepted`, `duplicate`, `folio_conflict`, `rejected`.
Items are applied independently; one rejected item does not roll back the rest.

### 3.7 URL shortener

| Route | Auth | Success | Notes |
| --- | --- | --- | --- |
| `POST /v1/short-links` | viewer session or app token (`short-links:write`) | `201 {"slug","short_url","original_url"}` | Idempotent per tenant; accepts `{"url":"https://..."}`; validates scheme, length <= 2048, and rejects `/s/` self-redirects |
| `GET /s/{slug}` | none | `302 Found` with `Location` header | Public redirect; records click count asynchronously; `404 not_found` for missing slug |

## 4. Deprecation rules

1. Announce the deprecation in this file with the date, the replacement, and the
   last supported release.
2. Keep the old behaviour working for at least 90 days after the announcement.
3. Emit no new fields that make the old behaviour ambiguous.
4. Remove only in a major version (`/v2`) or after the approved migration.
5. The route inventory test must be updated in the same change that removes a
   route, so the contract cannot drift silently.

## 5. Planned additive changes

Tracked by `docs/plan-api-refactor.md`; each becomes part of the contract only
when implemented and covered by a contract test:

- A `since` delta and tombstones are explicitly **not planned**: the full
  snapshot is the supported contract.
- Pagination cursors on invoices, clients, movements, audit and jobs.
- `detail`, `instance` and `request_id` on problem+json.
