// Package postgres implements the billing repository ports.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/audit"
	"github.com/carloseur24/fastcatalog-api/internal/billing"
	"github.com/carloseur24/fastcatalog-api/internal/platform/keyset"
	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
)

// Repository is the PostgreSQL billing adapter.
type Repository struct {
	pool  *pgxpool.Pool
	stock stock.Repository
}

// NewRepository builds the billing adapter. The stock port is injected so the
// invoice transaction can apply movements without owning stock SQL.
func NewRepository(pool *pgxpool.Pool, stockRepo stock.Repository) *Repository {
	return &Repository{pool: pool, stock: stockRepo}
}

var errDuplicateInvoice = errors.New("duplicate invoice")

// Create writes a sale, its lines and its stock movements in one transaction.
func (r *Repository) Create(ctx context.Context, tenantID uuid.UUID, input billing.CreateInput) (*billing.Invoice, bool, error) {
	var (
		replayed  *billing.Invoice
		invoiceID uuid.UUID
	)
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if existing, err := byIdempotencyKey(ctx, tx, tenantID, input.IdempotencyKey); err == nil {
			replayed = existing
			return nil
		} else if !errors.Is(err, billing.ErrNotFound) {
			return err
		}

		var err error
		var (
			folio   int
			rangeID uuid.UUID
		)
		if input.Folio == nil {
			folio, rangeID, err = allocateFolio(ctx, tx, tenantID)
			if err != nil {
				return err
			}
		} else {
			var ok bool
			rangeID, ok, err = folioBelongsToDevice(ctx, tx, tenantID, input.DeviceID, *input.Folio)
			if err != nil {
				return err
			}
			if !ok {
				return billing.ErrInvalidFolio
			}
			folio = *input.Folio
		}

		var clientID *uuid.UUID
		clientSnapshot := map[string]any{}
		if input.Client != nil {
			clientSnapshot = map[string]any{
				"name": input.Client.Name, "id_number": input.Client.IDNumber,
				"phone": input.Client.Phone, "address": input.Client.Address,
				"email": input.Client.Email,
			}
			clientID, err = upsertClient(ctx, tx, tenantID, input.Client)
			if err != nil {
				return err
			}
		}
		clientRaw, _ := json.Marshal(clientSnapshot)
		receiptRaw, _ := json.Marshal(input.Receipt)

		invoiceID = uuid.New()
		var subtotal int64
		for _, item := range input.Items {
			subtotal += item.UnitPriceMinor * int64(item.Qty)
		}

		tag, err := tx.Exec(ctx, `
			INSERT INTO invoices (
				id, tenant_id, folio, folio_range_id, device_id, user_id, client_id,
				client_snapshot, receipt_snapshot, currency, subtotal_minor, total_minor,
				rate_snapshot, issued_at, status, stock_status, idempotency_key, clock_skew_seconds
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,'issued','pending',$15,$16)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`,
			invoiceID, tenantID, folio, rangeID, input.DeviceID, input.UserID, clientID,
			clientRaw, receiptRaw, input.Currency, subtotal, subtotal,
			input.RateSnapshot, input.IssuedAt, input.IdempotencyKey,
			int(time.Until(input.IssuedAt).Seconds()))
		if err != nil {
			if isConstraintViolation(err, "invoices_tenant_folio_key") {
				return billing.ErrInvalidFolio
			}
			return fmt.Errorf("insert invoice: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return errDuplicateInvoice
		}

		oversold := false
		for position, item := range input.Items {
			var productID *uuid.UUID
			var productUUID uuid.UUID
			err := tx.QueryRow(ctx, `
				SELECT id FROM products
				 WHERE tenant_id = $1 AND sku = $2 AND status = 'active'`,
				tenantID, item.SKU).Scan(&productUUID)
			if err == nil {
				productID = &productUUID
				ref := fmt.Sprintf("%s:%d", invoiceID, position)
				_, after, err := r.stock.Apply(ctx, tx, tenantID, stock.Movement{
					ProductID:     productUUID,
					Delta:         -item.Qty,
					Reason:        "sale",
					ActorUserID:   input.UserID,
					ActorDeviceID: input.DeviceID,
					InvoiceID:     &invoiceID,
					ExternalRef:   ref,
				})
				if err != nil {
					return err
				}
				if after < 0 {
					oversold = true
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("resolve sku %s: %w", item.SKU, err)
			}

			if _, err := tx.Exec(ctx, `
				INSERT INTO invoice_lines (
					id, tenant_id, invoice_id, position, product_id, sku, name_snapshot,
					unit_price_minor, qty, line_total_minor
				) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
				uuid.New(), tenantID, invoiceID, position+1, productID, item.SKU,
				item.Name, item.UnitPriceMinor, item.Qty, item.UnitPriceMinor*int64(item.Qty)); err != nil {
				return fmt.Errorf("insert line: %w", err)
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE invoices SET stock_status = 'applied', oversold = $3, updated_at = now()
			 WHERE tenant_id = $1 AND id = $2`, tenantID, invoiceID, oversold); err != nil {
			return err
		}

		return audit.Record(ctx, tx, audit.Entry{
			TenantID:      tenantID,
			ActorUserID:   input.UserID,
			ActorDeviceID: input.DeviceID,
			Action:        "invoice.create",
			Entity:        "invoice",
			EntityID:      &invoiceID,
			After:         map[string]any{"folio": folio, "total_minor": subtotal, "currency": input.Currency},
		})
	})
	if errors.Is(err, errDuplicateInvoice) {
		existing, getErr := byIdempotencyKey(ctx, r.pool, tenantID, input.IdempotencyKey)
		return existing, true, getErr
	}
	if err != nil {
		return nil, false, err
	}
	if replayed != nil {
		return replayed, true, nil
	}
	invoice, err := r.Get(ctx, tenantID, invoiceID)
	return invoice, false, err
}

// Void reverses a sale's stock and marks the invoice void. Idempotent.
func (r *Repository) Void(ctx context.Context, tenantID, invoiceID uuid.UUID, actor, actorDevice *uuid.UUID) (*billing.Invoice, error) {
	var result *billing.Invoice
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(ctx, `
			SELECT status FROM invoices WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			tenantID, invoiceID).Scan(&status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return billing.ErrNotFound
			}
			return err
		}
		if status == "void" {
			var err error
			result, err = get(ctx, tx, tenantID, invoiceID)
			return err
		}

		rows, err := tx.Query(ctx, `
			SELECT product_id, sku, qty, position
			  FROM invoice_lines
			 WHERE tenant_id = $1 AND invoice_id = $2
			 ORDER BY position`, tenantID, invoiceID)
		if err != nil {
			return err
		}
		type line struct {
			productID *uuid.UUID
			sku       string
			qty       int
			position  int
		}
		var lines []line
		for rows.Next() {
			var l line
			if err := rows.Scan(&l.productID, &l.sku, &l.qty, &l.position); err != nil {
				rows.Close()
				return err
			}
			lines = append(lines, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, l := range lines {
			if l.productID == nil {
				continue
			}
			ref := fmt.Sprintf("void:%s:%d", invoiceID, l.position)
			if _, _, err := r.stock.Apply(ctx, tx, tenantID, stock.Movement{
				ProductID:   *l.productID,
				Delta:       l.qty,
				Reason:      "void",
				ActorUserID: actor,
				InvoiceID:   &invoiceID,
				ExternalRef: ref,
			}); err != nil {
				return err
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE invoices SET status = 'void', updated_at = now()
			 WHERE tenant_id = $1 AND id = $2`, tenantID, invoiceID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID:      tenantID,
			ActorUserID:   actor,
			ActorDeviceID: actorDevice,
			Action:        "invoice.void",
			Entity:        "invoice",
			EntityID:      &invoiceID,
			Before:        map[string]any{"status": "issued"},
			After:         map[string]any{"status": "void"},
		})
	})
	if err != nil {
		return nil, err
	}
	if result != nil {
		return result, nil
	}
	return r.Get(ctx, tenantID, invoiceID)
}

// Get loads one invoice with its lines.
func (r *Repository) Get(ctx context.Context, tenantID, invoiceID uuid.UUID) (*billing.Invoice, error) {
	return get(ctx, r.pool, tenantID, invoiceID)
}

func get(ctx context.Context, exec pg.Executor, tenantID, invoiceID uuid.UUID) (*billing.Invoice, error) {
	var invoice billing.Invoice
	var clientRaw []byte
	err := exec.QueryRow(ctx, `
		SELECT id, folio, status, stock_status, oversold, currency, subtotal_minor,
		       total_minor, rate_snapshot, issued_at, client_snapshot, idempotency_key,
		       clock_skew_seconds
		  FROM invoices
		 WHERE tenant_id = $1 AND id = $2`, tenantID, invoiceID).Scan(
		&invoice.ID, &invoice.Folio, &invoice.Status, &invoice.StockStatus, &invoice.Oversold,
		&invoice.Currency, &invoice.SubtotalMinor, &invoice.TotalMinor, &invoice.RateSnapshot,
		&invoice.IssuedAt, &clientRaw, &invoice.IdempotencyKey, &invoice.ClockSkewSeconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, billing.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(clientRaw, &invoice.ClientSnapshot)

	rows, err := exec.Query(ctx, `
		SELECT position, product_id, COALESCE(sku, ''), name_snapshot, unit_price_minor, qty, line_total_minor
		  FROM invoice_lines
		 WHERE tenant_id = $1 AND invoice_id = $2
		 ORDER BY position`, tenantID, invoiceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	invoice.Lines = []billing.Line{}
	for rows.Next() {
		var line billing.Line
		if err := rows.Scan(&line.Position, &line.ProductID, &line.SKU, &line.Name,
			&line.UnitPriceMinor, &line.Qty, &line.LineTotalMinor); err != nil {
			return nil, err
		}
		invoice.Lines = append(invoice.Lines, line)
	}
	return &invoice, rows.Err()
}

func byIdempotencyKey(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, key string) (*billing.Invoice, error) {
	var id uuid.UUID
	err := exec.QueryRow(ctx, `
		SELECT id FROM invoices WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, billing.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return get(ctx, exec, tenantID, id)
}

func upsertClient(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, input *billing.ClientInput) (*uuid.UUID, error) {
	if input.IDNumber == "" {
		return nil, nil
	}

	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO clients (id, tenant_id, id_number, name, phone, address, email, last_invoice_at, invoice_count)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now(), 1)
		ON CONFLICT (tenant_id, id_number) WHERE id_number IS NOT NULL AND id_number <> ''
		DO UPDATE SET
			name = EXCLUDED.name,
			phone = COALESCE(EXCLUDED.phone, clients.phone),
			address = COALESCE(EXCLUDED.address, clients.address),
			email = COALESCE(EXCLUDED.email, clients.email),
			last_invoice_at = now(),
			invoice_count = clients.invoice_count + 1,
			updated_at = now()
		RETURNING id`,
		uuid.New(), tenantID, pg.NullString(input.IDNumber), input.Name,
		pg.NullString(input.Phone), pg.NullString(input.Address), pg.NullString(input.Email)).Scan(&id)
	if err != nil {
		return nil, fmt.Errorf("upsert client: %w", err)
	}
	return &id, nil
}

// ListInvoices reads a tenant-scoped invoice page.
func (r *Repository) ListInvoices(ctx context.Context, tenantID uuid.UUID, filter billing.ListInvoicesFilter) (billing.ListInvoicesResult, error) {
	issuedAt, id, hasCursor := decodeTimeCursor(filter.Cursor)
	rows, err := r.pool.Query(ctx, `
		SELECT id, folio, status, stock_status, oversold, currency, total_minor, issued_at
		  FROM invoices
		 WHERE tenant_id = $1
		   AND ($2 = '' OR status = $2)
		   AND ($3::timestamptz IS NULL OR issued_at >= $3)
		   AND ($4::timestamptz IS NULL OR issued_at <= $4)
		   AND ($5::timestamptz IS NULL OR (issued_at, id) < ($5, $6::uuid))
		 ORDER BY issued_at DESC, id DESC
		 LIMIT $7`, tenantID, filter.Status, nullableTime(filter.From, !filter.From.IsZero()),
		nullableTime(filter.To, !filter.To.IsZero()), nullableTime(issuedAt, hasCursor),
		nullableUUID(id, hasCursor), filter.Limit+1)
	if err != nil {
		return billing.ListInvoicesResult{}, fmt.Errorf("list invoices: %w", err)
	}
	defer rows.Close()

	result := billing.ListInvoicesResult{Items: []billing.InvoiceSummary{}}
	for rows.Next() {
		var item billing.InvoiceSummary
		if err := rows.Scan(&item.ID, &item.Folio, &item.Status, &item.StockStatus,
			&item.Oversold, &item.Currency, &item.TotalMinor, &item.IssuedAt); err != nil {
			return billing.ListInvoicesResult{}, fmt.Errorf("scan invoice: %w", err)
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return billing.ListInvoicesResult{}, fmt.Errorf("iterate invoices: %w", err)
	}
	if len(result.Items) > filter.Limit {
		result.Items = result.Items[:filter.Limit]
		last := result.Items[len(result.Items)-1]
		result.NextCursor = encodeTimeCursor(last.IssuedAt, last.ID)
	}
	return result, nil
}

// ListClients reads a tenant-scoped client page.
func (r *Repository) ListClients(ctx context.Context, tenantID uuid.UUID, filter billing.ListClientsFilter) (billing.ListClientsResult, error) {
	name, id, hasCursor := decodeNameCursor(filter.Cursor)
	rows, err := r.pool.Query(ctx, `
		SELECT id, COALESCE(id_number, ''), name, COALESCE(phone, ''), COALESCE(email, ''),
		       invoice_count, last_invoice_at
		  FROM clients
		 WHERE tenant_id = $1
		   AND ($2 = '' OR name ILIKE '%' || $2 || '%' OR id_number ILIKE '%' || $2 || '%')
		   AND ($3 = '' OR (name, id) > ($3, $4::uuid))
		 ORDER BY name, id
		 LIMIT $5`, tenantID, filter.Query, name, nullableUUID(id, hasCursor), filter.Limit+1)
	if err != nil {
		return billing.ListClientsResult{}, fmt.Errorf("list clients: %w", err)
	}
	defer rows.Close()

	result := billing.ListClientsResult{Items: []billing.ClientSummary{}}
	for rows.Next() {
		var item billing.ClientSummary
		if err := rows.Scan(&item.ID, &item.IDNumber, &item.Name, &item.Phone, &item.Email,
			&item.InvoiceCount, &item.LastInvoiceAt); err != nil {
			return billing.ListClientsResult{}, fmt.Errorf("scan client: %w", err)
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return billing.ListClientsResult{}, fmt.Errorf("iterate clients: %w", err)
	}
	if len(result.Items) > filter.Limit {
		result.Items = result.Items[:filter.Limit]
		last := result.Items[len(result.Items)-1]
		result.NextCursor = encodeNameCursor(last.Name, last.ID)
	}
	return result, nil
}

// GetClient reads one client.
func (r *Repository) GetClient(ctx context.Context, tenantID, id uuid.UUID) (*billing.Client, error) {
	return getClient(ctx, r.pool, tenantID, id)
}

func getClient(ctx context.Context, exec pg.Executor, tenantID, id uuid.UUID) (*billing.Client, error) {
	var client billing.Client
	err := exec.QueryRow(ctx, `
		SELECT id, COALESCE(id_number, ''), name, COALESCE(phone, ''), COALESCE(address, ''),
		       COALESCE(email, ''), invoice_count, last_invoice_at, created_at
		  FROM clients WHERE tenant_id = $1 AND id = $2`, tenantID, id).Scan(
		&client.ID, &client.IDNumber, &client.Name, &client.Phone, &client.Address,
		&client.Email, &client.InvoiceCount, &client.LastInvoiceAt, &client.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, billing.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &client, nil
}

// CreateClient inserts a client. Duplicate id numbers are a conflict.
func (r *Repository) CreateClient(ctx context.Context, tenantID uuid.UUID, input billing.ClientInput, actor *uuid.UUID) (*billing.Client, error) {
	id := uuid.New()
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO clients (id, tenant_id, id_number, name, phone, address, email)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			id, tenantID, pg.NullString(input.IDNumber), input.Name,
			pg.NullString(input.Phone), pg.NullString(input.Address), pg.NullString(input.Email))
		if err != nil {
			if isUniqueViolation(err) {
				return billing.ErrAlreadyExists
			}
			return fmt.Errorf("create client: %w", err)
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID: tenantID, ActorUserID: actor, Action: "client.create",
			Entity: "client", EntityID: &id, After: input,
		})
	})
	if err != nil {
		return nil, err
	}
	return r.GetClient(ctx, tenantID, id)
}

// PutClient upserts a client with a caller-supplied id.
func (r *Repository) PutClient(ctx context.Context, tenantID, id uuid.UUID, input billing.ClientInput, actor *uuid.UUID) (*billing.Client, error) {
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var returned uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO clients (id, tenant_id, id_number, name, phone, address, email)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (id) DO UPDATE SET
				id_number = EXCLUDED.id_number, name = EXCLUDED.name,
				phone = EXCLUDED.phone, address = EXCLUDED.address,
				email = EXCLUDED.email, updated_at = now()
			WHERE clients.tenant_id = EXCLUDED.tenant_id
			RETURNING id`,
			id, tenantID, pg.NullString(input.IDNumber), input.Name,
			pg.NullString(input.Phone), pg.NullString(input.Address), pg.NullString(input.Email)).Scan(&returned)
		if errors.Is(err, pgx.ErrNoRows) {
			return billing.ErrNotFound
		}
		if err != nil {
			if isUniqueViolation(err) {
				return billing.ErrAlreadyExists
			}
			return fmt.Errorf("upsert client: %w", err)
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID: tenantID, ActorUserID: actor, Action: "client.upsert",
			Entity: "client", EntityID: &id, After: input,
		})
	})
	if err != nil {
		return nil, err
	}
	return r.GetClient(ctx, tenantID, id)
}

// PatchClient applies a partial update.
func (r *Repository) PatchClient(ctx context.Context, tenantID, id uuid.UUID, patch billing.ClientPatch, actor *uuid.UUID) (*billing.Client, error) {
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE clients SET
				id_number = COALESCE($3, id_number),
				name = COALESCE($4, name),
				phone = COALESCE($5, phone),
				address = COALESCE($6, address),
				email = COALESCE($7, email),
				updated_at = now()
			 WHERE tenant_id = $1 AND id = $2`,
			tenantID, id, patch.IDNumber, patch.Name, patch.Phone, patch.Address, patch.Email)
		if err != nil {
			if isUniqueViolation(err) {
				return billing.ErrAlreadyExists
			}
			return fmt.Errorf("patch client: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return billing.ErrNotFound
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID: tenantID, ActorUserID: actor, Action: "client.update",
			Entity: "client", EntityID: &id, After: patch,
		})
	})
	if err != nil {
		return nil, err
	}
	return r.GetClient(ctx, tenantID, id)
}

func isUniqueViolation(err error) bool {
	return isConstraintViolation(err, "")
}

func isConstraintViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return constraint == "" || pgErr.ConstraintName == constraint
}

// NextFolio returns the next available folio from the active pool without allocating it.
func (r *Repository) NextFolio(ctx context.Context, tenantID uuid.UUID) (int, error) {
	var nextFolio int
	err := r.pool.QueryRow(ctx, `
		SELECT next_folio
		  FROM folio_ranges
		 WHERE tenant_id = $1
		   AND device_id IS NULL
		   AND status = 'active'
		   AND next_folio <= end_folio
		 ORDER BY start_folio
		 LIMIT 1`, tenantID).Scan(&nextFolio)
	if errors.Is(err, pgx.ErrNoRows) {
		err = r.pool.QueryRow(ctx, `SELECT COALESCE(max(folio), 0) + 1 FROM invoices WHERE tenant_id = $1`, tenantID).Scan(&nextFolio)
	}
	if err != nil {
		return 0, fmt.Errorf("next folio: %w", err)
	}
	return nextFolio, nil
}

// Lease carves a block out of the tenant pool for a device.
func (r *Repository) Lease(ctx context.Context, tenantID, deviceID uuid.UUID, size int) (int, int, error) {
	var start, end int
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		start, end, _, err = leaseRange(ctx, tx, tenantID, deviceID, size)
		return err
	})
	return start, end, err
}

// Return marks a device range returned.
func (r *Repository) Return(ctx context.Context, tenantID, deviceID uuid.UUID) error {
	return pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return returnRange(ctx, tx, tenantID, deviceID)
	})
}

// ReclaimExpired releases device ranges whose lease expired.
func (r *Repository) ReclaimExpired(ctx context.Context, tenantID uuid.UUID) (int, error) {
	var count int
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE folio_ranges
			   SET status = 'reclaimed', returned_at = now()
			 WHERE tenant_id = $1
			   AND status = 'active'
			   AND expires_at IS NOT NULL
			   AND expires_at < now()`, tenantID)
		if err != nil {
			return fmt.Errorf("reclaim ranges: %w", err)
		}
		count = int(tag.RowsAffected())
		return nil
	})
	return count, err
}

func allocateFolio(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (int, uuid.UUID, error) {
	var (
		folio   int
		rangeID uuid.UUID
	)
	err := tx.QueryRow(ctx, `
		UPDATE folio_ranges
		   SET next_folio = next_folio + 1
		 WHERE id = (
			SELECT id FROM folio_ranges
			 WHERE tenant_id = $1
			   AND device_id IS NULL
			   AND status = 'active'
			   AND next_folio <= end_folio
			 ORDER BY start_folio
			 FOR UPDATE
			 LIMIT 1
		 )
		RETURNING next_folio - 1, id`, tenantID).Scan(&folio, &rangeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, uuid.Nil, billing.ErrNoFolios
	}
	if err != nil {
		return 0, uuid.Nil, fmt.Errorf("allocate folio: %w", err)
	}
	return folio, rangeID, nil
}

func folioBelongsToDevice(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, deviceID *uuid.UUID, folio int) (uuid.UUID, bool, error) {
	var (
		rangeID uuid.UUID
		err     error
	)
	if deviceID == nil {
		err = tx.QueryRow(ctx, `
			SELECT id FROM folio_ranges
			 WHERE tenant_id = $1
			   AND device_id IS NULL
			   AND status = 'active'
			   AND $2 BETWEEN start_folio AND end_folio
			 ORDER BY start_folio
			 LIMIT 1`,
			tenantID, folio).Scan(&rangeID)
	} else {
		err = tx.QueryRow(ctx, `
			SELECT id FROM folio_ranges
			 WHERE tenant_id = $1
			   AND device_id = $2
			   AND status IN ('active', 'exhausted')
			   AND $3 BETWEEN start_folio AND end_folio
			 ORDER BY start_folio
			 LIMIT 1`,
			tenantID, *deviceID, folio).Scan(&rangeID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("validate folio: %w", err)
	}
	return rangeID, true, nil
}

func leaseRange(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, size int) (int, int, uuid.UUID, error) {
	var start, end int
	err := tx.QueryRow(ctx, `
		UPDATE folio_ranges
		   SET next_folio = next_folio + $2
		 WHERE id = (
			SELECT id FROM folio_ranges
			 WHERE tenant_id = $1
			   AND device_id IS NULL
			   AND status = 'active'
			   AND next_folio + $2 - 1 <= end_folio
			 ORDER BY start_folio
			 FOR UPDATE
			 LIMIT 1
		 )
		RETURNING next_folio - $2, next_folio - 1`, tenantID, size).Scan(&start, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, uuid.Nil, billing.ErrNoFolios
	}
	if err != nil {
		return 0, 0, uuid.Nil, fmt.Errorf("lease range: %w", err)
	}

	rangeID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO folio_ranges (id, tenant_id, device_id, start_folio, end_folio, next_folio, status, expires_at)
		VALUES ($1, $2, $3, $4, $5, $4, 'active', now() + interval '7 days')`,
		rangeID, tenantID, deviceID, start, end); err != nil {
		return 0, 0, uuid.Nil, fmt.Errorf("create device range: %w", err)
	}
	return start, end, rangeID, nil
}

func returnRange(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE folio_ranges
		   SET status = 'returned', returned_at = now()
		 WHERE tenant_id = $1 AND device_id = $2 AND status = 'active'`,
		tenantID, deviceID)
	if err != nil {
		return fmt.Errorf("return range: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return billing.ErrNotFound
	}
	return nil
}

// cursor helpers keep the wire cursor opaque; callers must round-trip it.
func encodeNameCursor(name string, id uuid.UUID) string {
	return keyset.Encode(name, id.String())
}

func decodeNameCursor(raw string) (string, uuid.UUID, bool) {
	values, ok := keyset.Decode(raw)
	if !ok || len(values) != 2 {
		return "", uuid.Nil, false
	}
	id, err := uuid.Parse(values[1])
	if err != nil {
		return "", uuid.Nil, false
	}
	return values[0], id, true
}

func encodeTimeCursor(at time.Time, id uuid.UUID) string {
	return keyset.Encode(at.UTC().Format(time.RFC3339Nano), id.String())
}

func decodeTimeCursor(raw string) (time.Time, uuid.UUID, bool) {
	values, ok := keyset.Decode(raw)
	if !ok || len(values) != 2 {
		return time.Time{}, uuid.Nil, false
	}
	at, err := time.Parse(time.RFC3339Nano, values[0])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	id, err := uuid.Parse(values[1])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	return at, id, true
}

func nullableUUID(id uuid.UUID, ok bool) any {
	if !ok {
		return nil
	}
	return id
}

func nullableTime(at time.Time, ok bool) any {
	if !ok {
		return nil
	}
	return at
}

var _ billing.Repository = (*Repository)(nil)
