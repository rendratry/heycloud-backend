package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	// GoogleStepTTL is how long a client may take for each step.
	GoogleStepTTL = 10 * time.Minute

	googleFlowIssuer    = "heycloud-google-flow"
	googleProfileIssuer = "heycloud-google-profile"
)

// Google signs clients in with OpenID Connect (authorization code with PKCE).
// Staff accounts are refused: they keep their password.
type Google struct {
	Auth         *Auth
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AuthURL      string
	TokenURL     string
	HTTP         *http.Client
}

func NewGoogle(auth *Auth, clientID, clientSecret, redirectURL string) *Google {
	return &Google{Auth: auth, ClientID: clientID, ClientSecret: clientSecret, RedirectURL: redirectURL,
		AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL: "https://oauth2.googleapis.com/token",
		HTTP:     &http.Client{Timeout: 10 * time.Second}}
}

// googleFlow is what the browser keeps while the client is at Google.
type googleFlow struct {
	jwt.RegisteredClaims
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Next     string `json:"next"`
	// Connect is set when a signed-in client adds Google to their account.
	Connect bool `json:"connect,omitempty"`
}

// GoogleProfile is a Google account that proved its identity but has no Hey
// Cloud account linked yet. The Google ID is the token's subject.
type GoogleProfile struct {
	jwt.RegisteredClaims
	Email string `json:"email"`
	Name  string `json:"name"`
}

type GoogleRegisterInput struct {
	Name  string `json:"name" validate:"required,min=2,max=120"`
	Phone string `json:"phone" validate:"required,max=20"`
	// Language is that of the page. Empty means Indonesian.
	Language string `json:"language" validate:"omitempty,oneof=id en"`
}

func stepClaims(issuer, subject string) jwt.RegisteredClaims {
	return jwt.RegisteredClaims{Issuer: issuer, Subject: subject, ExpiresAt: jwt.NewNumericDate(time.Now().Add(GoogleStepTTL))}
}

func (g *Google) sign(claims jwt.Claims) (string, error) {
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(g.Auth.Secret)
}

// open reads a token made by sign. The issuer keeps the kinds of token apart.
func (g *Google) open(token, issuer string, claims jwt.Claims) error {
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return g.Auth.Secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(issuer), jwt.WithExpirationRequired())
	return err
}

// Begin returns the Google address to visit and the flow token to keep.
func (g *Google) Begin(next string, connect bool) (address, flow string, err error) {
	if len(next) > 1000 {
		next = ""
	}
	f := googleFlow{RegisteredClaims: stepClaims(googleFlowIssuer, ""), State: rand.Text(), Nonce: rand.Text(),
		Verifier: rand.Text() + rand.Text(), Next: next, Connect: connect}
	challenge := sha256.Sum256([]byte(f.Verifier))
	query := url.Values{
		"client_id": {g.ClientID}, "redirect_uri": {g.RedirectURL}, "response_type": {"code"},
		"scope": {"openid email profile"}, "state": {f.State}, "nonce": {f.Nonce}, "prompt": {"select_account"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	flow, err = g.sign(f)
	return g.AuthURL + "?" + query.Encode(), flow, err
}

// Next is the page the client wanted before going to Google, and whether they
// went there to connect their account.
func (g *Google) Next(flow string) (next string, connect bool) {
	var f googleFlow
	if g.open(flow, googleFlowIssuer, &f) != nil {
		return "", false
	}
	return f.Next, f.Connect
}

// Finish trades the code from the callback for the client's Google profile.
func (g *Google) Finish(ctx context.Context, flow, state, code string) (GoogleProfile, error) {
	var f googleFlow
	if err := g.open(flow, googleFlowIssuer, &f); err != nil {
		return GoogleProfile{}, fmt.Errorf("google flow: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(state), []byte(f.State)) != 1 {
		return GoogleProfile{}, errors.New("google flow: state does not match")
	}
	raw, err := g.exchange(ctx, code, f.Verifier)
	if err != nil {
		return GoogleProfile{}, err
	}
	return g.readIDToken(raw, f.Nonce)
}

func (g *Google) exchange(ctx context.Context, code, verifier string) (string, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
		"client_id": {g.ClientID}, "client_secret": {g.ClientSecret}, "redirect_uri": {g.RedirectURL}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := g.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("google token: %w", err)
	}
	defer res.Body.Close()
	var body struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body); err != nil {
		return "", fmt.Errorf("google token: status %d: %w", res.StatusCode, err)
	}
	if res.StatusCode != http.StatusOK || body.IDToken == "" {
		return "", fmt.Errorf("google token: status %d: %s", res.StatusCode, body.Error)
	}
	return body.IDToken, nil
}

// readIDToken checks the claims only. The signature needs no check because the
// token came straight from Google over TLS (OpenID Connect Core 3.1.3.7).
func (g *Google) readIDToken(raw, nonce string) (GoogleProfile, error) {
	var claims struct {
		jwt.RegisteredClaims
		Nonce         string `json:"nonce"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
	}
	if _, _, err := jwt.NewParser().ParseUnverified(raw, &claims); err != nil {
		return GoogleProfile{}, fmt.Errorf("google id token: %w", err)
	}
	valid := jwt.NewValidator(jwt.WithAudience(g.ClientID), jwt.WithExpirationRequired(), jwt.WithLeeway(time.Minute))
	if err := valid.Validate(claims); err != nil {
		return GoogleProfile{}, fmt.Errorf("google id token: %w", err)
	}
	email := normalizeEmail(claims.Email)
	switch {
	case claims.Issuer != "https://accounts.google.com" && claims.Issuer != "accounts.google.com":
		return GoogleProfile{}, errors.New("google id token: wrong issuer")
	case claims.Nonce != nonce:
		return GoogleProfile{}, errors.New("google id token: nonce does not match")
	case claims.Subject == "" || email == "" || len(email) > 190 || !claims.EmailVerified:
		return GoogleProfile{}, errors.New("google id token: no verified email")
	}
	return GoogleProfile{RegisteredClaims: stepClaims(googleProfileIssuer, claims.Subject), Email: email, Name: cleanName(claims.Name)}, nil
}

func (g *Google) SignProfile(p GoogleProfile) (string, error) { return g.sign(p) }

func (g *Google) OpenProfile(token string) (GoogleProfile, error) {
	var p GoogleProfile
	if err := g.open(token, googleProfileIssuer, &p); err != nil {
		return GoogleProfile{}, domain.E(domain.KindUnauthorized, "google_expired", "sign in with Google again")
	}
	return p, nil
}

type GoogleOutcome string

const (
	GoogleSignedIn GoogleOutcome = "signed_in"
	// GoogleNew needs a phone number before the account is created.
	GoogleNew GoogleOutcome = "new"
	// GoogleLink needs the account's password once. Registration does not
	// verify emails, so whoever set that password may not own the address.
	GoogleLink  GoogleOutcome = "link"
	GoogleStaff GoogleOutcome = "staff"
	// GoogleTwoStep still needs the code of the second step.
	GoogleTwoStep  GoogleOutcome = "two_step"
	GoogleDisabled GoogleOutcome = "disabled"
	GoogleFailed   GoogleOutcome = "failed"
)

// Resolve decides what a Google profile may do. The user is only set for
// GoogleSignedIn.
func (g *Google) Resolve(ctx context.Context, p GoogleProfile) (domain.User, GoogleOutcome, error) {
	linked := true
	u, err := g.Auth.Store.UserByGoogle(ctx, p.Subject)
	if errors.Is(err, sql.ErrNoRows) {
		linked = false
		u, err = g.Auth.Store.UserByEmail(ctx, p.Email)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.User{}, GoogleNew, nil
	case err != nil:
		return domain.User{}, GoogleFailed, err
	case u.Role != domain.RoleClient:
		return domain.User{}, GoogleStaff, nil
	case !u.IsActive:
		return domain.User{}, GoogleDisabled, nil
	case linked:
		return u, GoogleSignedIn, nil
	case u.PasswordHash == "":
		// Another Google account opened this one and there is no password to
		// prove ownership with.
		return domain.User{}, GoogleFailed, errors.New("google: email belongs to an account of another Google ID")
	}
	return domain.User{}, GoogleLink, nil
}

// Register creates a client without a password.
func (g *Google) Register(ctx context.Context, p GoogleProfile, in GoogleRegisterInput) (domain.User, error) {
	phone, ok := normalizePhone(in.Phone)
	if !ok {
		return domain.User{}, domain.E(domain.KindInvalid, "invalid_phone", "phone must be an Indonesian mobile number")
	}
	now := repository.Now()
	u := domain.User{Name: cleanName(in.Name), Email: p.Email, EmailVerifiedAt: &now, Phone: phone, Role: domain.RoleClient, Language: in.Language, IsActive: true}
	err := g.Auth.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := tx.CreateUser(ctx, &u); err != nil {
			return err
		}
		return tx.LinkGoogle(ctx, u.ID, p.Subject)
	})
	if repository.IsDuplicate(err) {
		return domain.User{}, domain.E(domain.KindConflict, "email_taken", "email is already registered")
	}
	return u, err
}

// Link connects a profile to a client who just signed in with a password. It
// does nothing when the profile is not theirs.
func (g *Google) Link(ctx context.Context, u domain.User, p GoogleProfile) error {
	if u.Role != domain.RoleClient || u.Email != p.Email {
		return nil
	}
	err := g.Auth.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := tx.LinkGoogle(ctx, u.ID, p.Subject); err != nil {
			return err
		}
		return tx.MarkEmailVerified(ctx, u.ID, p.Email)
	})
	if repository.IsDuplicate(err) {
		return nil
	}
	return err
}
