package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) CreateUpload(ctx context.Context, u *domain.AppUpload) (err error) {
	u.CreatedAt = Now()
	u.ID, err = s.insert(ctx, `INSERT INTO app_uploads
		(user_id, file_name, storage_name, sha256, kind, needs_server, file_count, unpacked_bytes, skipped, created_at)
		VALUES (:user_id, :file_name, :storage_name, :sha256, :kind, :needs_server, :file_count, :unpacked_bytes, :skipped, :created_at)`, u)
	return err
}

func (s *Store) UploadByID(ctx context.Context, id int64) (u domain.AppUpload, err error) {
	return u, s.get(ctx, &u, `SELECT * FROM app_uploads WHERE id = ?`, id)
}

const unusedUploads = `SELECT u.* FROM app_uploads u WHERE NOT EXISTS (SELECT 1 FROM deployments d WHERE d.upload_id = u.id OR d.update_upload_id = u.id)`

// UnusedUploads lists uploads from before a time that no service uses.
func (s *Store) UnusedUploads(ctx context.Context, before int64) (out []domain.AppUpload, err error) {
	return out, s.list(ctx, &out, unusedUploads+` AND u.created_at < ?`, before)
}

// UnusedUploadsOf lists a client's uploads that no service uses, newest first.
func (s *Store) UnusedUploadsOf(ctx context.Context, userID int64) (out []domain.AppUpload, err error) {
	return out, s.list(ctx, &out, unusedUploads+` AND u.user_id = ? ORDER BY u.id DESC`, userID)
}

// DeleteUpload fails with IsReferenced while a service uses the upload.
func (s *Store) DeleteUpload(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `DELETE FROM app_uploads WHERE id = ?`, id)
	return err
}

func (s *Store) UploadNames(ctx context.Context) (out []string, err error) {
	return out, s.list(ctx, &out, `SELECT storage_name FROM app_uploads`)
}

// ReleaseCancelledUploads lets go of uploads whose order was never paid.
func (s *Store) ReleaseCancelledUploads(ctx context.Context) error {
	_, err := s.exec(ctx, `UPDATE deployments SET upload_id = NULL WHERE status = 'cancelled' AND upload_id IS NOT NULL`)
	return err
}
