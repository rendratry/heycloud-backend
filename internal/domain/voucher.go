package domain

const (
	DiscountPercent = "percent"
	DiscountFixed   = "fixed"

	VoucherActive    = "active"
	VoucherScheduled = "scheduled"
	VoucherExpired   = "expired"
	VoucherUsedUp    = "used_up"
	VoucherInactive  = "inactive"

	// MinPaymentIDR is the smallest amount left to pay after a discount,
	// because payment channels refuse tiny amounts. A voucher can still cover
	// an order completely.
	MinPaymentIDR = 10_000
)

// Voucher is a discount code for one invoice.
type Voucher struct {
	ID   int64  `db:"id" json:"id"`
	Code string `db:"code" json:"code"`
	// Note is for superadmins only.
	Note         string `db:"note" json:"note"`
	DiscountType string `db:"discount_type" json:"discount_type"`
	// DiscountValue is a percentage or an amount in rupiah.
	DiscountValue  int64  `db:"discount_value" json:"discount_value"`
	MaxDiscountIDR *int64 `db:"max_discount_idr" json:"max_discount_idr"`
	// MinOrderIDR is compared with the whole order before the discount.
	MinOrderIDR int64 `db:"min_order_idr" json:"min_order_idr"`
	// Products limits the discount to these products. Empty means all.
	Products       StringList `db:"products" json:"products"`
	BillingCycle   *string    `db:"billing_cycle" json:"billing_cycle"`
	MaxUses        *int       `db:"max_uses" json:"max_uses"`
	MaxUsesPerUser *int       `db:"max_uses_per_user" json:"max_uses_per_user"`
	StartsAt       *int64     `db:"starts_at" json:"starts_at"`
	EndsAt         *int64     `db:"ends_at" json:"ends_at"`
	IsActive       bool       `db:"is_active" json:"is_active"`
	CreatedAt      int64      `db:"created_at" json:"created_at"`
	UpdatedAt      int64      `db:"updated_at" json:"updated_at"`
}

// OrderLine is one package or add-on on an invoice.
type OrderLine struct {
	Product   string
	Name      string
	NameEN    string `json:"-"`
	PriceIDR  int64
	PackageID int64
	AddonID   int64 // instead of PackageID
	Amount    int   // of the add-on
}

// Discount returns how much the voucher takes off the lines at time now, or
// why it does not apply. Usage limits need the database and are not checked.
func (v Voucher) Discount(lines []OrderLine, cycle string, now int64) (int64, error) {
	// A code that is not live yet must look like one that does not exist.
	if !v.IsActive || v.StartsAt != nil && now < *v.StartsAt {
		return 0, ErrInvalidVoucher()
	}
	if v.EndsAt != nil && now > *v.EndsAt {
		return 0, E(KindConflict, "voucher_expired", "this voucher has expired")
	}
	var subtotal, eligible int64
	for _, l := range lines {
		subtotal += l.PriceIDR
		if len(v.Products) == 0 || v.Products.Contains(l.Product) {
			eligible += l.PriceIDR
		}
	}
	if eligible == 0 || v.BillingCycle != nil && *v.BillingCycle != cycle {
		return 0, errVoucherNotApplicable()
	}
	if subtotal < v.MinOrderIDR {
		return 0, E(KindConflict, "voucher_min_order", "this voucher needs an order of at least Rp%d", v.MinOrderIDR)
	}
	discount := v.DiscountValue
	if v.DiscountType == DiscountPercent {
		discount = eligible * v.DiscountValue / 100
		if v.MaxDiscountIDR != nil {
			discount = min(discount, *v.MaxDiscountIDR)
		}
	}
	discount = min(discount, eligible)
	if left := subtotal - discount; left > 0 && left < MinPaymentIDR {
		discount = subtotal - MinPaymentIDR
	}
	if discount <= 0 {
		return 0, errVoucherNotApplicable()
	}
	return discount, nil
}

// ErrInvalidVoucher does not tell whether the code exists.
func ErrInvalidVoucher() error {
	return E(KindConflict, "voucher_invalid", "this voucher code is not valid")
}

func errVoucherNotApplicable() error {
	return E(KindConflict, "voucher_not_applicable", "this voucher does not apply to this order")
}
