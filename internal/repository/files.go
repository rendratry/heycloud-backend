package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// PlaceFiles records that the files now live on the node with this limit, which
// also completes a restore.
func (s *Store) PlaceFiles(ctx context.Context, deploymentID, nodeID int64, limitMB int) error {
	_, err := s.exec(ctx, `UPDATE deployments SET files_node_id = ?, files_limit_mb = ?, files_restore = NULL, files_created_at = COALESCE(files_created_at, ?)
		WHERE id = ?`, nodeID, limitMB, Now(), deploymentID)
	return err
}

// ForgetFiles gives up files on a lost node, so that a backend can start
// somewhere else without them.
func (s *Store) ForgetFiles(ctx context.Context, deploymentID int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET files_node_id = NULL, files_restore = NULL, files_used_mb = 0, files_created_at = NULL
		WHERE id = ?`, deploymentID)
	return err
}

func (s *Store) SetFilesLimit(ctx context.Context, deploymentID int64, limitMB int) error {
	_, err := s.exec(ctx, `UPDATE deployments SET files_limit_mb = ? WHERE id = ?`, limitMB, deploymentID)
	return err
}

func (s *Store) SaveFilesUsage(ctx context.Context, deploymentID int64, usedMB int, folders domain.StringList) error {
	_, err := s.exec(ctx, `UPDATE deployments SET files_used_mb = ?, files_folders = ?, files_checked_at = ? WHERE id = ?`,
		usedMB, folders, Now(), deploymentID)
	return err
}

// FilesRow is a running backend that keeps files, with what its client paid for.
type FilesRow struct {
	domain.Deployment
	Features domain.PackageFeatures `db:"features"`
}

func (s *Store) RunningFiles(ctx context.Context) (out []FilesRow, err error) {
	return out, s.list(ctx, &out, `SELECT d.*, p.features FROM deployments d JOIN packages p ON p.id = d.package_id
		WHERE d.status = 'active' AND d.files_node_id = d.vps_node_id ORDER BY d.files_node_id, d.id`)
}
