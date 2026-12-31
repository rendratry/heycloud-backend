package domain

const (
	// AddonStorage is extra storage for a landing page or a backend, in GB.
	AddonStorage = "storage"
	// AddonBackup lets a client download and restore the daily backups of a
	// database. The amount is the number of days that they are kept.
	AddonBackup = "database_backup"
)

// Addon is one size of something that clients can buy on top of a package. The
// superadmin sets the sizes and prices.
type Addon struct {
	ID   int64  `db:"id" json:"id"`
	Kind string `db:"kind" json:"kind"`
	// Amount is the size, in the unit of its kind.
	Amount          int   `db:"amount" json:"amount"`
	PriceMonthlyIDR int64 `db:"price_monthly_idr" json:"price_monthly_idr"`
	PriceYearlyIDR  int64 `db:"price_yearly_idr" json:"price_yearly_idr"`
	IsActive        bool  `db:"is_active" json:"is_active"`
	CreatedAt       int64 `db:"created_at" json:"created_at"`
	UpdatedAt       int64 `db:"updated_at" json:"updated_at"`
}

// Add-ons in OrderItem.Product. An order has at most one website and one
// backend.
const (
	ItemSiteStorage = "landing_page_storage"
	ItemAppStorage  = "backend_storage"
	ItemBackup      = "database_backup"
)

// IsAddon tells an add-on from a package.
func (i OrderItem) IsAddon() bool {
	return i.Product == ItemSiteStorage || i.Product == ItemAppStorage || i.Product == ItemBackup
}

// StorageItem is the OrderItem.Product of the service's extra storage.
func (d Deployment) StorageItem() string {
	if d.IsApp() {
		return ItemAppStorage
	}
	return ItemSiteStorage
}

// Photo is a picture that a client uploaded for a landing page.
type Photo struct {
	Name         string `db:"name"`
	DeploymentID int64  `db:"deployment_id"`
	SizeBytes    int64  `db:"size_bytes"`
	CreatedAt    int64  `db:"created_at"`
}
