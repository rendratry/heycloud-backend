package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

type AdminRow struct {
	domain.User
	// TwoStepAt is nil until the admin has set up the second login step.
	TwoStepAt *int64 `db:"two_step_at" json:"two_step_at"`
}

const selectAdmins = `SELECT u.*, t.created_at AS two_step_at FROM users u
	LEFT JOIN two_step_logins t ON t.user_id = u.id WHERE u.role = 'admin'`

func (s *Store) Admins(ctx context.Context) ([]AdminRow, error) {
	out := []AdminRow{}
	return out, s.list(ctx, &out, selectAdmins+` ORDER BY u.id DESC`)
}

func (s *Store) AdminByID(ctx context.Context, id int64) (u AdminRow, err error) {
	return u, s.get(ctx, &u, selectAdmins+` AND u.id = ?`, id)
}

// UpdateAdmin never touches clients or superadmins.
func (s *Store) UpdateAdmin(ctx context.Context, u *domain.User) error {
	_, err := s.exec(ctx, `UPDATE users SET name = ?, email = ?, password_hash = ?, permissions = ?, is_active = ?, updated_at = ?
		WHERE id = ? AND role = 'admin'`, u.Name, u.Email, u.PasswordHash, u.Permissions, u.IsActive, Now(), u.ID)
	return err
}

// DeleteAdmin fails with IsReferenced once other records name the admin.
func (s *Store) DeleteAdmin(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `DELETE FROM users WHERE id = ? AND role = 'admin'`, id)
	return err
}
