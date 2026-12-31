package domain

import (
	"database/sql/driver"
	"encoding/json"
)

// NoMailDomain replaces the address of deleted accounts. No email goes there.
const NoMailDomain = "deleted.invalid"

// BillingProfile is what a client adds to their invoices. Empty fields are left out.
type BillingProfile struct {
	UserID  int64  `db:"user_id" json:"-"`
	Company string `db:"company" json:"company"`
	Address string `db:"address" json:"address"`
	// TaxID is an NPWP or NIK, digits only.
	TaxID     string `db:"tax_id" json:"tax_id"`
	UpdatedAt int64  `db:"updated_at" json:"-"`
}

// Buyer is who an invoice is billed to.
type Buyer struct {
	Name    string `json:"name"`
	Email   string `json:"email"`
	Company string `json:"company"`
	Address string `json:"address"`
	TaxID   string `json:"tax_id"`
}

func (b Buyer) Value() (driver.Value, error) {
	raw, err := json.Marshal(b)
	return string(raw), err
}

func (b *Buyer) Scan(src any) error { return scanJSON(src, b) }
