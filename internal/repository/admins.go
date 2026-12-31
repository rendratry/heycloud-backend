package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) Admins(ctx context.Context) ([]domain.User, error) {
	out := []domain.User{}
	return out, s.list(ctx, &out, `SELECT * FROM users WHERE role = 'admin' ORDER BY id DESC`)
}

func (s *Store) AdminByID(ctx context.Context, id int64) (u domain.User, err error) {
	return u, s.get(ctx, &u, `SELECT * FROM users WHERE id = ? AND role = 'admin'`, id)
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
