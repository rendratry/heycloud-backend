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
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/github"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	// GitHubStepTTL is how long a trip to GitHub may take. Its own limit for a
	// registration is an hour.
	GitHubStepTTL = time.Hour

	githubConnectIssuer  = "heycloud-github-connect"
	githubRegisterIssuer = "heycloud-github-register"
)

// The paths of the API that GitHub calls or sends people back to.
const (
	GitHubWebhookPath    = "/api/v1/webhooks/github"
	GitHubCallbackPath   = "/api/v1/github/callback"
	GitHubInstalledPath  = "/api/v1/github/installed"
	GitHubRegisteredPath = "/api/v1/admin/github/registered"
)

// GitHub connects the GitHub accounts of clients, so that they can deploy
// private repositories, and services update themselves after a push.
//
// The app can read every repository it was installed for, and in an organization
// that is often more than one member may see. So what a client may use is always
// checked for their own account, also before every deployment.
type GitHub struct {
	Store  *repository.Store
	Cipher *crypto.Cipher
	Client *github.Client
	// Secret signs the state of trips to GitHub.
	Secret []byte
	APIURL string
	WebURL string
}

type githubSecrets struct {
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
}

var (
	errGitHubOff        = domain.E(domain.KindConflict, "github_unavailable", "Hey Cloud is not registered at GitHub yet")
	errGitHubNotYours   = domain.E(domain.KindConflict, "github_not_connected", "connect your GitHub account first")
	errGitHubNoAccess   = domain.E(domain.KindConflict, "github_no_access", "the repository cannot be read with your GitHub account")
	errGitHubBranchGone = domain.E(domain.KindConflict, "github_branch_missing", "the repository has no such branch")
)

func (g *GitHub) app(ctx context.Context) (domain.GitHubApp, github.App, string, error) {
	row, err := g.Store.GitHubApp(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return row, github.App{}, "", errGitHubOff
	}
	if err != nil {
		return row, github.App{}, "", err
	}
	var secrets githubSecrets
	if err := g.decrypt(row.EncryptedSecrets, &secrets); err != nil {
		return row, github.App{}, "", fmt.Errorf("read the GitHub registration: %w", err)
	}
	return row, github.App{ID: row.AppID, ClientID: row.ClientID, ClientSecret: secrets.ClientSecret, PrivateKey: secrets.PEM}, secrets.WebhookSecret, nil
}

func (g *GitHub) encrypt(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return g.Cipher.Encrypt(string(raw))
}

func (g *GitHub) decrypt(token string, out any) error {
	raw, err := g.Cipher.Decrypt(token)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), out)
}

// unreachable hides problems at GitHub that nobody here can solve.
func unreachable(err error) error {
	var known *domain.Error
	if err == nil || errors.As(err, &known) {
		return err
	}
	slog.Error("github request failed", "error", err)
	return domain.E(domain.KindUpstream, "github_unreachable", "GitHub did not answer as expected, try again shortly")
}

// --- Registration by a superadmin ------------------------------------------

// githubFlow is what the browser keeps while somebody is at GitHub.
type githubFlow struct {
	jwt.RegisteredClaims
	State    string `json:"state"`
	Verifier string `json:"verifier,omitempty"`
}

func (g *GitHub) begin(issuer string, userID int64) (githubFlow, string, error) {
	f := githubFlow{State: rand.Text(), Verifier: rand.Text() + rand.Text()}
	f.RegisteredClaims = jwt.RegisteredClaims{Issuer: issuer, Subject: strconv.FormatInt(userID, 10), ExpiresAt: jwt.NewNumericDate(time.Now().Add(GitHubStepTTL))}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, f).SignedString(g.Secret)
	return f, token, err
}

// finish checks that the trip began in this browser, for this user.
func (g *GitHub) finish(issuer string, userID int64, token, state string) (f githubFlow, err error) {
	_, err = jwt.ParseWithClaims(token, &f, func(*jwt.Token) (any, error) { return g.Secret, nil }, jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithIssuer(issuer), jwt.WithSubject(strconv.FormatInt(userID, 10)), jwt.WithExpirationRequired())
	if err != nil {
		return f, fmt.Errorf("github flow: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(state), []byte(f.State)) != 1 {
		return f, errors.New("github flow: state does not match")
	}
	return f, nil
}

type GitHubStatus struct {
	// App is nil until a superadmin has registered Hey Cloud.
	App *domain.GitHubApp `json:"app"`
	// CanRegister is false while the internet cannot reach the API, which
	// GitHub refuses.
	CanRegister bool   `json:"can_register"`
	APIURL      string `json:"api_url"`
	Accounts    int    `json:"accounts"`
	Services    int    `json:"services"`
}

func (g *GitHub) Status(ctx context.Context) (GitHubStatus, error) {
	out := GitHubStatus{APIURL: g.APIURL, CanRegister: strings.HasPrefix(g.APIURL, "https://")}
	app, err := g.Store.GitHubApp(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.App = &app
	out.Accounts, out.Services, err = g.Store.CountGitHub(ctx)
	return out, err
}

type GitHubRegisterInput struct {
	// Organization owns the app. Empty is the personal account of whoever is
	// signed in at GitHub.
	Organization string `json:"organization" validate:"max=39"`
}

var organizationName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)

type GitHubRegisterForm struct {
	// URL takes a POST from the browser with the manifest as a form field.
	URL      string `json:"url"`
	Manifest string `json:"manifest"`
}

// BeginRegistration returns the form that creates the app at GitHub, and the
// flow token to keep.
func (g *GitHub) BeginRegistration(ctx context.Context, userID int64, in GitHubRegisterInput) (form GitHubRegisterForm, token string, err error) {
	status, err := g.Status(ctx)
	switch {
	case in.Organization != "" && !organizationName.MatchString(in.Organization):
		return form, "", domain.E(domain.KindInvalid, "invalid_organization", "organization must be the name in its GitHub address")
	case err != nil:
		return form, "", err
	case status.App != nil:
		return form, "", domain.E(domain.KindConflict, "github_registered", "Hey Cloud is registered at GitHub already")
	case !status.CanRegister:
		return form, "", domain.E(domain.KindConflict, "github_needs_https", "API_URL must be an https:// address that GitHub can reach")
	}
	f, token, err := g.begin(githubRegisterIssuer, userID)
	if err != nil {
		return form, "", err
	}
	raw, err := json.Marshal(github.Manifest{Name: "Hey Cloud", URL: g.WebURL, Hook: github.Hook{URL: g.APIURL + GitHubWebhookPath, Active: true},
		RedirectURL: g.APIURL + GitHubRegisteredPath, CallbackURLs: []string{g.APIURL + GitHubCallbackPath}, SetupURL: g.APIURL + GitHubInstalledPath,
		SetupOnUpdate: true, Public: true, DefaultPermissions: map[string]string{"contents": "read", "metadata": "read"}, DefaultEvents: []string{"push"}})
	return GitHubRegisterForm{URL: g.Client.ManifestURL(in.Organization, f.State), Manifest: string(raw)}, token, err
}

// FinishRegistration stores the credentials that GitHub made.
func (g *GitHub) FinishRegistration(ctx context.Context, userID int64, token, state, code string) error {
	if _, err := g.finish(githubRegisterIssuer, userID, token, state); err != nil {
		return err
	}
	r, err := g.Client.Convert(ctx, code)
	if err != nil {
		return err
	}
	secrets, err := g.encrypt(githubSecrets{r.ClientSecret, r.WebhookSecret, r.PEM})
	if err != nil {
		return err
	}
	return g.Store.CreateGitHubApp(ctx, domain.GitHubApp{AppID: r.ID, Slug: r.Slug, Name: r.Name, Owner: r.Owner.Login, ClientID: r.ClientID, EncryptedSecrets: secrets})
}

// --- Accounts of clients ---------------------------------------------------

type GitHubConnection struct {
	// Enabled is false until Hey Cloud is registered at GitHub.
	Enabled bool `json:"enabled"`
	// Login is null until the client has connected an account.
	Login *string `json:"login"`
}

func (g *GitHub) Connection(ctx context.Context, userID int64) (out GitHubConnection, err error) {
	if _, err := g.Store.GitHubApp(ctx); errors.Is(err, sql.ErrNoRows) {
		return out, nil
	} else if err != nil {
		return out, err
	}
	out.Enabled = true
	account, err := g.Store.GitHubAccount(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	out.Login = &account.Login
	return out, err
}

// BeginConnect returns the page at GitHub to visit and the flow token to keep.
func (g *GitHub) BeginConnect(ctx context.Context, userID int64) (address, token string, err error) {
	_, app, _, err := g.app(ctx)
	if err != nil {
		return "", "", err
	}
	f, token, err := g.begin(githubConnectIssuer, userID)
	challenge := sha256.Sum256([]byte(f.Verifier))
	return g.Client.AuthorizeURL(app, g.APIURL+GitHubCallbackPath, f.State, base64.RawURLEncoding.EncodeToString(challenge[:])), token, err
}

// InstallURL is where a client adds or removes repositories.
func (g *GitHub) InstallURL(ctx context.Context) (string, error) {
	row, _, _, err := g.app(ctx)
	return g.Client.InstallURL(row.Slug), err
}

// FinishConnect saves the account of a client. It returns the page at GitHub to
// visit next when the client has not chosen any repositories yet.
func (g *GitHub) FinishConnect(ctx context.Context, userID int64, token, state, code string) (next string, err error) {
	f, err := g.finish(githubConnectIssuer, userID, token, state)
	if err != nil {
		return "", err
	}
	row, app, _, err := g.app(ctx)
	if err != nil {
		return "", err
	}
	tokens, err := g.Client.Exchange(ctx, app, code, f.Verifier, g.APIURL+GitHubCallbackPath)
	if err != nil {
		return "", err
	}
	account, err := g.Client.Account(ctx, tokens.Access)
	if err == nil && (account.ID == 0 || account.Login == "") {
		err = errors.New("github: the account has no ID")
	}
	if err != nil {
		return "", err
	}
	encrypted, err := g.encrypt(tokens)
	if err != nil {
		return "", err
	}
	if err := g.Store.SaveGitHubAccount(ctx, domain.GitHubAccount{UserID: userID, GitHubID: account.ID, Login: account.Login, EncryptedTokens: encrypted}); err != nil {
		return "", err
	}
	_, installed, err := g.Client.Repositories(ctx, tokens.Access)
	if err == nil && !installed {
		next = g.Client.InstallURL(row.Slug)
	}
	return next, err
}

// Disconnect forgets the account. Its services keep running, but cannot fetch
// new versions until the client connects again.
func (g *GitHub) Disconnect(ctx context.Context, userID int64) error {
	account, err := g.Store.GitHubAccount(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := g.Store.DeleteGitHubAccount(ctx, userID); err != nil {
		return err
	}
	var tokens github.Tokens
	_, app, _, err := g.app(ctx)
	if err == nil {
		err = g.decrypt(account.EncryptedTokens, &tokens)
	}
	if err == nil {
		err = g.Client.Revoke(ctx, app, tokens.Access)
	}
	// An expired token is not known at GitHub any more.
	if err != nil && !github.IsStatus(err, http.StatusNotFound, http.StatusUnprocessableEntity) {
		slog.Warn("cannot revoke a GitHub token", "user_id", userID, "error", err)
	}
	return nil
}

// access returns a token that acts for the client, and renews an old one.
func (g *GitHub) access(ctx context.Context, userID int64) (access string, err error) {
	_, app, _, err := g.app(ctx)
	if err != nil {
		return "", err
	}
	var denied error
	// A refresh token works once, so only one request may use it.
	err = g.Store.InTx(ctx, func(tx *repository.Store) error {
		account, err := tx.LockGitHubAccount(ctx, userID)
		if errors.Is(err, sql.ErrNoRows) {
			return errGitHubNotYours
		}
		if err != nil {
			return err
		}
		var tokens github.Tokens
		if err := g.decrypt(account.EncryptedTokens, &tokens); err != nil {
			return err
		}
		if tokens.ExpiresAt == 0 || time.Until(time.UnixMilli(tokens.ExpiresAt)) > 5*time.Minute {
			access = tokens.Access
			return nil
		}
		tokens, err = g.Client.Refresh(ctx, app, tokens.Refresh)
		if errors.Is(err, github.ErrDenied) {
			denied = err
			return nil
		}
		if err != nil {
			return err
		}
		access = tokens.Access
		encrypted, err := g.encrypt(tokens)
		if err != nil {
			return err
		}
		return tx.SaveGitHubTokens(ctx, userID, encrypted)
	})
	if err == nil && denied != nil {
		return "", errGitHubExpired
	}
	return access, err
}

// The account stays, because deployments only need to know whose it is.
var errGitHubExpired = domain.E(domain.KindConflict, "github_expired", "connect your GitHub account again")

func asClient(err error) error {
	if github.IsStatus(err, http.StatusUnauthorized) {
		return errGitHubExpired
	}
	return unreachable(err)
}

type GitHubRepository struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	URL           string `json:"url"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
}

// Repositories lists what the client can deploy.
func (g *GitHub) Repositories(ctx context.Context, userID int64) ([]GitHubRepository, error) {
	access, err := g.access(ctx, userID)
	if err != nil {
		return nil, unreachable(err)
	}
	list, _, err := g.Client.Repositories(ctx, access)
	out := []GitHubRepository{}
	for _, r := range list {
		if !r.Archived {
			out = append(out, GitHubRepository{r.ID, r.FullName, r.URL(), r.Private, r.DefaultBranch})
		}
	}
	return out, asClient(err)
}

func (g *GitHub) Branches(ctx context.Context, userID int64, address string) ([]string, error) {
	name, valid := github.FullName(address)
	if !valid {
		return nil, errGitHubNoAccess
	}
	access, err := g.access(ctx, userID)
	if err != nil {
		return nil, unreachable(err)
	}
	out, err := g.Client.Branches(ctx, access, name)
	if github.IsStatus(err, http.StatusNotFound, http.StatusForbidden) {
		return nil, errGitHubNoAccess
	}
	return out, asClient(err)
}

// --- Deployments -----------------------------------------------------------

// open returns a token for the repository of d, after checking that the client
// may read it, and its current address.
func (g *GitHub) open(ctx context.Context, d domain.Deployment) (token string, repo github.Repository, err error) {
	name, valid := github.FullName(d.RepoOrImage)
	if !valid || d.GitHubRepoID == nil {
		return "", repo, errGitHubNoAccess
	}
	_, app, _, err := g.app(ctx)
	if err != nil {
		return "", repo, err
	}
	account, err := g.Store.GitHubAccount(ctx, d.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", repo, errGitHubNotYours
	}
	if err != nil {
		return "", repo, err
	}
	token, repo, err = g.Client.Open(ctx, app, name, *d.GitHubRepoID)
	if github.IsStatus(err, http.StatusNotFound, http.StatusForbidden, http.StatusUnprocessableEntity) {
		return "", repo, errGitHubNoAccess
	}
	if err != nil {
		return "", repo, err
	}
	allowed, err := g.Client.CanRead(ctx, token, repo.FullName, account.GitHubID)
	if err == nil && !allowed {
		err = errGitHubNoAccess
	}
	return token, repo, err
}

// newest returns d with the newest commit of its branch, and the current
// address of its repository.
func (g *GitHub) newest(ctx context.Context, d domain.Deployment) (domain.Deployment, error) {
	token, repo, err := g.open(ctx, d)
	if err != nil {
		return d, err
	}
	head, err := g.Client.Head(ctx, token, repo.FullName, d.GitBranch)
	if github.IsStatus(err, http.StatusNotFound) {
		return d, errGitHubBranchGone
	}
	d.RepoOrImage, d.GitCommit, d.GitCommitMessage = repo.URL(), &head.SHA, head.Message
	return d, err
}

// githubAdvice is for clients whose deployment cannot reach the repository.
var githubAdvice = map[*domain.Error]string{
	errGitHubNotYours:   "Akun GitHub Anda tidak terhubung lagi. Hubungkan GitHub di Pengaturan layanan ini, lalu coba lagi.",
	errGitHubNoAccess:   "Hey Cloud tidak punya akses ke repositori ini lagi. Beri akses di GitHub lewat Pengaturan layanan ini, lalu coba lagi.",
	errGitHubBranchGone: "Branch yang dipakai layanan ini tidak ada lagi di GitHub. Pilih branch lain di Pengaturan.",
}

func clientAdvice(err error) error {
	var known *domain.Error
	if errors.As(err, &known) && githubAdvice[known] != "" {
		return &orchestrator.ClientError{Message: githubAdvice[known]}
	}
	return err
}

// attachRepository prepares a site whose code comes from the client's GitHub
// account. It returns d with the version that is about to be deployed.
func (s *Deployments) attachRepository(ctx context.Context, d domain.Deployment, site *orchestrator.Site) (domain.Deployment, error) {
	if d.GitHubRepoID == nil {
		return d, nil
	}
	next, err := s.GitHub.newest(ctx, d)
	if err != nil {
		return d, clientAdvice(err)
	}
	site.RepoOrImage, site.Branch = next.RepoOrImage, next.GitBranch
	// Made when it is needed, because it expires while a lot of data is moved.
	site.GitToken = func(ctx context.Context) (string, error) {
		token, _, err := s.GitHub.open(ctx, next)
		return token, clientAdvice(err)
	}
	return next, nil
}

func logCommit(d domain.Deployment, log orchestrator.LogFunc) {
	if d.GitHubRepoID != nil {
		log(domain.LevelInfo, strings.TrimSpace(fmt.Sprintf("Commit %.7s di branch %s: %s", *d.GitCommit, d.GitBranch, d.GitCommitMessage)), true)
	}
}

func (s *Deployments) saveCommit(ctx context.Context, d domain.Deployment) {
	if d.GitHubRepoID == nil {
		return
	}
	if err := s.Store.SaveCommit(context.WithoutCancel(ctx), d); err != nil {
		slog.Error("cannot save the deployed commit", "deployment_id", d.ID, "error", err)
	}
}

// SetAutoDeploy decides whether a push updates the service.
func (s *Deployments) SetAutoDeploy(ctx context.Context, d domain.Deployment, enabled bool) error {
	if d.GitHubRepoID == nil {
		return domain.E(domain.KindConflict, "github_unused", "this service does not use a repository from a GitHub account")
	}
	return s.Store.SetAutoDeploy(ctx, d.ID, enabled)
}

// GitHubEvent handles a webhook. The answer must be quick, so it only notes what
// has to be done.
func (s *Deployments) GitHubEvent(ctx context.Context, kind, signature string, body []byte) error {
	_, _, secret, err := s.GitHub.app(ctx)
	if errors.Is(err, errGitHubOff) {
		return domain.NotFound("route")
	}
	if err != nil {
		return err
	}
	if !github.ValidSignature(secret, body, signature) {
		return domain.E(domain.KindUnauthorized, "invalid_signature", "the signature does not match")
	}
	if err := s.Store.GitHubEventReceived(ctx); err != nil {
		return err
	}
	if kind != "push" && kind != "github_app_authorization" {
		return nil
	}
	var event github.Event
	if err := json.Unmarshal(body, &event); err != nil {
		return domain.E(domain.KindInvalid, "invalid_json", "the event is not valid JSON")
	}
	if kind == "github_app_authorization" {
		if event.Action != "revoked" {
			return nil
		}
		return s.Store.ForgetGitHubAccount(ctx, event.Sender.ID)
	}
	if event.Branch() == "" {
		return nil
	}
	n, err := s.Store.MarkPushed(ctx, event.Repository.ID, event.Branch(), event.After)
	if err != nil || n == 0 {
		return err
	}
	return s.DeployPushed(ctx)
}

// DeployPushed starts a deployment for every service with a new push. One that
// is busy gets its turn later, for all pushes until then at once.
func (s *Deployments) DeployPushed(ctx context.Context) error {
	ids, err := s.Store.PushedDeployments(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		d, err := s.Store.DeploymentByID(ctx, id)
		if err == nil && d.Status == domain.StatusActive {
			err = s.queueUpdate(ctx, id, nil)
		} else if err == nil {
			err = s.Provision(ctx, id)
		}
		var known *domain.Error
		// Somebody else was faster, so the push is part of that deployment.
		if err != nil && !errors.As(err, &known) {
			return err
		}
	}
	return nil
}

// tellPushFailed emails the client, who may not be looking after a push.
func (s *Deployments) tellPushFailed(ctx context.Context, d domain.Deployment) {
	if d.PushedCommit == nil || ctx.Err() != nil {
		return
	}
	err := s.Store.InTx(ctx, func(tx *repository.Store) error { return s.Mail.pushFailed(ctx, tx, d) })
	if err != nil {
		slog.Error("cannot email about a failed push", "deployment_id", d.ID, "error", err)
	}
}
