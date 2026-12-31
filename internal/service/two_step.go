package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/totp"
)

const (
	// TwoStepTTL is how long staff may take between the password and the code.
	TwoStepTTL = 10 * time.Minute

	twoStepIssuer = "heycloud-two-step"
	unlockIssuer  = "heycloud-two-step-unlock"
	unlockTTL     = 24 * time.Hour
	// unlockPause is how often one account can be sent an unlock link.
	unlockPause = 5 * time.Minute
	twoStepApp  = "Hey Cloud"

	recoveryCodes      = 10
	recoveryCodeLength = 16

	// After maxWrongCodes in a row, codes are refused for twoStepPause.
	maxWrongCodes = 5
	twoStepPause  = 15 * time.Minute
)

// TwoStep is the second login step: a code from an authenticator app, or a
// recovery code when the phone is gone. Superadmins and admins must use it,
// clients may. It cannot be skipped, however the login began, because
// Auth.Authenticate refuses sessions without it.
type TwoStep struct {
	Auth   *Auth
	Cipher *crypto.Cipher
	Mail   *Mail
}

// Stage tells what follows the password or Google.
type Stage string

const (
	StageNone   Stage = ""
	StageVerify Stage = "verify"
	StageSetup  Stage = "setup"
)

type CodeInput struct {
	Code string `json:"code" validate:"required,max=40"`
}

type TwoStepSetup struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
}

type TwoStepStatus struct {
	// EnabledAt is nil while the account has no second step.
	EnabledAt         *int64 `json:"enabled_at"`
	RecoveryCodesLeft int    `json:"recovery_codes_left"`
	// NeedsPassword tells whether Start asks for one. Accounts that were opened
	// with Google may not have any.
	NeedsPassword bool `json:"needs_password"`
}

type TwoStepStartInput struct {
	Password string `json:"password" validate:"max=72"`
}

type UnlockInput struct {
	Token string `json:"token" validate:"required,max=1000"`
}

// twoStepClaims prove a correct password or Google login. They are not a session.
type twoStepClaims struct {
	sessionClaims // TwoStep is the login that a setup replaces, if any
	// Secret is the encrypted key to set up. Every setup gets a new one, so that
	// nobody who started one earlier knows the key that ends up in use.
	Secret string `json:"key,omitempty"`
}

var (
	errStepExpired = domain.E(domain.KindUnauthorized, "two_step_expired", "sign in again")
	errWrongCode   = domain.E(domain.KindInvalid, "two_step_code_invalid", "the code is wrong or was used before")
	errCodeNeeded  = domain.E(domain.KindForbidden, "two_step_code_required", "enter a code of the second login step")
	errUnlockLink  = domain.E(domain.KindUnauthorized, "unlock_link_invalid", "the link was used before or is too old")
	errStepLocked  = domain.E(domain.KindForbidden, "two_step_locked", "too many wrong codes, try again in 15 minutes")
)

// twoStepMark names one setup of the second step. The ciphertext is unique
// because of its random nonce.
func twoStepMark(t domain.TwoStepLogin) string {
	sum := sha256.Sum256([]byte(t.EncryptedSecret))
	return hex.EncodeToString(sum[:8])
}

// Begin follows a correct password or Google login and returns the token for the
// second step. With StageNone there is no token and the session can start.
func (s *TwoStep) Begin(ctx context.Context, u domain.User) (string, Stage, error) {
	_, err := s.Auth.Store.TwoStep(ctx, u.ID)
	if errors.Is(err, sql.ErrNoRows) {
		if u.Role == domain.RoleClient {
			return "", StageNone, nil
		}
		token, err := s.setupToken(u, "")
		return token, StageSetup, err
	}
	if err != nil {
		return "", "", err
	}
	token, err := s.sign(u, "", "")
	return token, StageVerify, err
}

// Start lets a signed-in client set up the second step. It asks for the password,
// so that an open browser is not enough to lock the owner out.
func (s *TwoStep) Start(ctx context.Context, u domain.User, in TwoStepStartInput) (string, error) {
	mark, err := s.Auth.twoStepMark(ctx, u)
	if err != nil {
		return "", err
	}
	if mark != "" {
		return "", domain.E(domain.KindConflict, "two_step_enabled", "two-step login is already on")
	}
	if u.PasswordHash != "" && bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(in.Password)) != nil {
		return "", domain.E(domain.KindInvalid, "wrong_password", "the password is incorrect")
	}
	return s.setupToken(u, "")
}

func (s *TwoStep) setupToken(u domain.User, replaces string) (string, error) {
	key, err := s.Cipher.Encrypt(totp.NewSecret())
	if err != nil {
		return "", err
	}
	return s.sign(u, replaces, key)
}

func (s *TwoStep) sign(u domain.User, replaces, key string) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, twoStepClaims{sessionClaims{jwt.RegisteredClaims{
		Issuer: twoStepIssuer, Subject: strconv.FormatInt(u.ID, 10), ExpiresAt: jwt.NewNumericDate(time.Now().Add(TwoStepTTL)),
	}, passwordMark(u), replaces}, key}).SignedString(s.Auth.Secret)
}

func (s *TwoStep) open(ctx context.Context, token string) (domain.User, twoStepClaims, error) {
	var claims twoStepClaims
	_, err := jwt.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return s.Auth.Secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(twoStepIssuer), jwt.WithExpirationRequired())
	if err != nil {
		return domain.User{}, claims, errStepExpired
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return domain.User{}, claims, errStepExpired
	}
	u, err := s.Auth.Store.UserByID(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return u, claims, err
	}
	if err != nil || !u.IsActive || claims.Password != passwordMark(u) {
		return domain.User{}, claims, errStepExpired
	}
	return u, claims, nil
}

func (s *TwoStep) openSetup(ctx context.Context, token string) (u domain.User, claims twoStepClaims, secret string, err error) {
	if u, claims, err = s.open(ctx, token); err != nil {
		return u, claims, "", err
	}
	if claims.Secret == "" {
		return u, claims, "", errStepExpired
	}
	secret, err = s.Cipher.Decrypt(claims.Secret)
	return u, claims, secret, err
}

// Setup returns the key to add to the authenticator app.
func (s *TwoStep) Setup(ctx context.Context, token string) (TwoStepSetup, error) {
	u, _, secret, err := s.openSetup(ctx, token)
	if err != nil {
		return TwoStepSetup{}, err
	}
	return TwoStepSetup{Secret: secret, URI: totp.URI(twoStepApp, u.Email, secret)}, nil
}

// Enable finishes a setup once a code proves that the app has the key. It
// returns the recovery codes, which cannot be read again, and a session.
func (s *TwoStep) Enable(ctx context.Context, token string, in CodeInput) (u domain.User, codes []string, session string, err error) {
	u, claims, secret, err := s.openSetup(ctx, token)
	if err != nil {
		return u, nil, "", err
	}
	period, ok, err := totp.Match(secret, normalizeCode(in.Code), time.Now(), 0)
	if err != nil {
		return u, nil, "", err
	}
	if !ok {
		return u, nil, "", errWrongCode
	}
	codes, encrypted, err := s.newRecoveryCodes()
	if err != nil {
		return u, nil, "", err
	}
	row := domain.TwoStepLogin{UserID: u.ID, EncryptedSecret: claims.Secret, EncryptedRecoveryCodes: encrypted, LastPeriod: period}
	err = s.Auth.Store.InTx(ctx, func(tx *repository.Store) error {
		current, err := tx.LockTwoStep(ctx, u.ID)
		replaces := ""
		if err == nil {
			replaces = twoStepMark(current)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if replaces != claims.TwoStep {
			return errStepExpired
		}
		if _, err := tx.DeleteTwoStep(ctx, u.ID); err != nil {
			return err
		}
		if err := tx.CreateTwoStep(ctx, &row); err != nil {
			return err
		}
		return s.Mail.twoStepEnabled(ctx, tx, u, time.Now())
	})
	if repository.IsDuplicate(err) {
		err = errStepExpired
	}
	if err != nil {
		return u, nil, "", err
	}
	session, err = s.Auth.issueToken(u, twoStepMark(row))
	return u, codes, session, err
}

// Verify completes a login and returns the session.
func (s *TwoStep) Verify(ctx context.Context, token string, in CodeInput) (u domain.User, session string, err error) {
	if u, _, err = s.open(ctx, token); err != nil {
		return u, "", err
	}
	row, err := s.check(ctx, u, in.Code, nil)
	if err != nil {
		return u, "", err
	}
	session, err = s.Auth.issueToken(u, twoStepMark(row))
	return u, session, err
}

// Confirm guards a sensitive change by someone who is signed in. Accounts
// without a second step pass.
func (s *TwoStep) Confirm(ctx context.Context, u domain.User, code string) error {
	mark, err := s.Auth.twoStepMark(ctx, u)
	if err != nil || mark == "" {
		return err
	}
	if code == "" {
		return errCodeNeeded
	}
	_, err = s.check(ctx, u, code, nil)
	return err
}

// check accepts a code once. then runs in the same transaction and may change
// the row before it is saved.
func (s *TwoStep) check(ctx context.Context, u domain.User, code string, then func(*repository.Store, *domain.TwoStepLogin) error) (row domain.TwoStepLogin, err error) {
	// Refusals are saved, so they must not roll the transaction back.
	var refused error
	err = s.Auth.Store.InTx(ctx, func(tx *repository.Store) error {
		var err error
		row, err = tx.LockTwoStep(ctx, u.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return errStepExpired
		}
		if err != nil {
			return err
		}
		now := time.Now()
		if row.LockedUntil > now.UnixMilli() {
			refused = errStepLocked
			return nil
		}
		ok, err := s.use(&row, normalizeCode(code), now)
		if err != nil {
			return err
		}
		if !ok {
			refused = errWrongCode
			if row.FailedAttempts++; row.FailedAttempts >= maxWrongCodes {
				refused = errStepLocked
				row.FailedAttempts, row.LockedUntil = 0, now.Add(twoStepPause).UnixMilli()
				if err := s.Mail.twoStepLocked(ctx, tx, u, now); err != nil {
					return err
				}
			}
			return tx.UpdateTwoStep(ctx, row)
		}
		row.FailedAttempts = 0
		if then != nil {
			if err := then(tx, &row); err != nil {
				return err
			}
		}
		return tx.UpdateTwoStep(ctx, row)
	})
	if err == nil {
		err = refused
	}
	return row, err
}

// use marks a correct code as used.
func (s *TwoStep) use(row *domain.TwoStepLogin, code string, now time.Time) (bool, error) {
	if len(code) != recoveryCodeLength {
		secret, err := s.Cipher.Decrypt(row.EncryptedSecret)
		if err != nil {
			return false, err
		}
		period, ok, err := totp.Match(secret, code, now, row.LastPeriod)
		if ok {
			row.LastPeriod = period
		}
		return ok, err
	}
	left, err := s.recoveryCodes(*row)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(left, func(c string) bool { return subtle.ConstantTimeCompare([]byte(c), []byte(code)) == 1 })
	if i < 0 {
		return false, nil
	}
	row.EncryptedRecoveryCodes, err = s.encryptCodes(slices.Delete(left, i, i+1))
	return true, err
}

// Status is for the account page.
func (s *TwoStep) Status(ctx context.Context, u domain.User) (TwoStepStatus, error) {
	row, err := s.Auth.Store.TwoStep(ctx, u.ID)
	status := TwoStepStatus{NeedsPassword: u.PasswordHash != ""}
	if errors.Is(err, sql.ErrNoRows) {
		return status, nil
	}
	if err != nil {
		return status, err
	}
	left, err := s.recoveryCodes(row)
	status.EnabledAt, status.RecoveryCodesLeft = &row.CreatedAt, len(left)
	return status, err
}

// RenewCodes replaces the recovery codes.
func (s *TwoStep) RenewCodes(ctx context.Context, u domain.User, in CodeInput) ([]string, error) {
	codes, encrypted, err := s.newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	_, err = s.check(ctx, u, in.Code, func(_ *repository.Store, row *domain.TwoStepLogin) error {
		row.EncryptedRecoveryCodes = encrypted
		return nil
	})
	return codes, err
}

// Replace starts the setup of another phone. The current one keeps working
// until Enable finishes the setup.
func (s *TwoStep) Replace(ctx context.Context, u domain.User, in CodeInput) (string, error) {
	row, err := s.check(ctx, u, in.Code, nil)
	if err != nil {
		return "", err
	}
	return s.setupToken(u, twoStepMark(row))
}

// Disable lets a client go back to the password alone. It ends all sessions, so
// it returns a new one for this browser.
func (s *TwoStep) Disable(ctx context.Context, u domain.User, in CodeInput) (string, error) {
	if u.Role != domain.RoleClient {
		return "", domain.E(domain.KindForbidden, "two_step_mandatory", "staff cannot turn two-step login off")
	}
	_, err := s.check(ctx, u, in.Code, func(tx *repository.Store, _ *domain.TwoStepLogin) error { return s.remove(ctx, tx, u) })
	if err != nil {
		return "", err
	}
	return s.Auth.RenewSession(ctx, u)
}

// SendUnlock helps a client who lost the phone and the recovery codes. Staff only
// has the link sent to the account's own address, and cannot open the account:
// using the link still takes the mailbox, and signing in the password.
func (s *TwoStep) SendUnlock(ctx context.Context, userID int64) error {
	if !s.Mail.Enabled() {
		return domain.E(domain.KindUnavailable, "email_unavailable", "emails are not configured")
	}
	u, err := s.Auth.Store.UserByID(ctx, userID)
	if err == nil && u.Role != domain.RoleClient {
		return domain.NotFound("customer")
	}
	if err != nil {
		return orNotFound(err, "customer")
	}
	mark, err := s.Auth.twoStepMark(ctx, u)
	if err != nil {
		return err
	}
	if mark == "" {
		return domain.E(domain.KindConflict, "two_step_off", "this customer has no two-step login")
	}
	now := time.Now()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, sessionClaims{jwt.RegisteredClaims{
		Issuer: unlockIssuer, Subject: strconv.FormatInt(u.ID, 10), ExpiresAt: jwt.NewNumericDate(now.Add(unlockTTL)),
	}, "", mark}).SignedString(s.Auth.Secret)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("two-step-unlock:%d:%s:%d", u.ID, mark, now.UnixMilli()/unlockPause.Milliseconds())
	return s.Mail.twoStepUnlock(ctx, s.Auth.Store, u, token, key)
}

// Unlock turns the second step off with the link of SendUnlock. The link works
// once, because it is tied to the setup it removes.
func (s *TwoStep) Unlock(ctx context.Context, in UnlockInput) error {
	var claims sessionClaims
	_, err := jwt.ParseWithClaims(in.Token, &claims, func(*jwt.Token) (any, error) { return s.Auth.Secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(unlockIssuer), jwt.WithExpirationRequired())
	if err != nil {
		return errUnlockLink
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return errUnlockLink
	}
	return s.Auth.Store.InTx(ctx, func(tx *repository.Store) error {
		row, err := tx.LockTwoStep(ctx, id)
		if errors.Is(err, sql.ErrNoRows) || err == nil && twoStepMark(row) != claims.TwoStep {
			return errUnlockLink
		}
		if err != nil {
			return err
		}
		u, err := tx.UserByID(ctx, id)
		if err != nil {
			return err
		}
		if u.Role != domain.RoleClient {
			return errUnlockLink
		}
		return s.remove(ctx, tx, u)
	})
}

// Reset removes the second step of someone who lost the phone and the recovery
// codes. It ends their sessions. Staff sets the step up again at the next login.
func (s *TwoStep) Reset(ctx context.Context, u domain.User) error {
	return s.Auth.Store.InTx(ctx, func(tx *repository.Store) error { return s.remove(ctx, tx, u) })
}

func (s *TwoStep) remove(ctx context.Context, tx *repository.Store, u domain.User) error {
	removed, err := tx.DeleteTwoStep(ctx, u.ID)
	if err != nil || !removed {
		return err
	}
	return s.Mail.twoStepRemoved(ctx, tx, u, time.Now())
}

// ResetByEmail serves the command line, where the server's owner recovers any
// account, their own above all.
func (s *TwoStep) ResetByEmail(ctx context.Context, email string) error {
	u, err := s.Auth.Store.UserByEmail(ctx, normalizeEmail(email))
	if err != nil {
		return orNotFound(err, "account")
	}
	return s.Reset(ctx, u)
}

// normalizeCode drops the spaces and hyphens that make codes readable.
func normalizeCode(code string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(code))
}

// newRecoveryCodes returns the codes in groups of four, and what to store.
func (s *TwoStep) newRecoveryCodes() (shown []string, encrypted string, err error) {
	codes := make([]string, recoveryCodes)
	for i := range codes {
		c := rand.Text()[:recoveryCodeLength]
		codes[i] = c
		shown = append(shown, c[:4]+"-"+c[4:8]+"-"+c[8:12]+"-"+c[12:])
	}
	encrypted, err = s.encryptCodes(codes)
	return shown, encrypted, err
}

func (s *TwoStep) encryptCodes(codes []string) (string, error) {
	raw, err := json.Marshal(codes)
	if err != nil {
		return "", err
	}
	return s.Cipher.Encrypt(string(raw))
}

func (s *TwoStep) recoveryCodes(row domain.TwoStepLogin) (codes []string, err error) {
	raw, err := s.Cipher.Decrypt(row.EncryptedRecoveryCodes)
	if err != nil {
		return nil, err
	}
	return codes, json.Unmarshal([]byte(raw), &codes)
}
