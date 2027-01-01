// Package github talks to GitHub as a GitHub App: it signs clients in, lists
// their repositories and makes short-lived tokens that read one repository.
package github

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	apiVersion = "2022-11-28"
	perPage    = 100
	// maxPages keeps a client with thousands of repositories from blocking us.
	maxPages = 10
)

// App is the registration of Hey Cloud on GitHub.
type App struct {
	ID           int64
	ClientID     string
	ClientSecret string
	PrivateKey   string
}

type Client struct {
	APIURL string
	WebURL string
	HTTP   *http.Client
}

func New() *Client {
	return &Client{APIURL: "https://api.github.com", WebURL: "https://github.com", HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// Error is an answer of GitHub that is not a success.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("github: status %d: %s", e.Status, e.Message) }

// IsStatus reports whether GitHub answered with one of the status codes.
func IsStatus(err error, codes ...int) bool {
	var e *Error
	return errors.As(err, &e) && slices.Contains(codes, e.Status)
}

// ErrDenied means that a sign-in or a refresh token is not valid any more.
var ErrDenied = errors.New("github: the authorization is not valid")

func (c *Client) do(ctx context.Context, method, path, authorization string, body, out any) error {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.APIURL+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", "heycloud")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 20<<20))
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	if res.StatusCode >= 300 {
		var problem struct {
			Message string `json:"message"`
		}
		json.Unmarshal(raw, &problem) //nolint:errcheck // the status says enough
		return &Error{res.StatusCode, problem.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("github: %w", err)
	}
	return nil
}

func bearer(token string) string { return "Bearer " + token }

// --- Registration ----------------------------------------------------------

// Manifest describes the app that GitHub creates for a superadmin.
type Manifest struct {
	Name               string            `json:"name"`
	URL                string            `json:"url"`
	Hook               Hook              `json:"hook_attributes"`
	RedirectURL        string            `json:"redirect_url"`
	CallbackURLs       []string          `json:"callback_urls"`
	SetupURL           string            `json:"setup_url"`
	SetupOnUpdate      bool              `json:"setup_on_update"`
	Public             bool              `json:"public"`
	DefaultPermissions map[string]string `json:"default_permissions"`
	DefaultEvents      []string          `json:"default_events"`
}

type Hook struct {
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

// ManifestURL is the page that takes a manifest. Without an organization the
// app belongs to whoever is signed in at GitHub.
func (c *Client) ManifestURL(organization, state string) string {
	path := "/settings/apps/new"
	if organization != "" {
		path = "/organizations/" + url.PathEscape(organization) + path
	}
	return c.WebURL + path + "?state=" + url.QueryEscape(state)
}

type Registration struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
}

// Convert trades the code that follows a manifest for the credentials. It works
// once, within an hour.
func (c *Client) Convert(ctx context.Context, code string) (r Registration, err error) {
	err = c.do(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &r)
	if err == nil && (r.ID == 0 || r.Slug == "" || r.ClientID == "" || r.ClientSecret == "" || r.WebhookSecret == "" || r.PEM == "") {
		err = errors.New("github: the registration is incomplete")
	}
	return r, err
}

// --- Client accounts -------------------------------------------------------

// Tokens act for a client. ExpiresAt is in milliseconds, 0 for never.
type Tokens struct {
	Access    string `json:"access"`
	Refresh   string `json:"refresh"`
	ExpiresAt int64  `json:"expires_at"`
}

// AuthorizeURL is where a client agrees that we may identify them.
func (c *Client) AuthorizeURL(app App, redirect, state, challenge string) string {
	return c.WebURL + "/login/oauth/authorize?" + url.Values{"client_id": {app.ClientID}, "redirect_uri": {redirect}, "state": {state},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}}.Encode()
}

// InstallURL is where a client chooses which repositories we may read.
func (c *Client) InstallURL(slug string) string {
	return c.WebURL + "/apps/" + url.PathEscape(slug) + "/installations/new"
}

func (c *Client) Exchange(ctx context.Context, app App, code, verifier, redirect string) (Tokens, error) {
	return c.tokens(ctx, app, url.Values{"code": {code}, "code_verifier": {verifier}, "redirect_uri": {redirect}})
}

// Refresh makes new tokens. The old ones stop working at once.
func (c *Client) Refresh(ctx context.Context, app App, refresh string) (Tokens, error) {
	return c.tokens(ctx, app, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
}

func (c *Client) tokens(ctx context.Context, app App, form url.Values) (Tokens, error) {
	form.Set("client_id", app.ClientID)
	form.Set("client_secret", app.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.WebURL+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return Tokens{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return Tokens{}, fmt.Errorf("github token: %w", err)
	}
	defer res.Body.Close()
	var body struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body); err != nil {
		return Tokens{}, fmt.Errorf("github token: status %d: %w", res.StatusCode, err)
	}
	// GitHub reports these problems with status 200.
	switch {
	case body.Error == "bad_refresh_token" || body.Error == "bad_verification_code":
		return Tokens{}, fmt.Errorf("%w: %s", ErrDenied, body.Error)
	case body.AccessToken == "":
		return Tokens{}, fmt.Errorf("github token: status %d: %s", res.StatusCode, body.Error)
	}
	out := Tokens{Access: body.AccessToken, Refresh: body.RefreshToken}
	if body.ExpiresIn > 0 {
		out.ExpiresAt = time.Now().Add(time.Duration(body.ExpiresIn) * time.Second).UnixMilli()
	}
	return out, nil
}

// Revoke ends an access token.
func (c *Client) Revoke(ctx context.Context, app App, access string) error {
	req, err := http.NewRequest(http.MethodGet, "/", nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(app.ClientID, app.ClientSecret)
	return c.do(ctx, http.MethodDelete, "/applications/"+url.PathEscape(app.ClientID)+"/token", req.Header.Get("Authorization"),
		map[string]string{"access_token": access}, nil)
}

type Account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

func (c *Client) Account(ctx context.Context, access string) (a Account, err error) {
	return a, c.do(ctx, http.MethodGet, "/user", bearer(access), nil, &a)
}

// Repository is what a client can pick.
type Repository struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
	PushedAt      string `json:"pushed_at"`
}

// URL is the address of the repository, without ".git".
func (r Repository) URL() string { return "https://github.com/" + r.FullName }

var repoName = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9_.-]+)$`)

// FullName reads owner/name from the address of a repository.
func FullName(address string) (string, bool) {
	m := repoName.FindStringSubmatch(address)
	if m == nil || strings.HasSuffix(m[1], "/.") || strings.HasSuffix(m[1], "/..") {
		return "", false
	}
	return m[1], true
}

// pages collects a list that GitHub returns in pages.
func pages[T any](fetch func(query string) ([]T, error)) (out []T, err error) {
	for page := 1; page <= maxPages; page++ {
		list, err := fetch(fmt.Sprintf("?per_page=%d&page=%d", perPage, page))
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
		if len(list) < perPage {
			break
		}
	}
	return out, nil
}

// Repositories lists what both the app and the client may read, the most
// recently changed first. installed is false when the app was not installed
// anywhere yet.
func (c *Client) Repositories(ctx context.Context, access string) (out []Repository, installed bool, err error) {
	type installation struct {
		ID          int64   `json:"id"`
		SuspendedAt *string `json:"suspended_at"`
	}
	installations, err := pages(func(query string) ([]installation, error) {
		var body struct {
			Installations []installation `json:"installations"`
		}
		err := c.do(ctx, http.MethodGet, "/user/installations"+query, bearer(access), nil, &body)
		return body.Installations, err
	})
	if err != nil {
		return nil, false, err
	}
	for _, i := range installations {
		if i.SuspendedAt != nil {
			continue
		}
		list, err := pages(func(query string) ([]Repository, error) {
			var body struct {
				Repositories []Repository `json:"repositories"`
			}
			err := c.do(ctx, http.MethodGet, "/user/installations/"+strconv.FormatInt(i.ID, 10)+"/repositories"+query, bearer(access), nil, &body)
			return body.Repositories, err
		})
		// An organization can ask for a single sign-on that this token has not
		// passed. The others still work.
		if IsStatus(err, http.StatusForbidden, http.StatusNotFound) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		out = append(out, list...)
	}
	slices.SortFunc(out, func(a, b Repository) int { return cmp.Compare(b.PushedAt, a.PushedAt) })
	return out, len(installations) > 0, nil
}

func (c *Client) Branches(ctx context.Context, access, fullName string) ([]string, error) {
	type branch struct {
		Name string `json:"name"`
	}
	list, err := pages(func(query string) (out []branch, err error) {
		return out, c.do(ctx, http.MethodGet, "/repos/"+fullName+"/branches"+query, bearer(access), nil, &out)
	})
	names := make([]string, len(list))
	for i, b := range list {
		names[i] = b.Name
	}
	return names, err
}

// --- Access to one repository ----------------------------------------------

func (a App) token() (string, error) {
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(a.PrivateKey))
	if err != nil {
		return "", fmt.Errorf("github private key: %w", err)
	}
	now := time.Now()
	// GitHub asks for a minute of tolerance, and accepts 10 minutes at most.
	return jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{Issuer: strconv.FormatInt(a.ID, 10),
		IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)), ExpiresAt: jwt.NewNumericDate(now.Add(8 * time.Minute))}).SignedString(key)
}

// Open returns a token that can only read this one repository, for an hour. The
// repository has its current name. The answer is 404 or 422 when the app may
// not read it.
func (c *Client) Open(ctx context.Context, app App, fullName string, repoID int64) (token string, repo Repository, err error) {
	signed, err := app.token()
	if err != nil {
		return "", repo, err
	}
	var installation struct {
		ID int64 `json:"id"`
	}
	// GitHub redirects from the old name of a repository.
	if err := c.do(ctx, http.MethodGet, "/repos/"+fullName+"/installation", bearer(signed), nil, &installation); err != nil {
		return "", repo, err
	}
	var body struct {
		Token        string       `json:"token"`
		Repositories []Repository `json:"repositories"`
	}
	err = c.do(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation.ID), bearer(signed),
		map[string]any{"repository_ids": []int64{repoID}, "permissions": map[string]string{"contents": "read", "metadata": "read"}}, &body)
	if err != nil {
		return "", repo, err
	}
	if len(body.Repositories) != 1 || body.Repositories[0].ID != repoID || body.Token == "" {
		return "", repo, errors.New("github: the token is for another repository")
	}
	return body.Token, body.Repositories[0], nil
}

// CanRead reports whether an account may read the repository of the token. The
// app may read more than each of its users: a whole organization, for example.
func (c *Client) CanRead(ctx context.Context, token, fullName string, accountID int64) (bool, error) {
	var account Account
	// By ID, because somebody else can take a login that was given up.
	err := c.do(ctx, http.MethodGet, "/user/"+strconv.FormatInt(accountID, 10), bearer(token), nil, &account)
	if err == nil && account.ID != accountID {
		err = errors.New("github: got another account")
	}
	var access struct {
		Permission string `json:"permission"`
	}
	if err == nil {
		err = c.do(ctx, http.MethodGet, "/repos/"+fullName+"/collaborators/"+url.PathEscape(account.Login)+"/permission", bearer(token), nil, &access)
	}
	if IsStatus(err, http.StatusNotFound) {
		return false, nil
	}
	return err == nil && access.Permission != "" && access.Permission != "none", err
}

type Commit struct {
	SHA string
	// Message is the first line.
	Message string
}

// Head returns the newest commit of a branch, or 404.
func (c *Client) Head(ctx context.Context, token, fullName, branch string) (Commit, error) {
	var body struct {
		Commit struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		} `json:"commit"`
	}
	err := c.do(ctx, http.MethodGet, "/repos/"+fullName+"/branches/"+url.PathEscape(branch), bearer(token), nil, &body)
	if err == nil && body.Commit.SHA == "" {
		err = errors.New("github: the branch has no commit")
	}
	message, _, _ := strings.Cut(strings.TrimSpace(body.Commit.Commit.Message), "\n")
	if r := []rune(strings.TrimSpace(message)); len(r) > 200 {
		message = string(r[:199]) + "…"
	}
	return Commit{SHA: body.Commit.SHA, Message: strings.TrimSpace(message)}, err
}

// --- Webhooks --------------------------------------------------------------

// ValidSignature checks the X-Hub-Signature-256 header of a webhook.
func ValidSignature(secret string, body []byte, header string) bool {
	given, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil || secret == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(given, mac.Sum(nil))
}

// Event has the parts of the webhooks that we use.
type Event struct {
	Action     string `json:"action"`
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		ID int64 `json:"id"`
	} `json:"repository"`
	Sender Account `json:"sender"`
}

// Branch is empty when the event is not a push to a branch.
func (e Event) Branch() string {
	name, isBranch := strings.CutPrefix(e.Ref, "refs/heads/")
	if !isBranch || e.Deleted {
		return ""
	}
	return name
}
