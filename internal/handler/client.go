package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/invoicepdf"
	"github.com/rendratry/heycloud-backend/internal/registrar"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// --- Session ---------------------------------------------------------------

const sessionCookie = "hc_session"

// The __Host- prefix stops other hosts of our domain from planting a cookie.
// That matters most if client sites ever share it. Cookies must also never get
// a Domain attribute, because that would send the session to all those hosts.
func (a *API) cookieName(name string) string {
	if a.secureCookies() {
		return "__Host-" + name
	}
	return name
}

func (a *API) secureCookies() bool { return a.Config.Env != "development" }

func (a *API) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: a.cookieName(name), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.secureCookies(), SameSite: http.SameSiteLaxMode})
}

// cookieValue is empty when the cookie is missing.
func (a *API) cookieValue(r *http.Request, name string) string {
	cookie, err := r.Cookie(a.cookieName(name))
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (a *API) openSession(w http.ResponseWriter, u domain.User) error {
	token, err := a.Auth.IssueToken(u)
	if err != nil {
		return err
	}
	a.setSessionCookie(w, token)
	return nil
}

func (a *API) setSessionCookie(w http.ResponseWriter, token string) {
	a.setCookie(w, sessionCookie, token, int(a.Config.JWTTTL/time.Second))
}

func (a *API) startSession(w http.ResponseWriter, status int, u domain.User) error {
	if err := a.openSession(w, u); err != nil {
		return err
	}
	return ok(w, status, u)
}

func (a *API) register(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.RegisterInput](w, r)
	if err != nil {
		return err
	}
	u, err := a.Auth.Register(r.Context(), in)
	if err != nil {
		return err
	}
	return a.startSession(w, http.StatusCreated, u)
}

func (a *API) login(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.LoginInput](w, r)
	if err != nil {
		return err
	}
	u, err := a.Auth.Login(r.Context(), in, r.RemoteAddr)
	if err != nil {
		return err
	}
	stage, err := a.beginTwoStep(w, r, u)
	if err != nil {
		return err
	}
	if stage != service.StageNone {
		return ok(w, http.StatusAccepted, map[string]service.Stage{"two_step": stage})
	}
	if err := a.linkGoogle(w, r, u); err != nil {
		return err
	}
	return a.startSession(w, http.StatusOK, u)
}

// forgotPassword answers the same whether or not the account exists.
func (a *API) forgotPassword(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.ForgotPasswordInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Passwords.SendReset(r.Context(), in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) resetPassword(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.ResetPasswordInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Passwords.Reset(r.Context(), in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) logout(w http.ResponseWriter, _ *http.Request) error {
	a.setCookie(w, sessionCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) me(w http.ResponseWriter, r *http.Request) error {
	return ok(w, http.StatusOK, currentUser(r))
}

type languageInput struct {
	Language string `json:"language" validate:"required,oneof=id en"`
}

func (a *API) setLanguage(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[languageInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Store.SetLanguage(r.Context(), currentUser(r).ID, in.Language); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// --- Public catalogue ------------------------------------------------------

func (a *API) listPackages(w http.ResponseWriter, r *http.Request) error {
	list, err := a.Store.Packages(r.Context(), true)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

var domainLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// checkDomain accepts "tokoku" (checks every supported TLD) or "tokoku.id".
func (a *API) checkDomain(w http.ResponseWriter, r *http.Request) error {
	name := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("name")))
	label, names := name, []string{name}
	if strings.Contains(name, ".") {
		var supported bool
		if label, _, supported = registrar.SplitDomain(name); !supported {
			return domain.E(domain.KindInvalid, "unsupported_tld", "supported extensions: .%s", strings.Join(registrar.SupportedTLDs, ", ."))
		}
	} else {
		names = nil
		for _, tld := range registrar.SupportedTLDs {
			names = append(names, name+"."+tld)
		}
	}
	if !domainLabel.MatchString(label) {
		return domain.E(domain.KindInvalid, "invalid_domain", "the domain name is not valid")
	}
	results := []registrar.Availability{}
	for _, n := range names {
		result, err := a.Registrar.CheckAvailability(r.Context(), n)
		if err != nil {
			return err
		}
		results = append(results, result)
	}
	return ok(w, http.StatusOK, map[string]any{"results": results, "simulated": a.Registrar.Simulated()})
}

func (a *API) checkSubdomain(w http.ResponseWriter, r *http.Request) error {
	name, err := a.Billing.CheckSubdomain(r.Context(), r.URL.Query().Get("name"))
	var known *domain.Error
	if err != nil && (!errors.As(err, &known) || known.Kind != domain.KindConflict) {
		return err
	}
	return ok(w, http.StatusOK, map[string]any{"subdomain": name, "hostname": name + "." + a.Config.SitesDomain, "available": err == nil})
}

// --- Deployments -----------------------------------------------------------

type dnsRecord struct {
	Type string `json:"type"`
	// Host is the name relative to the registered domain, "@" for itself.
	Host  string `json:"host"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type domainView struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	IsApex    bool   `json:"is_apex"`
	CheckedAt *int64 `json:"checked_at"`
}

type deploymentView struct {
	ID            int64                   `json:"id"`
	PackageID     int64                   `json:"package_id"`
	PackageName   string                  `json:"package_name"`
	PackageNameEN string                  `json:"package_name_en"`
	SiteName      string                  `json:"site_name"`
	Subdomain     *string                 `json:"subdomain"`
	CustomDomain  *string                 `json:"custom_domain"`
	TemplateType  string                  `json:"template_type"`
	TemplateID    *int64                  `json:"template_id"`
	TemplateName  *string                 `json:"template_name"`
	RepoOrImage   string                  `json:"repo_or_image"`
	ContainerPort int                     `json:"container_port"`
	Status        domain.DeploymentStatus `json:"status"`
	SSLStatus     string                  `json:"ssl_status"`
	LiveURL       *string                 `json:"live_url"`
	Domain        *domainView             `json:"domain"`
	// DNSRecords connect the custom domain. Any one of them is enough.
	DNSRecords []dnsRecord `json:"dns_records"`
	// Database is the summary; the login has its own endpoint.
	Database *databaseView `json:"database"`
	// Update is nil for services without code of the client. The application keeps running during one.
	Update *updateView `json:"update"`
	// GitHub is nil unless the code comes from the client's GitHub account.
	GitHub *githubView `json:"github"`
	// Storage is nil when the service keeps no files or photos.
	Storage *storageView `json:"storage"`
	// SuspendedUnpaid means that paying the renewal brings the service back.
	SuspendedUnpaid bool `json:"suspended_unpaid"`
	// SuspendedMining means that only staff can bring the service back.
	SuspendedMining bool `json:"suspended_mining"`
	// Renewal is nil until the service has been delivered.
	Renewal    *renewalView `json:"renewal"`
	DeployedAt *int64       `json:"deployed_at"`
	ExpiresAt  *int64       `json:"expires_at"`
	CreatedAt  int64        `json:"created_at"`
	UpdatedAt  int64        `json:"updated_at"`
}

type updateView struct {
	State string `json:"state"`
	// Error is in Indonesian, and only set when the last update failed.
	Error *string `json:"error"`
}

type githubView struct {
	Branch     string `json:"branch"`
	AutoDeploy bool   `json:"auto_deploy"`
	// Commit is the version that runs, null while it is not known.
	Commit        *string `json:"commit"`
	CommitMessage string  `json:"commit_message"`
}

// storageView is about the files that a backend keeps between deployments, or
// the photos on a landing page.
type storageView struct {
	LimitMB int `json:"limit_mb"`
	UsedMB  int `json:"used_mb"`
	// Folders are the kept ones of a backend, empty until the first deployment.
	Folders   []string `json:"folders"`
	CheckedAt *int64   `json:"checked_at"`
}

type databaseView struct {
	Engine        string `json:"engine"`
	PackageName   string `json:"package_name"`
	PackageNameEN string `json:"package_name_en"`
	Status        string `json:"status"`
	LimitMB       int    `json:"limit_mb"`
	UsedMB        int    `json:"used_mb"`
	IsOverLimit   bool   `json:"is_over_limit"`
	CheckedAt     *int64 `json:"checked_at"`
	ExpiresAt     *int64 `json:"expires_at"`
	// Renewal is nil when the database is renewed together with its backend.
	Renewal *renewalView `json:"renewal"`
	// Connection is null for the database of a backend, which nobody else can
	// reach.
	Connection *connectionView `json:"connection"`
}

// connectionView tells where a database without a backend is, and who may
// connect to it.
type connectionView struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// Open means that every address may connect. Networks is empty then.
	Open     bool             `json:"open"`
	Networks []domain.Network `json:"networks"`
	// Applied is false until the server has the current list.
	Applied bool `json:"applied"`
}

func viewDatabase(d repository.DatabaseRow) databaseView {
	return databaseView{Engine: d.Engine, PackageName: d.PackageName, PackageNameEN: d.PackageNameEN, Status: d.Status, LimitMB: d.LimitMB(), UsedMB: d.UsedMB, IsOverLimit: d.IsOverLimit,
		CheckedAt: d.CheckedAt, ExpiresAt: d.ExpiresAt}
}

// renewalView is the next term of a service.
type renewalView struct {
	Description   string `json:"description"`
	DescriptionEN string `json:"description_en"`
	AmountIDR     int64  `json:"amount_idr"`
	BillingCycle  string `json:"billing_cycle"`
	// InvoiceID is the open invoice, nil while there is none.
	InvoiceID *int64 `json:"invoice_id"`
	// CutOffAt is when the service stops if the renewal stays unpaid. It is nil
	// until the next term was invoiced.
	CutOffAt *int64 `json:"cut_off_at"`
}

// renewals returns a function that finds the renewal of what an order pays for.
func (a *API) renewals(ctx context.Context, orderIDs []int64) (func(orderID int64, expiresAt *int64) *renewalView, error) {
	orders, err := a.Store.InvoicesByID(ctx, orderIDs)
	if err != nil {
		return nil, err
	}
	items, err := a.Store.RenewalItems(ctx, orderIDs...)
	if err != nil {
		return nil, err
	}
	unpaid, err := a.Store.UnpaidRenewals(ctx, orderIDs)
	return func(orderID int64, expiresAt *int64) *renewalView {
		i := slices.IndexFunc(orders, func(o domain.Invoice) bool { return o.ID == orderID })
		if i < 0 || expiresAt == nil {
			return nil
		}
		o := orders[i]
		v := &renewalView{BillingCycle: o.BillingCycle}
		v.Description, v.DescriptionEN, v.AmountIDR = service.Recurring(items[orderID])
		for _, r := range unpaid {
			if *r.RenewalOf != orderID || r.PeriodStart == nil || *r.PeriodStart != *expiresAt {
				continue
			}
			if r.Status == domain.InvoiceUnpaid {
				v.InvoiceID = &r.ID
			}
			if at := r.DueAt + domain.RenewalGrace.Milliseconds(); v.CutOffAt == nil || at < *v.CutOffAt {
				v.CutOffAt = &at
			}
		}
		return v
	}, err
}

// views adds each backend's database and the renewals to the deployments.
func (a *API) views(ctx context.Context, rows []repository.DeploymentRow) ([]deploymentView, error) {
	ids := make([]int64, len(rows))
	for i, d := range rows {
		ids[i] = d.ID
	}
	databases, err := a.Store.DatabasesOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	orders := []int64{}
	for _, d := range rows {
		if d.InvoiceID != nil {
			orders = append(orders, *d.InvoiceID)
		}
		if db, found := databases[d.ID]; found {
			orders = append(orders, db.InvoiceID)
		}
	}
	renewal, err := a.renewals(ctx, orders)
	if err != nil {
		return nil, err
	}
	out := make([]deploymentView, len(rows))
	for i, d := range rows {
		out[i] = a.view(d)
		if d.InvoiceID != nil && d.DeployedAt != nil && d.Status != domain.StatusCancelled {
			out[i].Renewal = renewal(*d.InvoiceID, d.ExpiresAt)
		}
		if db, found := databases[d.ID]; found {
			v := viewDatabase(db)
			if db.Status == domain.DatabaseActive && (d.InvoiceID == nil || *d.InvoiceID != db.InvoiceID) {
				v.Renewal = renewal(db.InvoiceID, db.ExpiresAt)
			}
			if hosts := service.Hosts(d.Deployment, a.Config.SitesDomain); d.IsDatabase() && db.PublicPort != nil && len(hosts) > 0 {
				v.Connection = &connectionView{Host: hosts[0], Port: *db.PublicPort, Open: db.AllowedNetworks == nil,
					Networks: append([]domain.Network{}, db.AllowedNetworks...), Applied: db.AccessRevision == db.AppliedRevision}
			}
			out[i].Database = &v
		}
	}
	return out, nil
}

func (a *API) view(d repository.DeploymentRow) deploymentView {
	v := deploymentView{ID: d.ID, PackageID: d.PackageID, PackageName: d.PackageName, PackageNameEN: d.PackageNameEN, SiteName: d.SiteName, Subdomain: d.Subdomain,
		CustomDomain: d.CustomDomain, TemplateType: d.TemplateType, TemplateID: d.TemplateID, TemplateName: d.TemplateName, RepoOrImage: d.RepoOrImage, ContainerPort: d.ContainerPort,
		Status: d.Status, SSLStatus: d.SSLStatus, SuspendedUnpaid: d.Status == domain.StatusSuspended && d.SuspendedUnpaid,
		SuspendedMining: d.Status == domain.StatusSuspended && d.SuspendedMining, DNSRecords: []dnsRecord{}, DeployedAt: d.DeployedAt, ExpiresAt: d.ExpiresAt,
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
	switch limit := d.StorageMB(d.Features); {
	case limit == 0:
	case d.IsApp():
		v.Storage = &storageView{limit, d.FilesUsedMB, append([]string{}, d.FilesFolders...), d.FilesCheckedAt}
	case d.TemplateType == domain.TemplatePage:
		v.Storage = &storageView{limit, int((d.PhotoBytes + 1<<20 - 1) >> 20), []string{}, nil}
	}
	if hosts := service.Hosts(d.Deployment, a.Config.SitesDomain); len(hosts) > 0 && d.DeployedAt != nil && !d.IsDatabase() {
		live := "https://" + hosts[0]
		v.LiveURL = &live
	}
	if d.Source() != "" {
		v.Update = &updateView{d.UpdateState, d.UpdateError}
	}
	if d.GitHubRepoID != nil {
		v.GitHub = &githubView{d.GitBranch, d.AutoDeploy, d.GitCommit, d.GitCommitMessage}
	}
	if d.CustomDomain != nil && d.Subdomain != nil {
		name, host := *d.CustomDomain, service.DNSHost(*d.CustomDomain)
		v.Domain = &domainView{name, d.DomainState, host == "@", d.DomainCheckAt}
		v.DNSRecords = append(v.DNSRecords, dnsRecord{"CNAME", host, name, *d.Subdomain + "." + a.Config.SitesDomain})
		if host == "@" && d.NodeIP != nil {
			recordType := "A"
			if strings.Contains(*d.NodeIP, ":") {
				recordType = "AAAA"
			}
			v.DNSRecords = append(v.DNSRecords, dnsRecord{recordType, host, name, *d.NodeIP})
		}
	}
	return v
}

// ownDeployment hides other people's deployments behind a 404.
func (a *API) ownDeployment(r *http.Request) (repository.DeploymentRow, error) {
	id, err := pathID(r)
	if err != nil {
		return repository.DeploymentRow{}, err
	}
	d, err := a.Store.DeploymentRowByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && d.UserID != currentUser(r).ID {
		return repository.DeploymentRow{}, domain.NotFound("deployment")
	}
	return d, err
}

func (a *API) createOrder(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.OrderInput](w, r)
	if err != nil {
		return err
	}
	placed, err := a.Billing.PlaceOrder(r.Context(), currentUser(r).ID, in)
	if err != nil {
		return err
	}
	rows := make([]repository.DeploymentRow, len(placed.DeploymentIDs))
	for i, id := range placed.DeploymentIDs {
		if rows[i], err = a.Store.DeploymentRowByID(r.Context(), id); err != nil {
			return err
		}
	}
	views, err := a.views(r.Context(), rows)
	if err != nil {
		return err
	}
	return ok(w, http.StatusCreated, map[string]any{"deployments": views, "invoice": placed.Invoice})
}

func (a *API) listDeployments(w http.ResponseWriter, r *http.Request) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	rows, total, err := a.Store.DeploymentRows(r.Context(), repository.DeploymentFilter{UserID: currentUser(r).ID,
		Status: r.URL.Query().Get("status"), Limit: p.PerPage, Offset: p.offset()})
	if err != nil {
		return err
	}
	views, err := a.views(r.Context(), rows)
	if err != nil {
		return err
	}
	return okPage(w, views, p, total)
}

func (a *API) getDeployment(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	return a.writeDeployment(w, r, http.StatusOK, d)
}

func (a *API) writeDeployment(w http.ResponseWriter, r *http.Request, status int, d repository.DeploymentRow) error {
	views, err := a.views(r.Context(), []repository.DeploymentRow{d})
	if err != nil {
		return err
	}
	return ok(w, status, views[0])
}

func (a *API) updateDeployment(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		SiteName string `json:"site_name" validate:"required,min=2,max=120"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.Rename(r.Context(), d.Deployment, strings.TrimSpace(in.SiteName)); err != nil {
		return err
	}
	return a.getDeployment(w, r)
}

// setDomain adds or replaces the custom domain of a site, before or after it
// is published.
func (a *API) setDomain(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		CustomDomain string `json:"custom_domain" validate:"required,max=253"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.SetDomain(r.Context(), d.Deployment, in.CustomDomain); err != nil {
		return err
	}
	return a.getDeployment(w, r)
}

func (a *API) removeDomain(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	if err := a.Deployments.SetDomain(r.Context(), d.Deployment, ""); err != nil {
		return err
	}
	return a.getDeployment(w, r)
}

func (a *API) checkDomainDNS(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	if err := a.Deployments.CheckDomain(r.Context(), d.ID); err != nil {
		return err
	}
	return a.getDeployment(w, r)
}

type clientLog struct {
	ID        int64  `json:"id"`
	Action    string `json:"action"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	CreatedAt int64  `json:"created_at"`
}

func (a *API) deploymentLogs(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	after, err := queryInt(r, "after_id")
	if err != nil {
		return err
	}
	logs, err := a.Store.Logs(r.Context(), d.ID, after, true, 500)
	if err != nil {
		return err
	}
	views := make([]clientLog, len(logs))
	for i, l := range logs {
		views[i] = clientLog{l.ID, l.Action, l.Level, l.Message, l.CreatedAt}
	}
	return ok(w, http.StatusOK, views)
}

// --- Renewals --------------------------------------------------------------

// renew returns the open renewal invoice of a deployment, or of a database that
// was ordered later, and creates it when there is none.
func (a *API) renew(find func(*http.Request) (repository.DeploymentRow, error), database bool) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		d, err := find(r)
		if err != nil {
			return err
		}
		if d.SuspendedMining {
			return domain.E(domain.KindConflict, "suspended_mining", "a payment would not bring this service back")
		}
		order := d.InvoiceID
		if database {
			db, err := a.Store.DatabaseOf(r.Context(), d.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NotFound("database")
			}
			if err != nil {
				return err
			}
			order = &db.InvoiceID
		}
		if order == nil {
			return domain.E(domain.KindConflict, "not_renewable", "this deployment has no order")
		}
		inv, err := a.Billing.Renew(r.Context(), *order)
		if err != nil {
			return err
		}
		return ok(w, http.StatusOK, inv)
	}
}

// --- Upgrades --------------------------------------------------------------

func (a *API) upgrades(database bool) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		d, err := a.ownDeployment(r)
		if err != nil {
			return err
		}
		u, err := a.Billing.Upgrades(r.Context(), d.Deployment, database)
		if err != nil {
			return err
		}
		return ok(w, http.StatusOK, u)
	}
}

func (a *API) upgrade(database bool) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		d, err := a.ownDeployment(r)
		if err != nil {
			return err
		}
		in, err := decode[struct {
			PackageID int64 `json:"package_id" validate:"required"`
		}](w, r)
		if err != nil {
			return err
		}
		inv, err := a.Billing.Upgrade(r.Context(), d.Deployment, database, in.PackageID)
		if err != nil {
			return err
		}
		return ok(w, http.StatusOK, inv)
	}
}

// --- Invoices --------------------------------------------------------------

func (a *API) ownInvoice(r *http.Request) (repository.InvoiceRow, error) {
	id, err := pathID(r)
	if err != nil {
		return repository.InvoiceRow{}, err
	}
	inv, err := a.Store.InvoiceRowByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && inv.UserID != currentUser(r).ID {
		return repository.InvoiceRow{}, domain.NotFound("invoice")
	}
	return inv, err
}

func (a *API) listInvoices(w http.ResponseWriter, r *http.Request) error {
	return a.invoices(w, r, currentUser(r).ID)
}

func (a *API) invoices(w http.ResponseWriter, r *http.Request, userID int64) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	deploymentID, err := queryInt(r, "deployment_id")
	if err != nil {
		return err
	}
	voucherID, err := queryInt(r, "voucher_id")
	if err != nil {
		return err
	}
	sort := r.URL.Query().Get("sort")
	if sort != "" && sort != "paid_at" {
		return domain.E(domain.KindInvalid, "invalid_query", "sort must be paid_at or empty")
	}
	rows, total, err := a.Store.InvoiceRows(r.Context(), repository.InvoiceFilter{UserID: userID, DeploymentID: deploymentID, VoucherID: voucherID,
		Status: r.URL.Query().Get("status"), NewestPayment: sort != "", Limit: p.PerPage, Offset: p.offset()})
	if err != nil {
		return err
	}
	return okPage(w, rows, p, total)
}

func (a *API) getInvoice(w http.ResponseWriter, r *http.Request) error {
	inv, err := a.ownInvoice(r)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, inv)
}

func (a *API) downloadInvoice(w http.ResponseWriter, r *http.Request) error {
	inv, err := a.ownInvoice(r)
	if err != nil {
		return err
	}
	c, buyer := a.Config, inv.Buyer
	if buyer == nil {
		current, err := a.Store.CurrentBuyer(r.Context(), inv.UserID)
		if err != nil {
			return err
		}
		buyer = &current
	}
	pdf, err := invoicepdf.Render(invoicepdf.Data{
		Seller: invoicepdf.Seller{Name: c.InvoiceSellerName, Address: c.InvoiceSellerAddress, NPWP: c.InvoiceSellerNPWP,
			Email: c.InvoiceSellerEmail, Phone: c.InvoiceSellerPhone, Website: domain.CompanyDomain},
		Buyer: *buyer, SiteName: inv.SiteName, Invoice: inv.Invoice, Language: format.Language(currentUser(r).Language),
	}, time.Now())
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="Invoice-`+inv.InvoiceNumber+`.pdf"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(pdf) //nolint:errcheck // the client is gone
	return nil
}

func (a *API) payInvoice(w http.ResponseWriter, r *http.Request) error {
	inv, err := a.ownInvoice(r)
	if err != nil {
		return err
	}
	paid, err := a.Billing.Pay(r.Context(), currentUser(r), inv.Invoice)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, paid)
}

func (a *API) simulatePayment(w http.ResponseWriter, r *http.Request) error {
	inv, err := a.ownInvoice(r)
	if err != nil {
		return err
	}
	if inv.Status != domain.InvoiceUnpaid {
		return domain.E(domain.KindConflict, "invoice_not_payable", "this invoice can no longer be paid")
	}
	id := a.Mock.Pay(inv.InvoiceNumber, inv.AmountIDR)
	if err := a.Billing.HandleNotification(r.Context(), id, inv.InvoiceNumber); err != nil {
		return err
	}
	return a.getInvoice(w, r)
}

// ipaymuWebhook accepts both content types iPaymu can be configured to send.
func (a *API) ipaymuWebhook(w http.ResponseWriter, r *http.Request) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return domain.E(domain.KindInvalid, "invalid_payload", "the payload is too large or unreadable")
	}
	var transactionID, reference string
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind == "application/json" {
		var body struct {
			TransactionID json.RawMessage `json:"trx_id"` // number or string
			Reference     string          `json:"reference_id"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return domain.E(domain.KindInvalid, "invalid_payload", "the payload is not valid JSON")
		}
		transactionID, reference = strings.Trim(string(body.TransactionID), `"`), body.Reference
	} else {
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			return domain.E(domain.KindInvalid, "invalid_payload", "the payload is not a valid form")
		}
		transactionID, reference = form.Get("trx_id"), form.Get("reference_id")
	}
	if err := a.Billing.HandleNotification(r.Context(), transactionID, reference); err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]string{"status": "ok"})
}
