package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/rendratry/heycloud-backend/internal/avatar"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	emailChangeIssuer = "heycloud-email-change"
	emailVerifyIssuer = "heycloud-email-verify"
	maxPageSites      = 1000
)

// Accounts is what clients change about their own account.
type Accounts struct {
	TwoStep     *TwoStep
	Auth        *Auth
	Mail        *Mail
	Deployments *Deployments
	Uploads     *Uploads
	Photos      *Photos
}

// Account is everything the settings page shows besides the user.
type Account struct {
	User domain.User `json:"user"`
	// HasPassword is false for clients who only ever used Google.
	HasPassword  bool                        `json:"has_password"`
	GoogleLinked bool                        `json:"google_linked"`
	Billing      domain.BillingProfile       `json:"billing"`
	Blockers     repository.DeletionBlockers `json:"deletion_blockers"`
}

type ProfileInput struct {
	Name  string `json:"name" validate:"required,min=2,max=120"`
	Phone string `json:"phone" validate:"required,max=20"`
}

type BillingInput struct {
	Company string `json:"company" validate:"max=120"`
	Address string `json:"address" validate:"max=300"`
	TaxID   string `json:"tax_id" validate:"max=30"`
}

type EmailChoicesInput struct {
	Reminders *bool `json:"email_reminders" validate:"required"`
	Tickets   *bool `json:"email_tickets" validate:"required"`
}

type ChangeEmailInput struct {
	Email    string `json:"email" validate:"required,email,max=190"`
	Password string `json:"password" validate:"required,max=72"`
	// Code is of the second login step. Only accounts that use it need one.
	Code string `json:"code" validate:"max=40"`
}

type ConfirmEmailInput struct {
	Token string `json:"token" validate:"required,max=2000"`
}

type ChangePasswordInput struct {
	Current  string `json:"current_password" validate:"required,max=72"`
	Password string `json:"password" validate:"required,min=8,max=72"`
	// Code is of the second login step. Only accounts that use it need one.
	Code string `json:"code" validate:"max=40"`
}

type PasswordInput struct {
	Password string `json:"password" validate:"required,max=72"`
	// Code is of the second login step. Only accounts that use it need one.
	Code string `json:"code" validate:"max=40"`
}

func (s *Accounts) store() *repository.Store { return s.Auth.Store }

func (s *Accounts) Get(ctx context.Context, id int64) (a Account, err error) {
	if a.User, err = s.store().UserByID(ctx, id); err != nil {
		return a, err
	}
	a.HasPassword = a.User.PasswordHash != ""
	if a.GoogleLinked, err = s.store().HasGoogle(ctx, id); err != nil {
		return a, err
	}
	if a.Billing, err = s.store().BillingProfile(ctx, id); err != nil {
		return a, err
	}
	a.Blockers, err = s.store().DeletionBlockers(ctx, id)
	return a, err
}

// confirm guards changes that could lock the owner out of the account. It takes
// the code last, because each one works only once.
func (s *Accounts) confirm(ctx context.Context, u domain.User, password, code string) error {
	if err := checkPassword(u, password); err != nil {
		return err
	}
	return s.TwoStep.Confirm(ctx, u, code)
}

func checkPassword(u domain.User, password string) error {
	if u.PasswordHash == "" {
		return domain.E(domain.KindConflict, "no_password", "choose a password first")
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		// Not a 401, which means that the session is over.
		return domain.E(domain.KindInvalid, "wrong_password", "the password is incorrect")
	}
	return nil
}

// SaveProfile publishes landing pages again when the number on them changed.
func (s *Accounts) SaveProfile(ctx context.Context, u domain.User, in ProfileInput) error {
	name := cleanName(in.Name)
	if len([]rune(name)) < 2 {
		return domain.E(domain.KindInvalid, "invalid_name", "the name is too short")
	}
	phone, ok := normalizePhone(in.Phone)
	if !ok {
		return domain.E(domain.KindInvalid, "invalid_phone", "phone must be an Indonesian mobile number")
	}
	if err := s.store().SaveProfile(ctx, u.ID, name, phone); err != nil {
		return err
	}
	if phone == u.Phone {
		return nil
	}
	sites, _, err := s.store().DeploymentRows(ctx, repository.DeploymentFilter{UserID: u.ID, Status: string(domain.StatusActive), Limit: maxPageSites})
	if err != nil {
		return err
	}
	for _, d := range sites {
		if d.TemplateType != domain.TemplatePage {
			continue
		}
		// The profile is saved, so a site that is busy must not fail the request.
		if err := s.Deployments.Provision(ctx, d.ID); err != nil {
			slog.Warn("a page keeps the old phone number", "deployment_id", d.ID, "error", err)
		}
	}
	return nil
}

func (s *Accounts) SaveAvatar(ctx context.Context, userID int64, image []byte) error {
	jpeg, err := avatar.Encode(image)
	if errors.Is(err, avatar.ErrTooLarge) {
		return domain.E(domain.KindInvalid, "avatar_too_large", "the photo has too many pixels")
	}
	if err != nil {
		return domain.E(domain.KindInvalid, "invalid_avatar", "send a JPEG or PNG image")
	}
	return s.store().InTx(ctx, func(tx *repository.Store) error { return tx.SaveAvatar(ctx, userID, rand.Text(), jpeg) })
}

func (s *Accounts) DeleteAvatar(ctx context.Context, userID int64) error {
	return s.store().InTx(ctx, func(tx *repository.Store) error { return tx.DeleteAvatar(ctx, userID) })
}

var taxIDPattern = regexp.MustCompile(`^(\d{15,16})?$`)

// oneLine drops line breaks and control characters.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

func (s *Accounts) SaveBilling(ctx context.Context, userID int64, in BillingInput) error {
	taxID := strings.NewReplacer(".", "", "-", "", " ", "").Replace(in.TaxID)
	if !taxIDPattern.MatchString(taxID) {
		return domain.E(domain.KindInvalid, "invalid_tax_id", "an NPWP or NIK has 15 or 16 digits")
	}
	return s.store().SaveBillingProfile(ctx, domain.BillingProfile{UserID: userID, Company: oneLine(in.Company), Address: oneLine(in.Address), TaxID: taxID})
}

func (s *Accounts) SaveEmailChoices(ctx context.Context, userID int64, in EmailChoicesInput) error {
	return s.store().SaveEmailChoices(ctx, userID, *in.Reminders, *in.Tickets)
}

// ChangePassword ends every session, so the caller has to open a new one.
func (s *Accounts) ChangePassword(ctx context.Context, u domain.User, in ChangePasswordInput) error {
	if err := s.confirm(ctx, u, in.Current, in.Code); err != nil {
		return err
	}
	hash, err := hashPassword(in.Password)
	if err != nil {
		return err
	}
	return s.store().InTx(ctx, func(tx *repository.Store) error {
		replaced, err := tx.ReplacePassword(ctx, u.ID, u.PasswordHash, hash)
		if err != nil {
			return err
		}
		if !replaced {
			return domain.E(domain.KindInvalid, "wrong_password", "the password was changed in the meantime")
		}
		return s.Mail.passwordChanged(ctx, tx, u, time.Now())
	})
}

func (s *Accounts) EndSessions(ctx context.Context, userID int64) error {
	return s.store().EndSessions(ctx, userID)
}

func errEmailTaken() error {
	return domain.E(domain.KindConflict, "email_taken", "email is already registered")
}

type emailChangeClaims struct {
	sessionClaims
	From string `json:"from"`
	To   string `json:"to"`
}

// RequestEmail sends a link to the new address. The account keeps the old one
// until the link is used.
func (s *Accounts) RequestEmail(ctx context.Context, u domain.User, in ChangeEmailInput) error {
	if !s.Mail.Enabled() {
		return domain.E(domain.KindUnavailable, "email_unavailable", "emails are not configured")
	}
	if err := s.confirm(ctx, u, in.Password, in.Code); err != nil {
		return err
	}
	to := normalizeEmail(in.Email)
	if to == u.Email {
		return domain.E(domain.KindInvalid, "same_email", "this is the current address")
	}
	if _, err := s.store().UserByEmail(ctx, to); err == nil {
		return errEmailTaken()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := time.Now()
	claims := emailChangeClaims{From: u.Email, To: to}
	claims.RegisteredClaims = jwt.RegisteredClaims{Issuer: emailChangeIssuer, Subject: strconv.FormatInt(u.ID, 10), ExpiresAt: jwt.NewNumericDate(now.Add(resetTTL))}
	claims.Password = passwordMark(u)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.Auth.Secret)
	if err != nil {
		return err
	}
	// One email per account and window, whatever the address, so that nobody
	// can use this to flood strangers.
	key := fmt.Sprintf("email-change:%d:%d", u.ID, now.UnixMilli()/emailChangePause.Milliseconds())
	return s.store().InTx(ctx, func(tx *repository.Store) error {
		used, err := tx.EmailKeyUsed(ctx, key)
		if err != nil {
			return err
		}
		if used {
			return domain.E(domain.KindConflict, "email_change_too_soon", "wait a minute before asking for another link")
		}
		return s.Mail.emailChange(ctx, tx, u, to, token, key)
	})
}

// emailChangePause is how often one account can be sent a confirmation link.
const emailChangePause = time.Minute

// ConfirmEmail switches to the new address and ends every session.
func (s *Accounts) ConfirmEmail(ctx context.Context, in ConfirmEmailInput) error {
	expired := domain.E(domain.KindUnauthorized, "email_link_invalid", "the link was used before or is too old")
	var claims emailChangeClaims
	_, err := jwt.ParseWithClaims(in.Token, &claims, func(*jwt.Token) (any, error) { return s.Auth.Secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(emailChangeIssuer), jwt.WithExpirationRequired())
	if err != nil {
		return expired
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return expired
	}
	err = s.store().InTx(ctx, func(tx *repository.Store) error {
		u, err := tx.LockUser(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return expired
		}
		if err != nil {
			return err
		}
		if !u.IsActive || claims.Password != passwordMark(u) {
			return expired
		}
		replaced, err := tx.ReplaceEmail(ctx, id, claims.From, claims.To)
		if err != nil {
			return err
		}
		if !replaced {
			return expired
		}
		return s.Mail.emailChanged(ctx, tx, u, claims.To, time.Now())
	})
	if repository.IsDuplicate(err) {
		return errEmailTaken()
	}
	return err
}

// emailVerifyTTL is how long the link to confirm the current address works.
const emailVerifyTTL = 24 * time.Hour

type emailVerifyClaims struct {
	jwt.RegisteredClaims
	Email string `json:"email"`
}

// RequestVerification sends a link that proves the client owns the address of
// the account.
func (s *Accounts) RequestVerification(ctx context.Context, u domain.User) error {
	if u.EmailVerifiedAt != nil {
		return domain.E(domain.KindConflict, "email_already_verified", "this address is confirmed already")
	}
	if !s.Mail.Enabled() {
		return domain.E(domain.KindUnavailable, "email_unavailable", "emails are not configured")
	}
	now := time.Now()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, emailVerifyClaims{jwt.RegisteredClaims{
		Issuer: emailVerifyIssuer, Subject: strconv.FormatInt(u.ID, 10), ExpiresAt: jwt.NewNumericDate(now.Add(emailVerifyTTL)),
	}, u.Email}).SignedString(s.Auth.Secret)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("email-verify:%d:%d", u.ID, now.UnixMilli()/emailChangePause.Milliseconds())
	return s.store().InTx(ctx, func(tx *repository.Store) error {
		used, err := tx.EmailKeyUsed(ctx, key)
		if err != nil {
			return err
		}
		if used {
			return domain.E(domain.KindConflict, "email_change_too_soon", "wait a minute before asking for another link")
		}
		return s.Mail.emailVerify(ctx, tx, u, token, key)
	})
}

// VerifyEmail works without a session, because the email may be opened on
// another device. Using the link again does no harm.
func (s *Accounts) VerifyEmail(ctx context.Context, in ConfirmEmailInput) error {
	expired := domain.E(domain.KindUnauthorized, "email_link_invalid", "the link is for another address or is too old")
	var claims emailVerifyClaims
	_, err := jwt.ParseWithClaims(in.Token, &claims, func(*jwt.Token) (any, error) { return s.Auth.Secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(emailVerifyIssuer), jwt.WithExpirationRequired())
	if err != nil {
		return expired
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return expired
	}
	u, err := s.store().UserByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!u.IsActive || u.Email != claims.Email) {
		return expired
	}
	if err != nil {
		return err
	}
	return s.store().MarkEmailVerified(ctx, id, claims.Email)
}

// ConnectGoogle links the Google account that the client just proved to own.
func (s *Accounts) ConnectGoogle(ctx context.Context, u domain.User, p GoogleProfile, in PasswordInput) error {
	if err := s.confirm(ctx, u, in.Password, in.Code); err != nil {
		return err
	}
	err := s.store().InTx(ctx, func(tx *repository.Store) error {
		if err := tx.LinkGoogle(ctx, u.ID, p.Subject); err != nil {
			return err
		}
		return tx.MarkEmailVerified(ctx, u.ID, p.Email)
	})
	if repository.IsDuplicate(err) {
		return domain.E(domain.KindConflict, "google_taken", "this Google account belongs to another account")
	}
	return err
}

// DisconnectGoogle needs a password, or nothing would be left to sign in with.
func (s *Accounts) DisconnectGoogle(ctx context.Context, u domain.User, in PasswordInput) error {
	if err := s.confirm(ctx, u, in.Password, in.Code); err != nil {
		return err
	}
	return s.store().UnlinkGoogle(ctx, u.ID)
}

// Delete erases a client who has no services and owes nothing.
func (s *Accounts) Delete(ctx context.Context, u domain.User, in PasswordInput) error {
	if err := s.confirm(ctx, u, in.Password, in.Code); err != nil {
		return err
	}
	err := s.store().InTx(ctx, func(tx *repository.Store) error {
		// New orders wait for this lock, because they refer to the user.
		current, err := tx.LockUser(ctx, u.ID)
		if err != nil {
			return err
		}
		if current.DeletedAt != nil {
			return domain.E(domain.KindUnauthorized, "unauthenticated", "sign in to continue")
		}
		blockers, err := tx.DeletionBlockers(ctx, u.ID)
		if err != nil {
			return err
		}
		if blockers.Any() {
			return domain.E(domain.KindConflict, "account_in_use", "the account has %d services and %d unpaid invoices", blockers.Services, blockers.UnpaidInvoices)
		}
		if err := tx.EraseUser(ctx, current); err != nil {
			return err
		}
		return s.Mail.accountDeleted(ctx, tx, current, time.Now())
	})
	if err != nil {
		return err
	}
	if err := s.Uploads.RemoveUnused(ctx, u.ID); err != nil {
		slog.Error("uploads of a deleted account are left for the sweep", "user_id", u.ID, "error", err)
	}
	if err := s.Photos.Sweep(ctx); err != nil {
		slog.Error("photos of a deleted account are left for the sweep", "user_id", u.ID, "error", err)
	}
	return nil
}
