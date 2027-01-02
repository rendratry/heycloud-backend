package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// VoucherRow adds usage. An unpaid order holds its use until it is closed.
type VoucherRow struct {
	domain.Voucher
	Uses        int   `db:"uses" json:"uses"`
	PaidUses    int   `db:"paid_uses" json:"paid_uses"`
	DiscountIDR int64 `db:"discount_idr" json:"discount_idr"` // given on paid invoices
	// Status is the reason a voucher does or does not work right now.
	Status string `db:"status" json:"status"`
}

// voucherRows takes the current time twice.
const voucherRows = `SELECT r.*, CASE
		WHEN NOT r.is_active THEN 'inactive'
		WHEN r.ends_at < ? THEN 'expired'
		WHEN r.uses >= r.max_uses THEN 'used_up'
		WHEN r.starts_at > ? THEN 'scheduled'
		ELSE 'active' END AS status
	FROM (SELECT v.*, COALESCE(u.uses, 0) AS uses, COALESCE(u.paid_uses, 0) AS paid_uses, COALESCE(u.discount_idr, 0) AS discount_idr
		FROM vouchers v LEFT JOIN (SELECT voucher_id, COUNT(*) AS uses, CAST(SUM(status = 'paid') AS SIGNED) AS paid_uses,
			CAST(SUM(IF(status = 'paid', discount_idr, 0)) AS SIGNED) AS discount_idr
			FROM invoices WHERE voucher_id IS NOT NULL AND status IN ('unpaid','paid') GROUP BY voucher_id) u ON u.voucher_id = v.id) r`

type VoucherFilter struct {
	Query, Status string
	Limit, Offset int
}

func (s *Store) VoucherRows(ctx context.Context, f VoucherFilter) ([]VoucherRow, int, error) {
	now := Now()
	from, args := ` FROM (`+voucherRows+`) x WHERE 1 = 1`, []any{now, now}
	if f.Status != "" {
		from, args = from+" AND x.status = ?", append(args, f.Status)
	}
	if f.Query != "" {
		// LOCATE has no wildcards to escape.
		from, args = from+" AND (LOCATE(?, x.code) > 0 OR LOCATE(?, x.note) > 0)", append(args, f.Query, f.Query)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*)`+from, args...); err != nil {
		return nil, 0, err
	}
	out := []VoucherRow{}
	err := s.list(ctx, &out, `SELECT x.*`+from+` ORDER BY x.id DESC LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	return out, total, err
}

func (s *Store) VoucherRowByID(ctx context.Context, id int64) (v VoucherRow, err error) {
	now := Now()
	return v, s.get(ctx, &v, voucherRows+` WHERE r.id = ?`, now, now, id)
}

func (s *Store) VoucherByCode(ctx context.Context, code string) (v domain.Voucher, err error) {
	return v, s.get(ctx, &v, `SELECT * FROM vouchers WHERE code = ?`, code)
}

// LockVoucher makes orders with the same voucher wait for each other. Call it
// first in the transaction, so that later counts see every earlier order.
func (s *Store) LockVoucher(ctx context.Context, code string) (v domain.Voucher, err error) {
	return v, s.get(ctx, &v, `SELECT * FROM vouchers WHERE code = ? FOR UPDATE`, code)
}

// NewUserVouchers returns the live vouchers for new clients, newest first.
func (s *Store) NewUserVouchers(ctx context.Context, now int64) (out []domain.Voucher, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM vouchers WHERE new_user_days IS NOT NULL AND is_active
		AND (starts_at IS NULL OR starts_at <= ?) AND (ends_at IS NULL OR ends_at >= ?) ORDER BY id DESC`, now, now)
}

// VoucherTotalUses counts the invoices that hold or used a voucher.
func (s *Store) VoucherTotalUses(ctx context.Context, id int64) (n int, err error) {
	return n, s.get(ctx, &n, `SELECT COUNT(*) FROM invoices WHERE voucher_id = ? AND status IN ('unpaid','paid')`, id)
}

// VoucherUses counts all uses, and those of one client. With samePerson, uses
// of other accounts with the same phone number count as own, and so do paid
// invoices in the same email address, which outlive a deleted account.
func (s *Store) VoucherUses(ctx context.Context, id, userID int64, samePerson bool) (all, own int, err error) {
	var n struct {
		All int `db:"all_uses"`
		Own int `db:"own_uses"`
	}
	err = s.get(ctx, &n, `SELECT COUNT(*) AS all_uses, CAST(COALESCE(SUM(i.user_id = me.id
			OR ? AND (me.phone <> '' AND u.phone = me.phone OR COALESCE(i.buyer->>'$.email' = me.email, FALSE))), 0) AS SIGNED) AS own_uses
		FROM invoices i JOIN users u ON u.id = i.user_id JOIN users me ON me.id = ?
		WHERE i.voucher_id = ? AND i.status IN ('unpaid','paid')`, samePerson, userID, id)
	return n.All, n.Own, err
}

func (s *Store) CreateVoucher(ctx context.Context, v *domain.Voucher) (err error) {
	v.CreatedAt = Now()
	v.UpdatedAt = v.CreatedAt
	v.ID, err = s.insert(ctx, `INSERT INTO vouchers
		(code, note, discount_type, discount_value, max_discount_idr, min_order_idr, products, billing_cycle,
		 new_user_days, smallest_only, max_uses, max_uses_per_user, starts_at, ends_at, is_active, created_at, updated_at)
		VALUES (:code, :note, :discount_type, :discount_value, :max_discount_idr, :min_order_idr, :products, :billing_cycle,
		 :new_user_days, :smallest_only, :max_uses, :max_uses_per_user, :starts_at, :ends_at, :is_active, :created_at, :updated_at)`, v)
	return err
}

func (s *Store) UpdateVoucher(ctx context.Context, v *domain.Voucher) error {
	_, err := s.exec(ctx, `UPDATE vouchers SET code = ?, note = ?, discount_type = ?, discount_value = ?, max_discount_idr = ?,
		min_order_idr = ?, products = ?, billing_cycle = ?, new_user_days = ?, smallest_only = ?, max_uses = ?, max_uses_per_user = ?, starts_at = ?, ends_at = ?,
		is_active = ?, updated_at = ? WHERE id = ?`,
		v.Code, v.Note, v.DiscountType, v.DiscountValue, v.MaxDiscountIDR, v.MinOrderIDR, v.Products, v.BillingCycle,
		v.NewUserDays, v.SmallestOnly, v.MaxUses, v.MaxUsesPerUser, v.StartsAt, v.EndsAt, v.IsActive, Now(), v.ID)
	return err
}

// DeleteVoucher fails with IsReferenced once an invoice names the voucher.
func (s *Store) DeleteVoucher(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `DELETE FROM vouchers WHERE id = ?`, id)
	return err
}
