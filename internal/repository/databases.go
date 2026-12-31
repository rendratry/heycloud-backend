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

// LimitMB is the storage the client paid for.
func (d DatabaseRow) LimitMB() int {
	limit := d.Features.StorageGB * 1024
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
		(deployment_id, package_id, invoice_id, engine, status, encrypted_password, encrypted_root_password, created_at, updated_at)
		VALUES (:deployment_id, :package_id, :invoice_id, :engine, :status, :encrypted_password, :encrypted_root_password, :created_at, :updated_at)`, d)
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

func (s *Store) CancelDatabase(ctx context.Context, invoiceID int64) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET status = 'cancelled', updated_at = ? WHERE invoice_id = ? AND status = 'pending_payment'`,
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
