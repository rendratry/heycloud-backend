package domain

import "time"

// OrderItem is one package of an order and its price per term. On an upgrade
// invoice it is the new package.
type OrderItem struct {
	ID        int64  `db:"id"`
	InvoiceID int64  `db:"invoice_id"`
	Product   string `db:"product"`
	PackageID *int64 `db:"package_id"` // nil for an add-on
	// ReplacesID is the package that an upgrade was priced against.
	ReplacesID *int64 `db:"replaces_id"`
	// AddonID is what an upgrade invoice was opened for.
	AddonID *int64 `db:"addon_id"`
	// Amount is the size of an add-on: all of it on an order, and what is added
	// on an upgrade invoice.
	Amount int `db:"amount"`
	// Ends means that the client gives the add-on back at the next renewal.
	Ends     bool   `db:"ends"`
	Name     string `db:"name"`
	NameEN   string `db:"name_en"`
	PriceIDR int64  `db:"price_idr"`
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
	// StorageUnused means that the service keeps no files.
	StorageUnused = "storage_unused"
	// StorageEnding means that the extra storage is not renewed. The client
	// takes that back before buying more.
	StorageEnding = "storage_ending"
	// BackupsEnding is the same for the backup add-on, BackupsDisabled means that
	// no storage for backups is configured.
	BackupsEnding   = "backups_ending"
	BackupsDisabled = "backups_disabled"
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
	exact, daysLeft := ProratedCost(difference, termStart, termEnd, now)
	return max(exact, MinPaymentIDR), daysLeft
}

// ProratedCost is UpgradeCost before the least amount that can be paid.
func ProratedCost(difference int64, termStart, termEnd, now time.Time) (amount int64, daysLeft int) {
	daysLeft = max(0, int((termEnd.Sub(now)+day-1)/day))
	total := max(1, int64((termEnd.Sub(termStart)+day/2)/day))
	return difference * int64(daysLeft) / total, daysLeft
}
