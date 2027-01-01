package domain

import (
	"database/sql/driver"
	"encoding/json"
	"time"
)

const (
	DomainPendingPayment = "pending_payment"
	DomainRegistering    = "registering"
	DomainActive         = "active"
	// DomainFailed means that the name cannot be registered, and that staff has
	// to give the money back.
	DomainFailed    = "failed"
	DomainExpired   = "expired"
	DomainCancelled = "cancelled"

	// DomainRenewalLead is how long before the end a renewal is invoiced. It is
	// longer than for services, because a lost domain is hard to get back.
	DomainRenewalLead = 30 * day
	// DomainGrace is how long after the end the name stays reserved here. The
	// registry keeps it for the old owner for about as long.
	DomainGrace = 30 * day
)

// DomainPrice is what one extension costs per year.
type DomainPrice struct {
	TLD         string `db:"tld" json:"tld"`
	RegisterIDR int64  `db:"register_idr" json:"register_idr"`
	RenewIDR    int64  `db:"renew_idr" json:"renew_idr"`
	IsActive    bool   `db:"is_active" json:"is_active"`
	Position    int    `db:"position" json:"position"`
}

// Registrant is the owner of a domain as the registry knows them.
type Registrant struct {
	Name         string `json:"name" validate:"required,min=3,max=100"`
	Organization string `json:"organization" validate:"max=100"`
	Email        string `json:"email" validate:"required,email,max=190"`
	Phone        string `json:"phone" validate:"required,max=20"`
	Address      string `json:"address" validate:"required,min=5,max=200"`
	City         string `json:"city" validate:"required,min=2,max=60"`
	Province     string `json:"province" validate:"required,min=2,max=60"`
	PostalCode   string `json:"postal_code" validate:"required,len=5,numeric"`
}

func (r Registrant) Value() (driver.Value, error) {
	raw, err := json.Marshal(r)
	return string(raw), err
}

func (r *Registrant) Scan(src any) error { return scanJSON(src, r) }

// SoldDomain is a domain that a client bought here.
type SoldDomain struct {
	ID           int64      `db:"id" json:"id"`
	UserID       int64      `db:"user_id" json:"user_id"`
	DeploymentID int64      `db:"deployment_id" json:"deployment_id"`
	InvoiceID    int64      `db:"invoice_id" json:"invoice_id"`
	Name         string     `db:"name" json:"name"`
	LiveName     *string    `db:"live_name" json:"-"`
	Status       string     `db:"status" json:"status"`
	PriceIDR     int64      `db:"price_idr" json:"price_idr"`
	Contact      Registrant `db:"contact" json:"contact"`
	Reference    string     `db:"reference" json:"-"`
	ExpiresAt    *int64     `db:"expires_at" json:"expires_at"`
	RenewTo      *int64     `db:"renew_to" json:"renew_to"`
	Attach       bool       `db:"attach" json:"-"`
	Records      string     `db:"records" json:"-"`
	// Nameservers are the client's own, separated by commas. Empty means that the
	// DNS is managed here.
	Nameservers    string `db:"nameservers" json:"-"`
	OwnNameservers string `db:"own_nameservers" json:"-"`
	Attempts       int    `db:"attempts" json:"-"`
	NextTryAt      int64  `db:"next_try_at" json:"-"`
	LastError      string `db:"last_error" json:"-"`
	CreatedAt      int64  `db:"created_at" json:"created_at"`
	UpdatedAt      int64  `db:"updated_at" json:"updated_at"`
}

// DomainRetry spaces attempts at the registrar: one minute at first, at most
// an hour.
func DomainRetry(attempts int) time.Duration {
	return min(time.Hour, time.Minute<<min(attempts, 6))
}
