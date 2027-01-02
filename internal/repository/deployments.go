package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// DeploymentRow adds the joined columns that lists and detail views show.
type DeploymentRow struct {
	domain.Deployment
	PackageName   string `db:"package_name"`
	PackageNameEN string `db:"package_name_en"`
	// Features are the limits of the package.
	Features domain.PackageFeatures `db:"features"`
	// PhotoBytes is the size of the photos on a landing page.
	PhotoBytes   int64   `db:"photo_bytes"`
	TemplateName *string `db:"template_name"`
	UserName     string  `db:"user_name"`
	UserEmail    string  `db:"user_email"`
	NodeName     *string `db:"node_name"`
	NodeIP       *string `db:"node_ip"`
	// DomainBought means that CustomDomain was bought here, or is below one that
	// was, and that its DNS is managed here too.
	DomainBought bool `db:"domain_bought"`
	// ComingDomain is a domain that was ordered and does not lead here yet.
	ComingDomain *string `db:"coming_domain"`
	ComingStatus *string `db:"coming_status"`
}

const comingDomain = `FROM domains o WHERE o.deployment_id = d.id AND (o.status IN ('pending_payment','registering') OR o.status = 'active' AND o.attach) ORDER BY o.id DESC LIMIT 1`

const deploymentRows = `SELECT d.*, p.name AS package_name, p.name_en AS package_name_en, p.features, t.name AS template_name, u.name AS user_name, u.email AS user_email,
	n.name AS node_name, n.ip_address AS node_ip,
	(SELECT CAST(COALESCE(SUM(f.size_bytes), 0) AS SIGNED) FROM site_photos f WHERE f.deployment_id = d.id) AS photo_bytes,
	EXISTS (SELECT 1 FROM domains o WHERE o.user_id = d.user_id AND o.status = 'active' AND o.nameservers = '' AND (d.custom_domain = o.live_name OR d.custom_domain LIKE CONCAT('%.', o.live_name))) AS domain_bought,
	(SELECT o.name ` + comingDomain + `) AS coming_domain, (SELECT o.status ` + comingDomain + `) AS coming_status
	FROM deployments d
	JOIN packages p ON p.id = d.package_id
	JOIN users u ON u.id = d.user_id
	LEFT JOIN site_templates t ON t.id = d.template_id
	LEFT JOIN vps_nodes n ON n.id = d.vps_node_id`

func (s *Store) CreateDeployment(ctx context.Context, d *domain.Deployment) (err error) {
	d.CreatedAt = Now()
	d.UpdatedAt = d.CreatedAt
	d.ID, err = s.insert(ctx, `INSERT INTO deployments
		(user_id, package_id, invoice_id, site_name, subdomain, custom_domain, template_type, template_id, content, repo_or_image, github_repo_id, git_branch, upload_id, container_port, status, ssl_status, created_at, updated_at)
		VALUES (:user_id, :package_id, :invoice_id, :site_name, :subdomain, :custom_domain, :template_type, :template_id, :content, :repo_or_image, :github_repo_id, :git_branch, :upload_id, :container_port, :status, :ssl_status, :created_at, :updated_at)`, d)
	return err
}

func (s *Store) DeploymentByID(ctx context.Context, id int64) (d domain.Deployment, err error) {
	return d, s.get(ctx, &d, `SELECT * FROM deployments WHERE id = ?`, id)
}

// LockDeployment must run inside InTx.
func (s *Store) LockDeployment(ctx context.Context, id int64) (d domain.Deployment, err error) {
	return d, s.get(ctx, &d, `SELECT * FROM deployments WHERE id = ? FOR UPDATE`, id)
}

func (s *Store) DeploymentRowByID(ctx context.Context, id int64) (d DeploymentRow, err error) {
	return d, s.get(ctx, &d, deploymentRows+` WHERE d.id = ?`, id)
}

type DeploymentFilter struct {
	UserID, NodeID int64
	Status, Query  string
	Limit, Offset  int
}

func (s *Store) DeploymentRows(ctx context.Context, f DeploymentFilter) ([]DeploymentRow, int, error) {
	where, args := " WHERE 1 = 1", []any{}
	if f.UserID != 0 {
		where, args = where+" AND d.user_id = ?", append(args, f.UserID)
	}
	if f.NodeID != 0 {
		where, args = where+" AND d.vps_node_id = ?", append(args, f.NodeID)
	}
	if f.Status != "" {
		where, args = where+" AND d.status = ?", append(args, f.Status)
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		where += " AND (d.site_name LIKE ? OR d.subdomain LIKE ? OR d.custom_domain LIKE ? OR u.email LIKE ?)"
		args = append(args, like, like, like, like)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*) FROM deployments d JOIN users u ON u.id = d.user_id`+where, args...); err != nil {
		return nil, 0, err
	}
	out := []DeploymentRow{}
	err := s.list(ctx, &out, deploymentRows+where+` ORDER BY d.id DESC LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	return out, total, err
}

func escapeLike(q string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
}

// SetDeploymentInvoice links a new service to the order that pays for it.
func (s *Store) SetDeploymentInvoice(ctx context.Context, id, invoiceID int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET invoice_id = ? WHERE id = ?`, invoiceID, id)
	return err
}

func (s *Store) DeploymentsByInvoice(ctx context.Context, invoiceID int64) (out []domain.Deployment, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM deployments WHERE invoice_id = ? ORDER BY id FOR UPDATE`, invoiceID)
}

// DeploymentsOfOrder is DeploymentsByInvoice without the lock.
func (s *Store) DeploymentsOfOrder(ctx context.Context, invoiceID int64) (out []domain.Deployment, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM deployments WHERE invoice_id = ? ORDER BY id`, invoiceID)
}

// SaveApp stores where a client's application comes from and its settings.
func (s *Store) SaveApp(ctx context.Context, d domain.Deployment) error {
	_, err := s.exec(ctx, `UPDATE deployments SET template_type = ?, repo_or_image = ?, github_repo_id = ?, git_branch = ?,
		pushed_commit = ?, git_commit = ?, git_commit_message = ?, upload_id = ?, container_port = ?, encrypted_env = ?, storage_folders = ?, updated_at = ?
		WHERE id = ?`, d.TemplateType, d.RepoOrImage, d.GitHubRepoID, d.GitBranch, d.PushedCommit, d.GitCommit, d.GitCommitMessage, d.UploadID, d.ContainerPort, d.EncryptedEnv, d.StorageFolders, Now(), d.ID)
	return err
}

func (s *Store) SubdomainTaken(ctx context.Context, name string) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM deployments WHERE subdomain = ?)`, name)
}

type PublishedSubdomain struct {
	ID        int64  `db:"id"`
	Subdomain string `db:"subdomain"`
	NodeIP    string `db:"node_ip"`
}

// PublishedSubdomains lists the free subdomains that must resolve. Suspended
// sites count, because they show a notice.
func (s *Store) PublishedSubdomains(ctx context.Context) (out []PublishedSubdomain, err error) {
	return out, s.list(ctx, &out, `SELECT d.id, d.subdomain, n.ip_address AS node_ip FROM deployments d JOIN vps_nodes n ON n.id = d.vps_node_id
		WHERE d.subdomain IS NOT NULL AND d.status IN ('active', 'suspended') ORDER BY d.id`)
}

// SetDomain replaces the custom domain; nil removes it. It reports whether the
// deployment was in a state that allows it.
func (s *Store) SetDomain(ctx context.Context, id int64, name *string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments SET hosts_stale = hosts_stale OR domain_state = 'connected', custom_domain = ?,
		domain_www = EXISTS (SELECT 1 FROM domains o WHERE o.live_name = ? AND o.user_id = deployments.user_id AND o.status = 'active'),
		domain_state = 'unchecked', domain_checked_at = NULL, updated_at = ?
		WHERE id = ? AND status IN ('pending_payment', 'active', 'failed')`, name, name, Now(), id)
	return n > 0, err
}

// ReleaseDomain takes a custom domain from the deployment that holds it. It
// must run inside InTx, and returns 0 when nobody holds it.
func (s *Store) ReleaseDomain(ctx context.Context, name string) (id int64, err error) {
	err = s.get(ctx, &id, `SELECT id FROM deployments WHERE custom_domain = ? FOR UPDATE`, name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	_, err = s.exec(ctx, `UPDATE deployments SET hosts_stale = hosts_stale OR domain_state = 'connected', custom_domain = NULL, domain_www = FALSE,
		domain_state = 'unchecked', domain_checked_at = NULL, updated_at = ? WHERE id = ?`, Now(), id)
	return id, err
}

// ZoneUsedByOther reports whether another client has a connected domain that is
// zone itself or a name below it.
func (s *Store) ZoneUsedByOther(ctx context.Context, zone string, userID int64) (used bool, err error) {
	return used, s.get(ctx, &used, `SELECT EXISTS(SELECT 1 FROM deployments WHERE user_id <> ? AND domain_state = 'connected'
		AND (custom_domain = ? OR custom_domain LIKE CONCAT('%.', ?)))`, userID, zone, zone)
}

// SetDomainState saves a DNS check and reports whether the state changed. The
// hostnames to serve, and so the certificate, change with "connected".
func (s *Store) SetDomainState(ctx context.Context, id int64, name, state string) (changed bool, err error) {
	n, err := s.exec(ctx, `UPDATE deployments SET ssl_status = IF(? = 'connected', 'pending', ssl_status),
		hosts_stale = hosts_stale OR domain_state = 'connected' OR ? = 'connected', domain_state = ?, domain_checked_at = ?, updated_at = ?
		WHERE id = ? AND custom_domain = ? AND domain_state <> ?`, state, state, state, Now(), Now(), id, name, state)
	if err != nil || n > 0 {
		return n > 0, err
	}
	_, err = s.exec(ctx, `UPDATE deployments SET domain_checked_at = ? WHERE id = ? AND custom_domain = ?`, Now(), id, name)
	return false, err
}

// HostsPublished records that the node serves the hostnames of d, unless they
// changed again in the meantime.
func (s *Store) HostsPublished(ctx context.Context, d domain.Deployment) error {
	_, err := s.exec(ctx, `UPDATE deployments SET hosts_stale = FALSE WHERE id = ? AND custom_domain <=> ?
		AND (domain_state = 'connected') = ?`, d.ID, d.CustomDomain, d.DomainState == domain.DomainConnected)
	return err
}

// DomainsToSync lists deployments whose node has old hostnames, and domains
// that are due for a DNS check. The checks thin out from every minute to every
// hour, the longer a domain has been waiting.
func (s *Store) DomainsToSync(ctx context.Context) (ids []int64, err error) {
	now := Now()
	return ids, s.list(ctx, &ids, `SELECT id FROM deployments
		WHERE hosts_stale AND status IN ('active', 'suspended')
		OR status = 'active' AND custom_domain IS NOT NULL AND domain_state <> 'connected' AND (domain_checked_at IS NULL
			OR domain_checked_at <= ? - LEAST(3600000, GREATEST(55000, (? - updated_at) DIV 10)))
		ORDER BY hosts_stale DESC, domain_checked_at LIMIT 100`, now, now)
}

// Transition is a compare-and-set on status. Only one caller can win it. A
// deployment that starts includes whatever was pushed before.
func (s *Store) Transition(ctx context.Context, id int64, from, to domain.DeploymentStatus) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments SET status = ?, pushed_commit = IF(? = 'provisioning', NULL, pushed_commit), updated_at = ?
		WHERE id = ? AND status = ?`, to, to, Now(), id, from)
	return n > 0, err
}

func (s *Store) SetDeploymentNodes(ctx context.Context, id int64, node, previous *int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET vps_node_id = ?, previous_node_id = ?, updated_at = ? WHERE id = ?`, node, previous, Now(), id)
	return err
}

func (s *Store) SetExpiry(ctx context.Context, id, expiresAt int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET expires_at = ? WHERE id = ?`, expiresAt, id)
	return err
}

func (s *Store) RenameSite(ctx context.Context, id int64, name string) error {
	_, err := s.exec(ctx, `UPDATE deployments SET site_name = ?, updated_at = ? WHERE id = ?`, name, Now(), id)
	return err
}

func (s *Store) SaveContent(ctx context.Context, id int64, c domain.Content) error {
	_, err := s.exec(ctx, `UPDATE deployments SET content = ?, updated_at = ? WHERE id = ?`, c, Now(), id)
	return err
}

func (s *Store) MarkDeployed(ctx context.Context, id int64, ssl string) error {
	now := Now()
	_, err := s.exec(ctx, `UPDATE deployments SET status = 'active', ssl_status = ?, deployed_at = ?, updated_at = ?,
		update_error = NULL, update_state = IF(update_state = 'failed', 'none', update_state)
		WHERE id = ? AND status = 'provisioning'`, ssl, now, now, id)
	return err
}

func (s *Store) SetSSLStatus(ctx context.Context, id int64, ssl string) error {
	_, err := s.exec(ctx, `UPDATE deployments SET ssl_status = ?, updated_at = ? WHERE id = ?`, ssl, Now(), id)
	return err
}

// ReleaseHostname cancels an unpaid order and frees its names for others.
func (s *Store) ReleaseHostname(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET status = 'cancelled', subdomain = NULL, custom_domain = NULL, vps_node_id = NULL,
		updated_at = ? WHERE id = ? AND status = 'pending_payment'`, Now(), id)
	return err
}

func (s *Store) QueuedDeployments(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT id FROM deployments WHERE status = 'queued' ORDER BY updated_at LIMIT 100`)
}

// RequeueInterrupted recovers work a previous process did not finish, also an
// upgrade that was paid but not deployed.
func (s *Store) RequeueInterrupted(ctx context.Context) (int64, error) {
	if _, err := s.exec(ctx, `UPDATE deployments SET update_state = 'queued' WHERE update_state = 'running'`); err != nil {
		return 0, err
	}
	return s.exec(ctx, `UPDATE deployments SET status = 'queued', updated_at = ?
		WHERE status = 'provisioning' OR status = 'active' AND resized_from IS NOT NULL`, Now())
}

func (s *Store) AwaitingSSL(ctx context.Context) ([]DeploymentRow, error) {
	out := []DeploymentRow{}
	return out, s.list(ctx, &out, deploymentRows+` WHERE d.status = 'active' AND d.ssl_status <> 'active' ORDER BY d.updated_at LIMIT 50`)
}

func (s *Store) AddLog(ctx context.Context, l *domain.DeploymentLog) (err error) {
	l.CreatedAt = Now()
	l.ID, err = s.insert(ctx, `INSERT INTO deployment_logs (deployment_id, vps_node_id, action, level, message, is_client_visible, created_at)
		VALUES (:deployment_id, :vps_node_id, :action, :level, :message, :is_client_visible, :created_at)`, l)
	return err
}

// Logs returns entries after a cursor, oldest first.
func (s *Store) Logs(ctx context.Context, deploymentID, afterID int64, clientOnly bool, limit int) ([]domain.DeploymentLog, error) {
	out := []domain.DeploymentLog{}
	return out, s.list(ctx, &out, `SELECT * FROM deployment_logs
		WHERE deployment_id = ? AND id > ? AND (is_client_visible OR NOT ?) ORDER BY id LIMIT ?`,
		deploymentID, afterID, clientOnly, limit)
}

type Overview struct {
	Deployments    map[string]int `json:"deployments"`
	Nodes          map[string]int `json:"nodes"`
	Invoices       map[string]int `json:"invoices"`
	Clients        int            `json:"clients"`
	PaidRevenueIDR int64          `json:"paid_revenue_idr"`
}

func (s *Store) Overview(ctx context.Context) (o Overview, err error) {
	for _, t := range []struct {
		dst   *map[string]int
		query string
	}{
		{&o.Deployments, `SELECT status, COUNT(*) AS n FROM deployments GROUP BY status`},
		{&o.Nodes, `SELECT status, COUNT(*) AS n FROM vps_nodes GROUP BY status`},
		{&o.Invoices, `SELECT status, COUNT(*) AS n FROM invoices GROUP BY status`},
	} {
		var rows []struct {
			Status string `db:"status"`
			N      int    `db:"n"`
		}
		if err = s.list(ctx, &rows, t.query); err != nil {
			return o, err
		}
		*t.dst = map[string]int{}
		for _, r := range rows {
			(*t.dst)[r.Status] = r.N
		}
	}
	if err = s.get(ctx, &o.Clients, `SELECT COUNT(*) FROM users WHERE role = 'client'`); err != nil {
		return o, err
	}
	return o, s.get(ctx, &o.PaidRevenueIDR, `SELECT CAST(COALESCE(SUM(amount_idr), 0) AS SIGNED) FROM invoices WHERE status = 'paid'`)
}

// MonitoredSites lists the services that run on a node, or were stopped there.
// nodeID 0 means every node.
func (s *Store) MonitoredSites(ctx context.Context, nodeID int64) ([]DeploymentRow, error) {
	out := []DeploymentRow{}
	return out, s.list(ctx, &out, deploymentRows+` WHERE d.vps_node_id IS NOT NULL AND d.deployed_at IS NOT NULL
		AND d.status <> 'cancelled' AND (? = 0 OR d.vps_node_id = ?) ORDER BY d.id`, nodeID, nodeID)
}
