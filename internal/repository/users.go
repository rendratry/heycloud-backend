package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) CreateUser(ctx context.Context, u *domain.User) (err error) {
	u.CreatedAt = Now()
	u.UpdatedAt = u.CreatedAt
	u.ID, err = s.insert(ctx, `INSERT INTO users (name, email, phone, password_hash, role, permissions, is_active, created_at, updated_at)
		VALUES (:name, :email, :phone, :password_hash, :role, :permissions, :is_active, :created_at, :updated_at)`, u)
	return err
}

func (s *Store) UserByID(ctx context.Context, id int64) (u domain.User, err error) {
	return u, s.get(ctx, &u, `SELECT * FROM users WHERE id = ?`, id)
}

func (s *Store) UserByEmail(ctx context.Context, email string) (u domain.User, err error) {
	return u, s.get(ctx, &u, `SELECT * FROM users WHERE email = ?`, email)
}

func (s *Store) HasSuperadmin(ctx context.Context) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM users WHERE role = 'superadmin')`)
}
