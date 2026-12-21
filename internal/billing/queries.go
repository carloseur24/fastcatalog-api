package billing

import (
	"time"

	"github.com/google/uuid"
)

// ClientSummary is one row of the client list.
type ClientSummary struct {
	ID            uuid.UUID  `json:"id"`
	IDNumber      string     `json:"id_number"`
	Name          string     `json:"name"`
	Phone         string     `json:"phone"`
	Email         string     `json:"email"`
	InvoiceCount  int        `json:"invoice_count"`
	LastInvoiceAt *time.Time `json:"last_invoice_at"`
}

// ListClientsFilter selects a keyset page ordered by name and id.
type ListClientsFilter struct {
	Query  string
	Cursor string
	Limit  int
}

// ListClientsResult is one page of clients.
type ListClientsResult struct {
	Items      []ClientSummary
	NextCursor string
}

// InvoiceSummary is one row of the invoice list.
type InvoiceSummary struct {
	ID          uuid.UUID `json:"id"`
	Folio       int64     `json:"folio"`
	Status      string    `json:"status"`
	StockStatus string    `json:"stock_status"`
	Oversold    bool      `json:"oversold"`
	Currency    string    `json:"currency"`
	TotalMinor  int64     `json:"total_minor"`
	IssuedAt    time.Time `json:"issued_at"`
}

// ListInvoicesFilter selects a keyset page ordered by issued_at and id.
type ListInvoicesFilter struct {
	Status string
	From   time.Time
	To     time.Time
	Cursor string
	Limit  int
}

// ListInvoicesResult is one page of invoices.
type ListInvoicesResult struct {
	Items      []InvoiceSummary
	NextCursor string
}

// Client is the full client representation.
type Client struct {
	ID            uuid.UUID  `json:"id"`
	IDNumber      string     `json:"id_number"`
	Name          string     `json:"name"`
	Phone         string     `json:"phone"`
	Address       string     `json:"address"`
	Email         string     `json:"email"`
	InvoiceCount  int        `json:"invoice_count"`
	LastInvoiceAt *time.Time `json:"last_invoice_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

// ClientPatch is a partial client update.
type ClientPatch struct {
	IDNumber *string `json:"id_number"`
	Name     *string `json:"name"`
	Phone    *string `json:"phone"`
	Address  *string `json:"address"`
	Email    *string `json:"email"`
}
