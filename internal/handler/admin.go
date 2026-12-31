package handler

import (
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
	Tags               domain.StringList `json:"tags"`
	LastCheckedAt      *int64            `json:"last_checked_at"`
	CreatedAt          int64             `json:"created_at"`
	UpdatedAt          int64             `json:"updated_at"`
}

func viewNode(n domain.Node) nodeView {
	v := nodeView{ID: n.ID, Name: n.Name, Provider: n.Provider, Region: n.Region, IPAddress: n.IPAddress, SSHPort: n.SSHPort,
		SSHUser: n.SSHUser, AuthType: n.AuthType, HasCredential: n.EncryptedCredential != "", MaxDeployments: n.MaxDeployments,
		CurrentDeployments: n.CurrentDeployments, CPUCores: n.CPUCores, RAMMB: n.RAMMB, DiskGB: n.DiskGB, Status: n.Status, Tags: n.Tags,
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
}

func (a *API) adminView(d repository.DeploymentRow) adminDeploymentView {
	return adminDeploymentView{a.view(d), d.UserID, d.UserName, d.UserEmail, d.NodeID, d.NodeName, d.NodeIP, d.PreviousNodeID}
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
	views := make([]adminDeploymentView, len(rows))
	for i, d := range rows {
		views[i] = a.adminView(d)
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
	return ok(w, status, a.adminView(d))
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
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.AssignNode(r.Context(), id, in.NodeID); err != nil {
		return err
	}
	return a.writeAdminDeployment(w, r, http.StatusOK)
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
	Slug            string                 `json:"slug" validate:"required,max=60"`
	Name            string                 `json:"name" validate:"required,max=120"`
	Description     string                 `json:"description" validate:"max=500"`
	PriceMonthlyIDR int64                  `json:"price_monthly_idr" validate:"required,gte=1000,lte=1000000000"`
	PriceYearlyIDR  int64                  `json:"price_yearly_idr" validate:"required,gte=1000,lte=10000000000"`
	Features        domain.PackageFeatures `json:"features"`
	TargetNodeTag   string                 `json:"target_node_tag" validate:"max=60"`
	IsActive        *bool                  `json:"is_active" validate:"required"`
}

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func (a *API) savePackage(w http.ResponseWriter, r *http.Request, id int64) error {
	in, err := decode[packageInput](w, r)
	if err != nil {
		return err
	}
	if !slugPattern.MatchString(in.Slug) || in.TargetNodeTag != "" && !slugPattern.MatchString(in.TargetNodeTag) {
		return domain.E(domain.KindInvalid, "invalid_slug", "slug and target_node_tag may only use a-z, 0-9 and hyphens")
	}
	p := domain.Package{ID: id, Slug: in.Slug, Name: in.Name, Description: in.Description, PriceMonthlyIDR: in.PriceMonthlyIDR,
		PriceYearlyIDR: in.PriceYearlyIDR, Features: in.Features, TargetNodeTag: in.TargetNodeTag, IsActive: *in.IsActive}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
		err = a.Store.CreatePackage(r.Context(), &p)
	} else {
		err = a.Store.UpdatePackage(r.Context(), &p)
	}
	if repository.IsDuplicate(err) {
		return domain.E(domain.KindConflict, "slug_taken", "another package already uses this slug")
	}
	if err != nil {
		return err
	}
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
