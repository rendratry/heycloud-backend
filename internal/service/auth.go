// Package service holds the business logic.
package service

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	bcryptCost = 12
	jwtIssuer  = "heycloud"
)

type Auth struct {
	Store  *repository.Store
	Secret []byte
	TTL    time.Duration
	// dummyHash keeps login timing the same for unknown emails.
	dummyHash []byte
}

func NewAuth(store *repository.Store, secret []byte, ttl time.Duration) (*Auth, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte("not a real password"), bcryptCost)
	return &Auth{Store: store, Secret: secret, TTL: ttl, dummyHash: dummy}, err
}

type RegisterInput struct {
	Name     string `json:"name" validate:"required,min=2,max=120"`
	Email    string `json:"email" validate:"required,email,max=190"`
	Phone    string `json:"phone" validate:"required,max=20"`
	Password string `json:"password" validate:"required,min=8,max=72"`
}

type LoginInput struct {
	Email    string `json:"email" validate:"required,email,max=190"`
	Password string `json:"password" validate:"required,max=72"`
}

var phonePattern = regexp.MustCompile(`^628\d{7,12}$`)

// normalizePhone turns 0812..., +62812... and 62812... into 62812....
func normalizePhone(raw string) (string, bool) {
	p := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", "+", "").Replace(raw)
	if strings.HasPrefix(p, "0") {
		p = "62" + p[1:]
	}
	return p, phonePattern.MatchString(p)
}

func (a *Auth) Register(ctx context.Context, in RegisterInput) (domain.User, error) {
	phone, ok := normalizePhone(in.Phone)
	if !ok {
		return domain.User{}, domain.E(domain.KindInvalid, "invalid_phone", "phone must be an Indonesian mobile number")
	}
	if len(in.Password) > 72 {
		return domain.User{}, domain.E(domain.KindInvalid, "invalid_password", "password must be at most 72 bytes")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcryptCost)
	if err != nil {
		return domain.User{}, err
	}
	u := domain.User{Name: strings.TrimSpace(in.Name), Email: strings.ToLower(strings.TrimSpace(in.Email)), Phone: phone,
		PasswordHash: string(hash), Role: domain.RoleClient}
	err = a.Store.CreateUser(ctx, &u)
	if repository.IsDuplicate(err) {
		return u, domain.E(domain.KindConflict, "email_taken", "email is already registered")
	}
	return u, err
}

func (a *Auth) Login(ctx context.Context, in LoginInput) (domain.User, error) {
	u, err := a.Store.UserByEmail(ctx, strings.ToLower(strings.TrimSpace(in.Email)))
	unknown := errors.Is(err, sql.ErrNoRows)
	if err != nil && !unknown {
		return u, err
	}
	hash := []byte(u.PasswordHash)
	if unknown {
		hash = a.dummyHash
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(in.Password)) != nil || unknown {
		return domain.User{}, domain.E(domain.KindUnauthorized, "invalid_credentials", "email or password is incorrect")
	}
	return u, nil
}

func (a *Auth) IssueToken(u domain.User) (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Issuer: jwtIssuer, Subject: strconv.FormatInt(u.ID, 10),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(a.TTL)),
	}).SignedString(a.Secret)
}

// Authenticate loads the user on every call, so role changes apply at once.
func (a *Auth) Authenticate(ctx context.Context, token string) (domain.User, error) {
	denied := domain.E(domain.KindUnauthorized, "unauthenticated", "sign in to continue")
	var claims jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return a.Secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(jwtIssuer), jwt.WithExpirationRequired())
	if err != nil {
		return domain.User{}, denied
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return domain.User{}, denied
	}
	u, err := a.Store.UserByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return u, denied
	}
	return u, err
}

// orNotFound turns a missing row into a 404.
func orNotFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound(what)
	}
	return err
}
