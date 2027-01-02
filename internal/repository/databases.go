package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// DatabaseRow adds the package columns that views and storage checks need.
type DatabaseRow struct {
	domain.ClientDatabase
	PackageName   string                 `db:"package_name"`
	PackageNameEN string                 `db:"package_name_en"`
	Features      domain.PackageFeatures `db:"features"`
}

// LimitMB is the storage of the package now, and never less than it was when the
// client paid for it.
func (d DatabaseRow) LimitMB() int {
	limit := domain.StorageMB(max(d.StorageGB, d.Features.StorageGB))
	if d.Engine == domain.EngineValkey {
		limit = min(limit, domain.ValkeyMaxMemoryMB(d.Features.RAMMB))
	}
	return limit
}

const databaseRows = `SELECT b.*, p.name AS package_name, p.name_en AS package_name_en, p.features FROM client_databases b JOIN packages p ON p.id = b.package_id`

func (s *Store) CreateDatabase(ctx context.Context, d *domain.ClientDatabase) (err error) {
	d.CreatedAt = Now()
	d.UpdatedAt = d.CreatedAt
	d.ID, err = s.insert(ctx, `INSERT INTO client_databases
		(deployment_id, package_id, invoice_id, engine, storage_gb, status, encrypted_password, encrypted_root_password, backup_days,
		 public_port, tls_ca, tls_certificate, encrypted_tls_key, created_at, updated_at)
		VALUES (:deployment_id, :package_id, :invoice_id, :engine, (SELECT COALESCE(CAST(features->>'$.storage_gb' AS DECIMAL(9,3)), 0) FROM packages WHERE id = :package_id),
		 :status, :encrypted_password, :encrypted_root_password, :backup_days,
		 :public_port, :tls_ca, :tls_certificate, :encrypted_tls_key, :created_at, :updated_at)`, d)
	return err
}

// DatabaseOf returns the backend's database, leaving cancelled orders out.
func (s *Store) DatabaseOf(ctx context.Context, deploymentID int64) (d DatabaseRow, err error) {
	return d, s.get(ctx, &d, databaseRows+` WHERE b.live_deployment_id = ?`, deploymentID)
}

func (s *Store) DatabasesOf(ctx context.Context, deploymentIDs []int64) (map[int64]DatabaseRow, error) {
	out := map[int64]DatabaseRow{}
	if len(deploymentIDs) == 0 {
		return out, nil
	}
	query, args, err := in(databaseRows+` WHERE b.live_deployment_id IN (?)`, deploymentIDs)
	if err != nil {
		return nil, err
	}
	var rows []DatabaseRow
	if err := s.list(ctx, &rows, query, args...); err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.DeploymentID] = r
	}
	return out, nil
}

// SettleDatabase queues the database an invoice pays for, and returns the
// deployment it belongs to, or 0 when there is none waiting for payment.
func (s *Store) SettleDatabase(ctx context.Context, invoiceID, expiresAt int64) (deploymentID int64, err error) {
	n, err := s.exec(ctx, `UPDATE client_databases SET status = 'queued', expires_at = ?, updated_at = ?
		WHERE invoice_id = ? AND status = 'pending_payment'`, expiresAt, Now(), invoiceID)
	if err != nil || n == 0 {
		return 0, err
	}
	return deploymentID, s.get(ctx, &deploymentID, `SELECT deployment_id FROM client_databases WHERE invoice_id = ?`, invoiceID)
}

// SetBackupDays is about the add-on of an order's database. endsAt is nil unless
// the client gave it back.
func (s *Store) SetBackupDays(ctx context.Context, orderID int64, days int, endsAt *int64) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET backup_days = ?, backup_ends_at = ?, updated_at = ? WHERE invoice_id = ?`, days, endsAt, Now(), orderID)
	return err
}

// EndBackupAddons takes the add-on from databases whose paid time is over.
func (s *Store) EndBackupAddons(ctx context.Context) error {
	now := Now()
	_, err := s.exec(ctx, `UPDATE client_databases SET backup_days = 0, backup_ends_at = NULL, updated_at = ? WHERE backup_ends_at <= ?`, now, now)
	return err
}

func (s *Store) CancelDatabase(ctx context.Context, invoiceID int64) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET status = 'cancelled', public_port = NULL, updated_at = ? WHERE invoice_id = ? AND status = 'pending_payment'`,
		Now(), invoiceID)
	return err
}

// PlaceDatabase records that the data now lives on the node, which also
// completes a restore.
func (s *Store) PlaceDatabase(ctx context.Context, id, nodeID int64) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET status = 'active', vps_node_id = ?, restore_request = NULL, updated_at = ? WHERE id = ?`, nodeID, Now(), id)
	return err
}

// RunningDatabases lists the databases whose storage can be measured.
func (s *Store) RunningDatabases(ctx context.Context) (out []DatabaseRow, err error) {
	return out, s.list(ctx, &out, databaseRows+` JOIN deployments d ON d.id = b.deployment_id
		WHERE b.status = 'active' AND d.status = 'active' AND b.vps_node_id = d.vps_node_id ORDER BY b.vps_node_id, b.id`)
}

// UnpaidDatabases returns the ids of databases whose renewal was missed.
func (s *Store) UnpaidDatabases(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT b.id FROM client_databases b WHERE b.status = 'active' AND `+cutOff("b"), graceStart())
}

func (s *Store) SaveDatabaseUsage(ctx context.Context, id int64, usedMB int, overLimit bool) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET used_mb = ?, is_over_limit = ?, checked_at = ? WHERE id = ?`, usedMB, overLimit, Now(), id)
	return err
}

// PublicPortTaken counts unpaid orders, but not cancelled ones.
func (s *Store) PublicPortTaken(ctx context.Context, port int) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM client_databases WHERE public_port = ?)`, port)
}

// SetAllowedNetworks saves who may connect to a public database; nil means
// everyone. It reports whether there is one.
func (s *Store) SetAllowedNetworks(ctx context.Context, deploymentID int64, networks domain.NetworkList) (bool, error) {
	n, err := s.exec(ctx, `UPDATE client_databases SET allowed_networks = ?, access_revision = access_revision + 1, updated_at = ?
		WHERE live_deployment_id = ? AND public_port IS NOT NULL`, networks, Now(), deploymentID)
	return n > 0, err
}

// AccessApplied records which list the node has now.
func (s *Store) AccessApplied(ctx context.Context, id int64, revision int) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET applied_revision = ? WHERE id = ?`, revision, id)
	return err
}

// StaleAccess lists deployments whose node still has an older list. A failed
// one can have a running gate.
func (s *Store) StaleAccess(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT d.id FROM client_databases b JOIN deployments d ON d.id = b.deployment_id
		WHERE b.public_port IS NOT NULL AND b.access_revision <> b.applied_revision AND b.status = 'active'
		AND d.status IN ('active','suspended','failed') AND b.vps_node_id = d.vps_node_id ORDER BY b.updated_at LIMIT 100`)
}

// PublicPorts returns the port of every running public database by deployment.
func (s *Store) PublicPorts(ctx context.Context) (map[int64]int, error) {
	var rows []struct {
		DeploymentID int64 `db:"deployment_id"`
		Port         int   `db:"public_port"`
	}
	err := s.list(ctx, &rows, `SELECT deployment_id, public_port FROM client_databases WHERE public_port IS NOT NULL AND status = 'active'`)
	out := map[int64]int{}
	for _, r := range rows {
		out[r.DeploymentID] = r.Port
	}
	return out, err
}
