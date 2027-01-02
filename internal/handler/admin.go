package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

func (a *API) adminOverview(w http.ResponseWriter, r *http.Request) error {
	o, err := a.Store.Overview(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, o)
}

// --- Nodes -----------------------------------------------------------------

// nodeView has no field for the credential, encrypted or not.
type nodeView struct {
	ID                 int64             `json:"id"`
	Name               string            `json:"name"`
	Provider           string            `json:"provider"`
	Region             string            `json:"region"`
	IPAddress          string            `json:"ip_address"`
	SSHPort            int               `json:"ssh_port"`
	SSHUser            string            `json:"ssh_user"`
	AuthType           string            `json:"auth_type"`
	HasCredential      bool              `json:"has_credential"`
	HostKeyFingerprint *string           `json:"host_key_fingerprint"`
	MaxDeployments     int               `json:"max_deployments"`
	CurrentDeployments int               `json:"current_deployments"`
	CPUCores           int               `json:"cpu_cores"`
	RAMMB              int               `json:"ram_mb"`
	DiskGB             int               `json:"disk_gb"`
	Status             string            `json:"status"`
	SetupStatus        string            `json:"setup_status"`
	SetupError         string            `json:"setup_error"`
	IsPrepared         bool              `json:"is_prepared"`
	Tags               domain.StringList `json:"tags"`
	LastCheckedAt      *int64            `json:"last_checked_at"`
	CreatedAt          int64             `json:"created_at"`
	UpdatedAt          int64             `json:"updated_at"`
}

func viewNode(n domain.Node) nodeView {
	v := nodeView{ID: n.ID, Name: n.Name, Provider: n.Provider, Region: n.Region, IPAddress: n.IPAddress, SSHPort: n.SSHPort,
		SSHUser: n.SSHUser, AuthType: n.AuthType, HasCredential: n.EncryptedCredential != "", MaxDeployments: n.MaxDeployments,
		CurrentDeployments: n.CurrentDeployments, CPUCores: n.CPUCores, RAMMB: n.RAMMB, DiskGB: n.DiskGB, Status: n.Status, Tags: n.Tags,
		SetupStatus: n.SetupStatus, SetupError: n.SetupError, IsPrepared: n.IsPrepared,
		LastCheckedAt: n.LastCheckedAt, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt}
	if n.SSHHostKey != nil {
		if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(*n.SSHHostKey)); err == nil {
			fingerprint := ssh.FingerprintSHA256(key)
			v.HostKeyFingerprint = &fingerprint
		}
	}
	return v
}

func (a *API) adminListNodes(w http.ResponseWriter, r *http.Request) error {
	nodes, err := a.Store.Nodes(r.Context())
	if err != nil {
		return err
	}
	views := make([]nodeView, len(nodes))
	for i, n := range nodes {
		views[i] = viewNode(n)
	}
	return ok(w, http.StatusOK, views)
}

func (a *API) adminCreateNode(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.NodeInput](w, r)
	if err != nil {
		return err
	}
	n, err := a.Nodes.Create(r.Context(), in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusCreated, viewNode(n))
}

func (a *API) adminGetNode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	n, err := a.Nodes.Get(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, viewNode(n))
}

func (a *API) adminUpdateNode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[service.NodeInput](w, r)
	if err != nil {
		return err
	}
	n, err := a.Nodes.Update(r.Context(), id, in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, viewNode(n))
}

func (a *API) adminDeleteNode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Nodes.Delete(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) adminTestNode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	result, err := a.Nodes.Test(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, result)
}

type evacuationView struct {
	// Services still need the node. None are left when it can be switched off.
	Services []evacuationItem `json:"services"`
	// Started and NoRoom are only set by the request that starts the moves.
	Started int `json:"started"`
	NoRoom  int `json:"no_room"`
}

type evacuationItem struct {
	ID       int64                   `json:"id"`
	SiteName string                  `json:"site_name"`
	Host     string                  `json:"host"`
	Status   domain.DeploymentStatus `json:"status"`
	State    string                  `json:"state"`
	Move     *moveView               `json:"move"`
}

func (a *API) writeEvacuation(w http.ResponseWriter, r *http.Request, status int, nodeID int64, started, noRoom int) error {
	items, err := a.Deployments.Evacuation(r.Context(), nodeID)
	if err != nil {
		return err
	}
	view := evacuationView{Services: make([]evacuationItem, len(items)), Started: started, NoRoom: noRoom}
	for i, item := range items {
		v := evacuationItem{ID: item.ID, SiteName: item.SiteName, Status: item.Status, State: item.State}
		if hosts := service.Hosts(item.Deployment, a.Deployments.SitesDomain); len(hosts) > 0 {
			v.Host = hosts[0]
		}
		if item.Move != nil {
			v.Move = newMoveView(*item.Move)
		}
		view.Services[i] = v
	}
	return ok(w, status, view)
}

func (a *API) adminEvacuation(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return a.writeEvacuation(w, r, http.StatusOK, id, 0, 0)
}

func (a *API) adminEvacuate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		// ToNodeID is null to spread the services over the nodes with the right tags.
		ToNodeID       *int64 `json:"to_node_id"`
		AllowLongPause bool   `json:"allow_long_pause"`
	}](w, r)
	if err != nil {
		return err
	}
	started, noRoom, err := a.Deployments.Evacuate(r.Context(), id, currentUser(r).ID, in.ToNodeID, in.AllowLongPause)
	if err != nil {
		return err
	}
	return a.writeEvacuation(w, r, http.StatusAccepted, id, started, noRoom)
}

func (a *API) adminChangeEvacuation(change func(ctx context.Context, nodeID int64) error) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if err := change(r.Context(), id); err != nil {
			return err
		}
		return a.writeEvacuation(w, r, http.StatusAccepted, id, 0, 0)
	}
}

// --- Deployments -----------------------------------------------------------

type adminDeploymentView struct {
	deploymentView
	UserID         int64   `json:"user_id"`
	UserName       string  `json:"user_name"`
	UserEmail      string  `json:"user_email"`
	NodeID         *int64  `json:"vps_node_id"`
	NodeName       *string `json:"node_name"`
	NodeIP         *string `json:"node_ip"`
	PreviousNodeID *int64  `json:"previous_node_id"`
	// Move is the latest one, also when it is over.
	Move *moveView `json:"move"`
}

type moveView struct {
	ID              int64   `json:"id"`
	Status          string  `json:"status"`
	FromNodeID      *int64  `json:"from_node_id"`
	FromNodeName    *string `json:"from_node_name"`
	FromNodeIP      *string `json:"from_node_ip"`
	ToNodeID        *int64  `json:"to_node_id"`
	ToNodeName      *string `json:"to_node_name"`
	ToNodeIP        *string `json:"to_node_ip"`
	AllowLongPause  bool    `json:"allow_long_pause"`
	CancelRequested bool    `json:"cancel_requested"`
	FinishRequested bool    `json:"finish_requested"`
	DomainOnOld     bool    `json:"domain_on_old"`
	ErrorCode       string  `json:"error_code"`
	Error           string  `json:"error"`
	SizeMB          *int    `json:"size_mb"`
	EstimateMS      *int64  `json:"estimate_ms"`
	PauseMS         *int64  `json:"pause_ms"`
	StartedAt       *int64  `json:"started_at"`
	SwitchedAt      *int64  `json:"switched_at"`
	KeepUntil       *int64  `json:"keep_until"`
	FinishedAt      *int64  `json:"finished_at"`
	CreatedAt       int64   `json:"created_at"`
}

func newMoveView(m repository.MoveRow) *moveView {
	return &moveView{ID: m.ID, Status: m.Status, FromNodeID: m.FromNodeID, FromNodeName: m.FromName, FromNodeIP: m.FromIP,
		ToNodeID: m.ToNodeID, ToNodeName: m.ToName, ToNodeIP: m.ToIP, AllowLongPause: m.AllowLongPause, CancelRequested: m.CancelRequested,
		FinishRequested: m.FinishRequested, DomainOnOld: m.DomainOnOld, ErrorCode: m.ErrorCode, Error: m.Error, SizeMB: m.SizeMB,
		EstimateMS: m.EstimateMS, PauseMS: m.PauseMS, StartedAt: m.StartedAt, SwitchedAt: m.SwitchedAt, KeepUntil: m.KeepUntil,
		FinishedAt: m.FinishedAt, CreatedAt: m.CreatedAt}
}

func (a *API) adminViews(ctx context.Context, rows []repository.DeploymentRow) ([]adminDeploymentView, error) {
	views, err := a.views(ctx, rows)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(rows))
	for i, d := range rows {
		ids[i] = d.ID
	}
	moves, err := a.Store.LatestMoves(ctx, ids)
	out := make([]adminDeploymentView, len(views))
	for i, v := range views {
		d := rows[i]
		out[i] = adminDeploymentView{v, d.UserID, d.UserName, d.UserEmail, d.NodeID, d.NodeName, d.NodeIP, d.PreviousNodeID, nil}
		if m, found := moves[d.ID]; found {
			out[i].Move = newMoveView(m)
		}
	}
	return out, err
}

func (a *API) adminListDeployments(w http.ResponseWriter, r *http.Request) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	nodeID, err := queryInt(r, "node_id")
	if err != nil {
		return err
	}
	userID, err := queryInt(r, "user_id")
	if err != nil {
		return err
	}
	q := r.URL.Query()
	rows, total, err := a.Store.DeploymentRows(r.Context(), repository.DeploymentFilter{UserID: userID, NodeID: nodeID,
		Status: q.Get("status"), Query: strings.TrimSpace(q.Get("q")), Limit: p.PerPage, Offset: p.offset()})
	if err != nil {
		return err
	}
	views, err := a.adminViews(r.Context(), rows)
	if err != nil {
		return err
	}
	return okPage(w, views, p, total)
}

func (a *API) writeAdminDeployment(w http.ResponseWriter, r *http.Request, status int) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := a.Store.DeploymentRowByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("deployment")
	}
	if err != nil {
		return err
	}
	views, err := a.adminViews(r.Context(), []repository.DeploymentRow{d})
	if err != nil {
		return err
	}
	return ok(w, status, views[0])
}

func (a *API) anyDeployment(r *http.Request) (repository.DeploymentRow, error) {
	id, err := pathID(r)
	if err != nil {
		return repository.DeploymentRow{}, err
	}
	d, err := a.Store.DeploymentRowByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.NotFound("deployment")
	}
	return d, err
}

func (a *API) adminGetDeployment(w http.ResponseWriter, r *http.Request) error {
	return a.writeAdminDeployment(w, r, http.StatusOK)
}

func (a *API) adminDeploymentLogs(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	after, err := queryInt(r, "after_id")
	if err != nil {
		return err
	}
	logs, err := a.Store.Logs(r.Context(), id, after, false, 500)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, logs)
}

func (a *API) adminAssignNode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		NodeID int64 `json:"node_id" validate:"required"`
		// AllowLongPause also moves a database that takes minutes to copy.
		AllowLongPause bool `json:"allow_long_pause"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.AssignNode(r.Context(), id, in.NodeID, currentUser(r).ID, in.AllowLongPause); err != nil {
		return err
	}
	return a.writeAdminDeployment(w, r, http.StatusOK)
}

// adminMove changes the open move of a deployment.
func (a *API) adminMove(change func(ctx context.Context, deploymentID int64) error) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if err := change(r.Context(), id); err != nil {
			return err
		}
		return a.writeAdminDeployment(w, r, http.StatusAccepted)
	}
}

func (a *API) adminProvision(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Deployments.Provision(r.Context(), id); err != nil {
		return err
	}
	return a.writeAdminDeployment(w, r, http.StatusAccepted)
}

func (a *API) adminAction(action string) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if err := a.Deployments.Request(r.Context(), id, action); err != nil {
			return err
		}
		return a.writeAdminDeployment(w, r, http.StatusAccepted)
	}
}

// --- Packages --------------------------------------------------------------

type packageInput struct {
	Product         string                 `json:"product" validate:"required,oneof=landing_page backend database bundle"`
	Slug            string                 `json:"slug" validate:"required,max=60"`
	Name            string                 `json:"name" validate:"required,max=120"`
	NameEN          string                 `json:"name_en" validate:"max=120"`
	Description     string                 `json:"description" validate:"max=500"`
	DescriptionEN   string                 `json:"description_en" validate:"max=500"`
	PriceMonthlyIDR int64                  `json:"price_monthly_idr" validate:"required,gte=1000,lte=1000000000"`
	PriceYearlyIDR  int64                  `json:"price_yearly_idr" validate:"required,gte=1000,lte=10000000000"`
	Features        domain.PackageFeatures `json:"features"`
	Bundle          *domain.Bundle         `json:"bundle"`
	TargetNodeTag   string                 `json:"target_node_tag" validate:"max=60"`
	IsActive        *bool                  `json:"is_active" validate:"required"`
}

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// checkProduct makes sure a package describes something that can be deployed.
func (a *API) checkProduct(ctx context.Context, id int64, in packageInput) error {
	if id != 0 {
		current, err := a.Store.PackageByID(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("package")
		}
		if err != nil {
			return err
		}
		if current.Product != in.Product {
			return domain.E(domain.KindConflict, "product_fixed", "the product of a package cannot change")
		}
	}
	if in.Product != domain.ProductBundle {
		if in.Bundle != nil {
			return domain.E(domain.KindInvalid, "invalid_bundle", "only a bundle contains other packages")
		}
		f := in.Features
		minRAM := 64
		if in.Product == domain.ProductDatabase {
			// Every size offers every engine, and MySQL 8.4 does not start reliably with less.
			minRAM = 512
		}
		if f.StorageGB < 0.1 {
			return domain.E(domain.KindInvalid, "storage_required", "every product needs at least 0.1 GB of storage")
		}
		if f.RAMMB < minRAM || f.CPU < 0.1 {
			return domain.E(domain.KindInvalid, "limits_too_low", "this product needs at least %d MB RAM and 0.1 CPU", minRAM)
		}
		return nil
	}
	if in.Bundle == nil {
		return domain.E(domain.KindInvalid, "invalid_bundle", "a bundle needs a landing page, a backend and a database package")
	}
	for product, part := range map[string]int64{domain.ProductLandingPage: in.Bundle.LandingPageID,
		domain.ProductBackend: in.Bundle.BackendID, domain.ProductDatabase: in.Bundle.DatabaseID} {
		p, err := a.Store.PackageByID(ctx, part)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err != nil || p.Product != product {
			return domain.E(domain.KindInvalid, "invalid_bundle", "package %d is not a %s", part, product)
		}
	}
	return nil
}

func (a *API) savePackage(w http.ResponseWriter, r *http.Request, id int64) error {
	in, err := decode[packageInput](w, r)
	if err != nil {
		return err
	}
	if !slugPattern.MatchString(in.Slug) || in.TargetNodeTag != "" && !slugPattern.MatchString(in.TargetNodeTag) {
		return domain.E(domain.KindInvalid, "invalid_slug", "slug and target_node_tag may only use a-z, 0-9 and hyphens")
	}
	if err := a.checkProduct(r.Context(), id, in); err != nil {
		return err
	}
	p := domain.Package{ID: id, Product: in.Product, Bundle: in.Bundle, Slug: in.Slug, Name: in.Name, NameEN: in.NameEN,
		Description: in.Description, DescriptionEN: in.DescriptionEN, PriceMonthlyIDR: in.PriceMonthlyIDR,
		PriceYearlyIDR: in.PriceYearlyIDR, Features: in.Features, TargetNodeTag: in.TargetNodeTag, IsActive: *in.IsActive}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
		err = a.Store.CreatePackage(r.Context(), &p)
	} else {
		err = a.Store.InTx(r.Context(), func(tx *repository.Store) error { return tx.UpdatePackage(r.Context(), &p) })
	}
	if repository.IsDuplicate(err) {
		return domain.E(domain.KindConflict, "slug_taken", "another package already uses this slug")
	}
	if err != nil {
		return err
	}
	a.Deployments.RecheckFiles()
	saved, err := a.Store.PackageByID(r.Context(), p.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("package")
	}
	if err != nil {
		return err
	}
	return ok(w, status, saved)
}

func (a *API) adminListPackages(w http.ResponseWriter, r *http.Request) error {
	list, err := a.Store.Packages(r.Context(), false)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

func (a *API) adminCreatePackage(w http.ResponseWriter, r *http.Request) error {
	return a.savePackage(w, r, 0)
}

func (a *API) adminUpdatePackage(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return a.savePackage(w, r, id)
}

// --- Invoices --------------------------------------------------------------

func (a *API) adminListInvoices(w http.ResponseWriter, r *http.Request) error {
	userID, err := queryInt(r, "user_id")
	if err != nil {
		return err
	}
	return a.invoices(w, r, userID)
}

func (a *API) writeInvoice(w http.ResponseWriter, r *http.Request, id int64) error {
	inv, err := a.Store.InvoiceRowByID(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, inv)
}

func (a *API) adminMarkPaid(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Note string `json:"note" validate:"required,min=3,max=180"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Billing.MarkPaid(r.Context(), id, in.Note); err != nil {
		return err
	}
	return a.writeInvoice(w, r, id)
}

func (a *API) adminCancelInvoice(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Billing.Cancel(r.Context(), id); err != nil {
		return err
	}
	return a.writeInvoice(w, r, id)
}
