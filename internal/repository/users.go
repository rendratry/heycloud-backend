package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) CreateUser(ctx context.Context, u *domain.User) (err error) {
	u.CreatedAt = Now()
	u.UpdatedAt = u.CreatedAt
	u.EmailReminders, u.EmailTickets = true, true // the column defaults
	if u.Language == "" {
		u.Language = "id"
	}
	u.ID, err = s.insert(ctx, `INSERT INTO users (name, email, email_verified_at, phone, password_hash, role, language, permissions, is_active, created_at, updated_at)
		VALUES (:name, :email, :email_verified_at, :phone, :password_hash, :role, :language, :permissions, :is_active, :created_at, :updated_at)`, u)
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

func (s *Store) UserByGoogle(ctx context.Context, subject string) (u domain.User, err error) {
	return u, s.get(ctx, &u, `SELECT u.* FROM users u JOIN user_identities i ON i.user_id = u.id
		WHERE i.provider = 'google' AND i.subject = ?`, subject)
}

// LinkGoogle replaces the Google account of a user. Run it in a transaction.
func (s *Store) LinkGoogle(ctx context.Context, userID int64, subject string) error {
	if _, err := s.exec(ctx, `DELETE FROM user_identities WHERE provider = 'google' AND user_id = ?`, userID); err != nil {
		return err
	}
	_, err := s.exec(ctx, `INSERT INTO user_identities (provider, subject, user_id, created_at) VALUES ('google', ?, ?, ?)`,
		subject, userID, Now())
	return err
}

// ClientsToRemind lists clients who signed up in a period, want reminders, and
// did not get the email that keyPrefix and their id name.
func (s *Store) ClientsToRemind(ctx context.Context, from, to int64, keyPrefix string) (out []domain.User, err error) {
	return out, s.list(ctx, &out, `SELECT u.* FROM users u WHERE u.role = 'client' AND u.is_active AND u.deleted_at IS NULL AND u.email_reminders
		AND u.created_at BETWEEN ? AND ? AND NOT EXISTS (SELECT 1 FROM emails e WHERE e.dedupe_key = CONCAT(?, u.id)) ORDER BY u.id`, from, to, keyPrefix)
}

// MarkEmailVerified does nothing when the user has another address by now.
func (s *Store) MarkEmailVerified(ctx context.Context, userID int64, email string) error {
	now := Now()
	_, err := s.exec(ctx, `UPDATE users SET email_verified_at = ?, updated_at = ? WHERE id = ? AND email = ? AND email_verified_at IS NULL`, now, now, userID, email)
	return err
}

// ReplacePassword returns false when the password is no longer the old one.
func (s *Store) ReplacePassword(ctx context.Context, userID int64, oldHash, newHash string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ? AND password_hash = ?`, newHash, Now(), userID, oldHash)
	return n > 0, err
}

func (s *Store) SetLanguage(ctx context.Context, userID int64, language string) error {
	_, err := s.exec(ctx, `UPDATE users SET language = ?, updated_at = ? WHERE id = ?`, language, Now(), userID)
	return err
}
