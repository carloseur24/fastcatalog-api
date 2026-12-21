# API map — Astro handlers → `/v1`

> **Status:** this is the migration inventory, not the implemented contract. The
> routes the server actually serves are in `docs/openapi.yaml` and
> `docs/api-compatibility.md`. Rows below for categories CRUD, product images,
> invoice PDF, Drive admin, biller settings and description/LLM queues are
> **non-goals** in the current API; they were not built in this repository.

Phase 1 inventory. Every handler under `src/pages/api` is listed with its target
route. Anything marked **removed** disappears rather than moving: either it was
unauthenticated, or its work is folded into a resource route.

| Current route                     | Methods     | Target                                                                    | Notes                                                   |
| --------------------------------- | ----------- | ------------------------------------------------------------------------- | ------------------------------------------------------- |
| `/api/admin/products`             | GET         | `GET /v1/products`                                                        | cursor pagination, tenant-scoped                        |
| `/api/admin/product`              | POST, PATCH | `POST /v1/products`, `PATCH /v1/products/{id}`                            |                                                         |
| `/api/admin/product-price`        | POST        | `POST /v1/products/{id}/price`                                            | writes `price_changes`                                  |
| `/api/admin/stock`                | POST        | `POST /v1/products/{id}/stock-adjust`                                     | ledger + projection                                     |
| `/api/admin/movements`            | GET         | `GET /v1/stock/movements`                                                 |                                                         |
| `/api/admin/categories`           | GET, POST   | `GET /v1/categories`, `POST /v1/categories`                               |                                                         |
| `/api/admin/category`             | POST        | `POST /v1/categories`                                                     | duplicate of the above; one route survives              |
| `/api/admin/clients`              | GET, POST   | `GET /v1/clients`, `POST /v1/clients`                                     |                                                         |
| `/api/admin/invoices`             | GET, POST   | `GET /v1/invoices`, `POST /v1/invoices`                                   |                                                         |
| `/api/admin/invoices/[id]`        | GET, DELETE | `GET /v1/invoices/{id}`, `POST /v1/invoices/{id}/void`                    | DELETE becomes a void; nothing is deleted               |
| `/api/admin/invoice-pdf`          | POST        | `POST /v1/invoices/{id}/pdf`                                              | Drive upload stays as-is                                |
| `/api/admin/product-image`        | POST        | `POST /v1/products/{id}/images`                                           |                                                         |
| `/api/admin/product-image-rotate` | POST        | `POST /v1/products/{id}/images/{imageId}/rotate`                          |                                                         |
| `/api/admin/upload-folder`        | GET, POST   | `GET /v1/admin/drive/upload-folder`, `POST /v1/admin/drive/upload-folder` |                                                         |
| `/api/admin/biller-health`        | GET         | `GET /v1/admin/biller/health`                                             |                                                         |
| `/api/admin/biller-settings`      | GET, POST   | `GET /v1/admin/biller/settings`, `PATCH /v1/admin/biller/settings`        |                                                         |
| `/api/admin/catalog-source`       | GET         | `GET /v1/admin/catalog-source`                                            | source adapter status                                   |
| `/api/descriptions/queue`         | POST        | `POST /v1/descriptions/queue`                                             | enqueues `listing.generate`                             |
| `/api/descriptions/status`        | GET         | `GET /v1/descriptions/status`                                             |                                                         |
| `/api/descriptions/approve`       | POST        | `POST /v1/descriptions/{id}/approve`                                      |                                                         |
| `/api/drive-debug`                | GET         | `GET /v1/admin/drive/debug`                                               | admin only                                              |
| `/api/drive-images`               | GET         | `GET /v1/admin/drive/images`                                              | admin only                                              |
| `/api/tenant-config`              | GET         | `GET /v1/public/tenant`                                                   | public, cacheable                                       |
| `/api/drive-thumbnail/[fileId]`   | GET         | unchanged                                                                 | stays in Astro; images are out of scope                 |
| `/api/update-product-image`       | POST        | **removed**                                                               | unauthenticated write; folded into product images       |
| `/api/update-tenant-settings`     | POST, PATCH | **removed**                                                               | unauthenticated write; replaced by `PATCH /v1/settings` |

Rules:

- No handler under `/v1` is anonymous except `/v1/public/*` and the probes.
- Every write is tenant-scoped and role-checked; the old `x-admin-password`
  header and `?password=` query parameter are gone.
- `DELETE` never deletes a business row. Invoices are voided, products retired.
- Routes that touch Drive keep their current behaviour and credentials; only the
  transport changes.
