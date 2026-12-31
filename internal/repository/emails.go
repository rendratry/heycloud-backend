package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// QueueEmail does nothing when an email with the same key exists.
func (s *Store) QueueEmail(ctx context.Context, e *domain.Email) error {
	e.CreatedAt = Now()
	e.NextAttemptAt = e.CreatedAt
	_, err := s.insert(ctx, `INSERT INTO emails (dedupe_key, recipient, subject, encrypted_content, next_attempt_at, expires_at, created_at)
		VALUES (:dedupe_key, :recipient, :subject, :encrypted_content, :next_attempt_at, :expires_at, :created_at)
		ON DUPLICATE KEY UPDATE id = id`, e)
	return err
}

func (s *Store) DueEmails(ctx context.Context, now int64) (out []domain.Email, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM emails WHERE status = 'queued' AND next_attempt_at <= ? ORDER BY next_attempt_at, id LIMIT 50`, now)
}

// ClaimEmail counts an attempt and plans the next one, which only happens when
// this one fails or never ends. It returns false when the email was claimed by
// someone else.
func (s *Store) ClaimEmail(ctx context.Context, e domain.Email, next int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE emails SET attempts = attempts + 1, next_attempt_at = ?
		WHERE id = ? AND status = 'queued' AND attempts = ?`, next, e.ID, e.Attempts)
	return n > 0, err
}

func (s *Store) MarkEmailSent(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE emails SET status = 'sent', sent_at = ?, last_error = '', encrypted_content = NULL WHERE id = ?`, Now(), id)
	return err
}

func (s *Store) NoteEmailError(ctx context.Context, id int64, reason string) error {
	_, err := s.exec(ctx, `UPDATE emails SET last_error = LEFT(?, 500) WHERE id = ?`, reason, id)
	return err
}

// GiveUpEmail keeps the last error.
func (s *Store) GiveUpEmail(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE emails SET status = 'failed', encrypted_content = NULL WHERE id = ?`, id)
	return err
}

func (s *Store) EmailKeyUsed(ctx context.Context, key string) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM emails WHERE dedupe_key = ?)`, key)
}
