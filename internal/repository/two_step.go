package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) TwoStep(ctx context.Context, userID int64) (t domain.TwoStepLogin, err error) {
	return t, s.get(ctx, &t, `SELECT * FROM two_step_logins WHERE user_id = ?`, userID)
}

// LockTwoStep makes other logins of the user wait until the transaction ends.
func (s *Store) LockTwoStep(ctx context.Context, userID int64) (t domain.TwoStepLogin, err error) {
	return t, s.get(ctx, &t, `SELECT * FROM two_step_logins WHERE user_id = ? FOR UPDATE`, userID)
}

func (s *Store) CreateTwoStep(ctx context.Context, t *domain.TwoStepLogin) error {
	t.CreatedAt = Now()
	t.UpdatedAt = t.CreatedAt
	_, err := s.insert(ctx, `INSERT INTO two_step_logins
		(user_id, encrypted_secret, encrypted_recovery_codes, last_period, created_at, updated_at)
		VALUES (:user_id, :encrypted_secret, :encrypted_recovery_codes, :last_period, :created_at, :updated_at)`, t)
	return err
}

func (s *Store) UpdateTwoStep(ctx context.Context, t domain.TwoStepLogin) error {
	_, err := s.exec(ctx, `UPDATE two_step_logins SET encrypted_recovery_codes = ?, last_period = ?, failed_attempts = ?,
		locked_until = ?, updated_at = ? WHERE user_id = ?`,
		t.EncryptedRecoveryCodes, t.LastPeriod, t.FailedAttempts, t.LockedUntil, Now(), t.UserID)
	return err
}

// DeleteTwoStep returns false when there was none.
func (s *Store) DeleteTwoStep(ctx context.Context, userID int64) (bool, error) {
	n, err := s.exec(ctx, `DELETE FROM two_step_logins WHERE user_id = ?`, userID)
	return n > 0, err
}
