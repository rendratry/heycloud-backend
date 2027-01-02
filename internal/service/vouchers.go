package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// Vouchers manages discount codes. Billing applies them.
type Vouchers struct {
	Store *repository.Store
}

type VoucherInput struct {
	Code           string   `json:"code" validate:"required,max=40"`
	Note           string   `json:"note" validate:"max=200"`
	DiscountType   string   `json:"discount_type" validate:"required,oneof=percent fixed"`
	DiscountValue  int64    `json:"discount_value" validate:"required,gte=1,lte=1000000000"`
	MaxDiscountIDR *int64   `json:"max_discount_idr" validate:"omitempty,gte=1,lte=1000000000"`
	MinOrderIDR    int64    `json:"min_order_idr" validate:"gte=0,lte=1000000000"`
	Products       []string `json:"products" validate:"max=4,unique,dive,oneof=landing_page backend database bundle"`
	BillingCycle   *string  `json:"billing_cycle" validate:"omitempty,oneof=monthly yearly"`
	NewUserDays    *int     `json:"new_user_days" validate:"omitempty,gte=1,lte=365"`
	SmallestOnly   bool     `json:"smallest_only"`
	MaxUses        *int     `json:"max_uses" validate:"omitempty,gte=1,lte=1000000"`
	MaxUsesPerUser *int     `json:"max_uses_per_user" validate:"omitempty,gte=1,lte=1000000"`
	StartsAt       *int64   `json:"starts_at" validate:"omitempty,gte=1"`
	EndsAt         *int64   `json:"ends_at" validate:"omitempty,gte=1"`
	IsActive       *bool    `json:"is_active" validate:"required"`
}

var voucherPattern = regexp.MustCompile(`^[A-Z0-9](?:[A-Z0-9-]{1,30}[A-Z0-9])$`)

func normalizeVoucher(code string) string { return strings.ToUpper(strings.TrimSpace(code)) }

func (in VoucherInput) voucher() (domain.Voucher, error) {
	v := domain.Voucher{Code: normalizeVoucher(in.Code), Note: strings.TrimSpace(in.Note), DiscountType: in.DiscountType, DiscountValue: in.DiscountValue,
		MaxDiscountIDR: in.MaxDiscountIDR, MinOrderIDR: in.MinOrderIDR, Products: slices.Clone(in.Products), BillingCycle: in.BillingCycle,
		NewUserDays: in.NewUserDays, SmallestOnly: in.SmallestOnly,
		MaxUses: in.MaxUses, MaxUsesPerUser: in.MaxUsesPerUser, StartsAt: in.StartsAt, EndsAt: in.EndsAt, IsActive: *in.IsActive}
	if !voucherPattern.MatchString(v.Code) {
		return v, domain.E(domain.KindInvalid, "invalid_voucher_code", "code must be 3 to 32 characters of A-Z, 0-9 and hyphens")
	}
	if v.DiscountType == domain.DiscountPercent && v.DiscountValue > 100 {
		return v, domain.E(domain.KindInvalid, "invalid_discount", "a percentage cannot be above 100")
	}
	if v.DiscountType == domain.DiscountFixed && v.MaxDiscountIDR != nil {
		return v, domain.E(domain.KindInvalid, "invalid_discount", "max_discount_idr only fits a percentage")
	}
	if v.StartsAt != nil && v.EndsAt != nil && *v.EndsAt <= *v.StartsAt {
		return v, domain.E(domain.KindInvalid, "invalid_period", "ends_at must be after starts_at")
	}
	return v, nil
}

// Save creates a voucher when id is 0. Existing invoices keep their discount.
func (s *Vouchers) Save(ctx context.Context, id int64, in VoucherInput) (repository.VoucherRow, error) {
	v, err := in.voucher()
	if err != nil {
		return repository.VoucherRow{}, err
	}
	if v.ID = id; id == 0 {
		err = s.Store.CreateVoucher(ctx, &v)
	} else {
		err = s.Store.UpdateVoucher(ctx, &v)
	}
	if repository.IsDuplicate(err) {
		err = domain.E(domain.KindConflict, "voucher_code_taken", "another voucher already uses this code")
	}
	if err != nil {
		return repository.VoucherRow{}, err
	}
	return s.Get(ctx, v.ID)
}

func (s *Vouchers) Get(ctx context.Context, id int64) (repository.VoucherRow, error) {
	v, err := s.Store.VoucherRowByID(ctx, id)
	return v, orNotFound(err, "voucher")
}

func (s *Vouchers) Delete(ctx context.Context, id int64) error {
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	err := s.Store.DeleteVoucher(ctx, id)
	if repository.IsReferenced(err) {
		return domain.E(domain.KindConflict, "voucher_in_use", "orders use this voucher, deactivate it instead")
	}
	return err
}

// QuoteInput names what a client is about to order.
type QuoteInput struct {
	Code              string `json:"code" validate:"required,max=40"`
	PackageID         int64  `json:"package_id" validate:"required"`
	DatabasePackageID int64  `json:"database_package_id"`
	BackupAddonID     int64  `json:"backup_addon_id"`
	BillingCycle      string `json:"billing_cycle" validate:"required,oneof=monthly yearly"`
}

type Quote struct {
	Code        string `json:"code"`
	SubtotalIDR int64  `json:"subtotal_idr"`
	DiscountIDR int64  `json:"discount_idr"`
	AmountIDR   int64  `json:"amount_idr"`
}

// QuoteVoucher prices an order with a voucher without using the voucher up.
func (b *Billing) QuoteVoucher(ctx context.Context, userID int64, in QuoteInput) (Quote, error) {
	var lines []domain.OrderLine
	for _, id := range []int64{in.PackageID, in.DatabasePackageID} {
		if id == 0 {
			continue
		}
		pkg, err := b.soldPackage(ctx, id)
		if err != nil {
			return Quote{}, err
		}
		lines = append(lines, orderLine(pkg, in.BillingCycle))
	}
	lines, err := b.withBackups(ctx, lines, nil, in.BackupAddonID, in.BillingCycle)
	if err != nil {
		return Quote{}, err
	}
	v, err := b.Store.VoucherByCode(ctx, normalizeVoucher(in.Code))
	inv := newInvoice(userID, in.BillingCycle, lines)
	if err == nil {
		err = applyVoucher(ctx, b.Store, inv, v, lines)
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrInvalidVoucher()
	}
	return Quote{Code: v.Code, SubtotalIDR: inv.SubtotalIDR, DiscountIDR: inv.DiscountIDR, AmountIDR: inv.AmountIDR}, err
}

// redeemVoucher applies a voucher to an invoice that the same transaction is
// about to save. It must run first, see LockVoucher.
func redeemVoucher(ctx context.Context, tx *repository.Store, inv *domain.Invoice, code string, lines []domain.OrderLine) error {
	if code = normalizeVoucher(code); code == "" {
		return nil
	}
	v, err := tx.LockVoucher(ctx, code)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrInvalidVoucher()
	}
	if err != nil {
		return err
	}
	return applyVoucher(ctx, tx, inv, v, lines)
}

func applyVoucher(ctx context.Context, store *repository.Store, inv *domain.Invoice, v domain.Voucher, lines []domain.OrderLine) error {
	if v.SmallestOnly {
		var err error
		if lines, err = markSmallest(ctx, store, lines, inv.BillingCycle); err != nil {
			return err
		}
	}
	now := repository.Now()
	discount, err := v.Discount(lines, inv.BillingCycle, now)
	if err != nil {
		return err
	}
	unverified := false
	if v.NewUserDays != nil {
		user, err := store.UserByID(ctx, inv.UserID)
		if err != nil {
			return err
		}
		if err := v.CheckNewUser(user.CreatedAt, now); err != nil {
			return err
		}
		unverified = user.EmailVerifiedAt == nil
	}
	if err := checkVoucherUses(ctx, store, v, inv.UserID); err != nil {
		return err
	}
	if unverified {
		return domain.E(domain.KindConflict, "voucher_needs_email", "confirm your email address to use this voucher")
	}
	inv.VoucherID, inv.VoucherCode = &v.ID, &v.Code
	inv.DiscountIDR, inv.AmountIDR = discount, inv.SubtotalIDR-discount
	return nil
}

// markSmallest returns the lines with Smallest set.
func markSmallest(ctx context.Context, store *repository.Store, lines []domain.OrderLine, cycle string) ([]domain.OrderLine, error) {
	packages, err := store.Packages(ctx, true)
	lines = slices.Clone(lines)
	for i, l := range lines {
		lines[i].Smallest = l.PackageID != 0 && !slices.ContainsFunc(packages, func(p domain.Package) bool {
			return p.Product == l.Product && price(p, cycle) < l.PriceIDR
		})
	}
	return lines, err
}

func checkVoucherUses(ctx context.Context, store *repository.Store, v domain.Voucher, userID int64) error {
	// A voucher for new clients counts a second account of the same person too.
	all, own, err := store.VoucherUses(ctx, v.ID, userID, v.NewUserDays != nil)
	if err != nil {
		return err
	}
	if v.MaxUsesPerUser != nil && own >= *v.MaxUsesPerUser {
		return domain.E(domain.KindConflict, "voucher_already_used", "you have already used this voucher")
	}
	if v.MaxUses != nil && all >= *v.MaxUses {
		return domain.E(domain.KindConflict, "voucher_used_up", "this voucher has been used up")
	}
	return nil
}

// WelcomeOffer is a voucher for new clients that one client can still use.
type WelcomeOffer struct {
	Code           string            `json:"code"`
	DiscountType   string            `json:"discount_type"`
	DiscountValue  int64             `json:"discount_value"`
	MaxDiscountIDR *int64            `json:"max_discount_idr"`
	Products       domain.StringList `json:"products"`
	BillingCycle   *string           `json:"billing_cycle"`
	SmallestOnly   bool              `json:"smallest_only"`
	ClaimUntil     int64             `json:"claim_until"`
	// EmailVerified is false when the client has to confirm their address first.
	EmailVerified bool `json:"email_verified"`
}

func (o WelcomeOffer) freeMonth() bool {
	return o.DiscountType == domain.DiscountPercent && o.DiscountValue == 100 && o.MaxDiscountIDR == nil && o.BillingCycle != nil && *o.BillingCycle == domain.CycleMonthly
}

const (
	// offerReminder is how long before the end a client is reminded.
	offerReminder = 3 * 24 * time.Hour
	// minRemindedDays leaves out offers that end soon after signing up.
	minRemindedDays = 7
)

// RemindOffers emails clients whose voucher for new clients ends soon. Each
// client gets one email per voucher, and none once it was used.
func (b *Billing) RemindOffers(ctx context.Context) error {
	if !b.Mail.Enabled() {
		return nil
	}
	now := time.Now()
	vouchers, err := b.Store.NewUserVouchers(ctx, now.UnixMilli())
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range vouchers {
		if *v.NewUserDays < minRemindedDays {
			continue
		}
		oldest := now.AddDate(0, 0, -*v.NewUserDays)
		users, err := b.Store.ClientsToRemind(ctx, oldest.UnixMilli(), oldest.Add(offerReminder).UnixMilli(), offerEndingKey(v.ID, 0))
		if err != nil {
			return err
		}
		for _, u := range users {
			offer, err := b.WelcomeOffer(ctx, u)
			if err == nil && offer != nil && offer.Code == v.Code {
				err = b.Mail.offerEnding(ctx, b.Store, u, v.ID, *offer)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("remind client %d of voucher %d: %w", u.ID, v.ID, err))
			}
		}
	}
	return errors.Join(errs...)
}

// offerEndingKey names the email. Without a user it is the start of all keys
// for the voucher.
func offerEndingKey(voucherID, userID int64) string {
	key := fmt.Sprintf("offer-ending:%d:", voucherID)
	if userID != 0 {
		key += strconv.FormatInt(userID, 10)
	}
	return key
}

// PublicOffer is what visitors are told about the voucher for new clients.
type PublicOffer struct {
	// Code goes into the order link, so that choosing a package claims the offer.
	Code           string            `json:"code"`
	DiscountType   string            `json:"discount_type"`
	DiscountValue  int64             `json:"discount_value"`
	MaxDiscountIDR *int64            `json:"max_discount_idr"`
	Products       domain.StringList `json:"products"`
	BillingCycle   *string           `json:"billing_cycle"`
	SmallestOnly   bool              `json:"smallest_only"`
	NewUserDays    int               `json:"new_user_days"`
}

// PublicOffer returns the newest voucher for new clients that still has uses
// left, or nil.
func (b *Billing) PublicOffer(ctx context.Context) (*PublicOffer, error) {
	vouchers, err := b.Store.NewUserVouchers(ctx, repository.Now())
	if err != nil {
		return nil, err
	}
	for _, v := range vouchers {
		if v.MaxUses != nil {
			used, err := b.Store.VoucherTotalUses(ctx, v.ID)
			if err != nil {
				return nil, err
			}
			if used >= *v.MaxUses {
				continue
			}
		}
		return &PublicOffer{Code: v.Code, DiscountType: v.DiscountType, DiscountValue: v.DiscountValue, MaxDiscountIDR: v.MaxDiscountIDR,
			Products: v.Products, BillingCycle: v.BillingCycle, SmallestOnly: v.SmallestOnly, NewUserDays: *v.NewUserDays}, nil
	}
	return nil, nil
}

// WelcomeOffer returns the newest voucher for new clients that the client can
// still use, or nil.
func (b *Billing) WelcomeOffer(ctx context.Context, user domain.User) (*WelcomeOffer, error) {
	if user.Role != domain.RoleClient {
		return nil, nil
	}
	now := repository.Now()
	vouchers, err := b.Store.NewUserVouchers(ctx, now)
	if err != nil {
		return nil, err
	}
	for _, v := range vouchers {
		if v.CheckNewUser(user.CreatedAt, now) != nil {
			continue
		}
		err := checkVoucherUses(ctx, b.Store, v, user.ID)
		var refused *domain.Error
		if errors.As(err, &refused) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &WelcomeOffer{Code: v.Code, DiscountType: v.DiscountType, DiscountValue: v.DiscountValue, MaxDiscountIDR: v.MaxDiscountIDR,
			Products: v.Products, BillingCycle: v.BillingCycle, SmallestOnly: v.SmallestOnly, ClaimUntil: v.ClaimUntil(user.CreatedAt), EmailVerified: user.EmailVerifiedAt != nil}, nil
	}
	return nil, nil
}
