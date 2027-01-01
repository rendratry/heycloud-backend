package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// QueueUpdate asks for an update of a running application. uploadID is the new
// ZIP, or nil. It reports false when the application is not running or an
// update is busy.
func (s *Store) QueueUpdate(ctx context.Context, id int64, uploadID *int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments SET update_state = 'queued', update_error = NULL, update_upload_id = ?, updated_at = ?
		WHERE id = ? AND status = 'active' AND update_state IN ('none', 'failed')`, uploadID, Now(), id)
	return n > 0, err
}

// ClaimUpdate is a compare-and-set, so only one worker carries out an update. It
// includes whatever was pushed before.
func (s *Store) ClaimUpdate(ctx context.Context, id int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments SET update_state = 'running', pushed_commit = NULL, updated_at = ?
		WHERE id = ? AND status = 'active' AND update_state = 'queued'`, Now(), id)
	return n > 0, err
}

func (s *Store) RequeueUpdate(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET update_state = 'queued' WHERE id = ? AND update_state = 'running'`, id)
	return err
}

func (s *Store) FailUpdate(ctx context.Context, id int64, reason string) error {
	_, err := s.exec(ctx, `UPDATE deployments SET update_state = 'failed', update_error = ?, update_upload_id = NULL, updated_at = ?
		WHERE id = ? AND update_state = 'running'`, reason, Now(), id)
	return err
}

// FinishUpdate records that the new version of d runs. The status may have
// changed while it was installed, and stays.
func (s *Store) FinishUpdate(ctx context.Context, d domain.Deployment) error {
	now := Now()
	_, err := s.exec(ctx, `UPDATE deployments SET update_state = 'none', update_error = NULL, update_upload_id = NULL,
		upload_id = ?, repo_or_image = ?, deployed_at = ?, updated_at = ? WHERE id = ?`, d.UploadID, d.RepoOrImage, now, now, d.ID)
	return err
}

func (s *Store) QueuedUpdates(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT id FROM deployments WHERE status = 'active' AND update_state = 'queued' ORDER BY updated_at LIMIT 100`)
}
