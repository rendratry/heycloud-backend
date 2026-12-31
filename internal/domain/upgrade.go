package domain

import "time"

// OrderItem is one package of an order and its price per term. On an upgrade
// invoice it is the new package.
type OrderItem struct {
	ID        int64  `db:"id"`
	InvoiceID int64  `db:"invoice_id"`
	Product   string `db:"product"`
	PackageID *int64 `db:"package_id"`
	// ReplacesID is the package that an upgrade was priced against.
	ReplacesID *int64 `db:"replaces_id"`
	Name       string `db:"name"`
	NameEN     string `db:"name_en"`
	PriceIDR   int64  `db:"price_idr"`
}

// Why a service cannot be upgraded now. These are also error codes.
const (
	UpgradeInvalidState = "invalid_state"
	// UpgradeRenewalFirst means the term ends soon. Its renewal has the price of
	// the current package, so it is paid first.
	UpgradeRenewalFirst = "renewal_first"
	// UpgradePartOfBundle means the bundle is upgraded as a whole.
	UpgradePartOfBundle = "part_of_bundle"
	UpgradeUnavailable  = "upgrade_unavailable"
)

// Covers reports whether no limit is lower than in old.
func (f PackageFeatures) Covers(old PackageFeatures) bool {
	return f.RAMMB >= old.RAMMB && f.CPU >= old.CPU && f.StorageGB >= old.StorageGB
}

// UpgradeCost is what a client pays to use a bigger package for the rest of the
// term: the price difference per term, for the days that are left. A term that
// was renewed early has more days left than one term. termStart and termEnd
// are the last term.
func UpgradeCost(difference int64, termStart, termEnd, now time.Time) (amount int64, daysLeft int) {
	daysLeft = max(0, int((termEnd.Sub(now)+day-1)/day))
	total := max(1, int64((termEnd.Sub(termStart)+day/2)/day))
	return max(difference*int64(daysLeft)/total, MinPaymentIDR), daysLeft
}
