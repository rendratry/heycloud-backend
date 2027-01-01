package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	resetIssuer = "heycloud-password-reset"
	resetTTL    = time.Hour
	// resetPause is how often one account can be sent a reset link.
	resetPause       = 5 * time.Minute
	minStaffPassword = 12
)

// Passwords lets people who forgot their password choose a new one through a
// link in an email.
type Passwords struct {
	Auth *Auth
	Mail *Mail
}

type ForgotPasswordInput struct {
	Email string `json:"email" validate:"required,email,max=190"`
}

type ResetPasswordInput struct {
	Token    string `json:"token" validate:"required,max=1000"`
	Password string `json:"password" validate:"required,min=8,max=72"`
}

// SendReset does not tell whether the account exists. An account that was opened
// with Google gets a link too, and can use a password afterwards.
func (p *Passwords) SendReset(ctx context.Context, in ForgotPasswordInput) error {
	if !p.Mail.Enabled() {
		return domain.E(domain.KindUnavailable, "email_unavailable", "emails are not configured")
	}
	u, err := p.Auth.Store.UserByEmail(ctx, normalizeEmail(in.Email))
	if errors.Is(err, sql.ErrNoRows) || err == nil && !u.IsActive {
		return nil
	}
	if err != nil {
		return err
	}
	now := time.Now()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, sessionClaims{jwt.RegisteredClaims{
		Issuer: resetIssuer, Subject: strconv.FormatInt(u.ID, 10), ExpiresAt: jwt.NewNumericDate(now.Add(resetTTL)),
	}, passwordMark(u), ""}).SignedString(p.Auth.Secret)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("password-reset:%d:%s:%d", u.ID, passwordMark(u), now.UnixMilli()/resetPause.Milliseconds())
	return p.Mail.passwordReset(ctx, p.Auth.Store, u, token, key)
}

// Reset sets a new password, which ends every open session. The link works
// once, because it is tied to the password it replaces. It opens no session, so
// the second step is still needed.
func (p *Passwords) Reset(ctx context.Context, in ResetPasswordInput) error {
	expired := domain.E(domain.KindUnauthorized, "reset_link_invalid", "the link was used before or is too old")
	var claims sessionClaims
	_, err := jwt.ParseWithClaims(in.Token, &claims, func(*jwt.Token) (any, error) { return p.Auth.Secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(resetIssuer), jwt.WithExpirationRequired())
	if err != nil {
		return expired
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return expired
	}
	u, err := p.Auth.Store.UserByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return expired
	}
	if err != nil {
		return err
	}
	if !u.IsActive || claims.Password != passwordMark(u) {
		return expired
	}
	if u.Role != domain.RoleClient && len(in.Password) < minStaffPassword {
		return domain.E(domain.KindInvalid, "staff_password_too_short", "staff passwords need at least %d characters", minStaffPassword)
	}
	hash, err := hashPassword(in.Password)
	if err != nil {
		return err
	}
	return p.Auth.Store.InTx(ctx, func(tx *repository.Store) error {
		replaced, err := tx.ReplacePassword(ctx, u.ID, u.PasswordHash, hash)
		if err != nil {
			return err
		}
		if !replaced {
			return expired
		}
		// The link came to this address.
		if err := tx.MarkEmailVerified(ctx, u.ID, u.Email); err != nil {
			return err
		}
		return p.Mail.passwordChanged(ctx, tx, u, time.Now())
	})
}
