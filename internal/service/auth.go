// Package service holds the business logic.
package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
	guesses   guesses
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
	// Language is that of the page. Empty means Indonesian.
	Language string `json:"language" validate:"omitempty,oneof=id en"`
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

func cleanName(name string) string { return strings.TrimSpace(name) }

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func hashPassword(password string) (string, error) {
	if len(password) > 72 {
		return "", domain.E(domain.KindInvalid, "invalid_password", "password must be at most 72 bytes")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	return string(hash), err
}

func (a *Auth) Register(ctx context.Context, in RegisterInput) (domain.User, error) {
	phone, ok := normalizePhone(in.Phone)
	if !ok {
		return domain.User{}, domain.E(domain.KindInvalid, "invalid_phone", "phone must be an Indonesian mobile number")
	}
	hash, err := hashPassword(in.Password)
	if err != nil {
		return domain.User{}, err
	}
	u := domain.User{Name: cleanName(in.Name), Email: normalizeEmail(in.Email), Phone: phone,
		PasswordHash: hash, Role: domain.RoleClient, Language: in.Language, IsActive: true}
	err = a.Store.CreateUser(ctx, &u)
	if repository.IsDuplicate(err) {
		return u, domain.E(domain.KindConflict, "email_taken", "email is already registered")
	}
	return u, err
}

// Login checks a password. address is where the request comes from.
func (a *Auth) Login(ctx context.Context, in LoginInput, address string) (domain.User, error) {
	email := normalizeEmail(in.Email)
	u, err := a.Store.UserByEmail(ctx, email)
	unknown := errors.Is(err, sql.ErrNoRows)
	if err != nil && !unknown {
		return u, err
	}
	attempt := guessKeys(email, u.PasswordHash, address)
	if !a.guesses.begin(attempt) {
		return domain.User{}, errLoginPaused
	}
	hash := []byte(u.PasswordHash)
	if unknown {
		hash = a.dummyHash
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(in.Password)) != nil || unknown {
		return domain.User{}, domain.E(domain.KindUnauthorized, "invalid_credentials", "email or password is incorrect")
	}
	a.guesses.correct(attempt)
	if !u.IsActive {
		return domain.User{}, domain.E(domain.KindForbidden, "account_disabled", "this account is deactivated")
	}
	return u, nil
}

// sessionClaims tie a session to the password it was opened with, and to
// the second step if the account has one. A new password, or a new setup or reset of the second
// step, ends every older session.
type sessionClaims struct {
	jwt.RegisteredClaims
	Password string `json:"pwd"`
	TwoStep  string `json:"two_step,omitempty"`
}

// passwordMark changes with the password, and when the user ends their sessions.
func passwordMark(u domain.User) string {
	mark := u.PasswordHash
	if u.SessionVersion > 0 {
		mark += ":" + strconv.Itoa(u.SessionVersion)
	}
	sum := sha256.Sum256([]byte(mark))
	return hex.EncodeToString(sum[:8])
}

// IssueToken opens the session of a client without a second step. For any other
// account TwoStep does, and Authenticate would refuse this one.
func (a *Auth) IssueToken(u domain.User) (string, error) {
	if u.Role != domain.RoleClient {
		return "", errors.New("staff needs the second login step")
	}
	return a.issueToken(u, "")
}

// RenewSession replaces the session of someone who is signed in, after a change
// that ended all sessions. Never call it for a request without a session.
func (a *Auth) RenewSession(ctx context.Context, u domain.User) (string, error) {
	mark, err := a.twoStepMark(ctx, u)
	if err != nil {
		return "", err
	}
	return a.issueToken(u, mark)
}

// twoStepMark is empty when the account has no second step.
func (a *Auth) twoStepMark(ctx context.Context, u domain.User) (string, error) {
	step, err := a.Store.TwoStep(ctx, u.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return twoStepMark(step), err
}

func (a *Auth) issueToken(u domain.User, twoStep string) (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodHS256, sessionClaims{jwt.RegisteredClaims{
		Issuer: jwtIssuer, Subject: strconv.FormatInt(u.ID, 10),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(a.TTL)),
	}, passwordMark(u), twoStep}).SignedString(a.Secret)
}

// Authenticate loads the user on every call, so role, permission and password
// changes apply at once.
func (a *Auth) Authenticate(ctx context.Context, token string) (domain.User, error) {
	denied := domain.E(domain.KindUnauthorized, "unauthenticated", "sign in to continue")
	var claims sessionClaims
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
	if err != nil {
		return u, err
	}
	if !u.IsActive || claims.Password != passwordMark(u) {
		return domain.User{}, denied
	}
	mark, err := a.twoStepMark(ctx, u)
	if err != nil {
		return domain.User{}, err
	}
	if claims.TwoStep != mark || mark == "" && u.Role != domain.RoleClient {
		return domain.User{}, denied
	}
	return u, nil
}

// orNotFound turns a missing row into a 404.
func orNotFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound(what)
	}
	return err
}
