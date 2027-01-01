package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// LockUser makes other changes that need the user's row wait.
func (s *Store) LockUser(ctx context.Context, id int64) (u domain.User, err error) {
	return u, s.get(ctx, &u, `SELECT * FROM users WHERE id = ? FOR UPDATE`, id)
}

func (s *Store) SaveProfile(ctx context.Context, id int64, name, phone string) error {
	_, err := s.exec(ctx, `UPDATE users SET name = ?, phone = ?, updated_at = ? WHERE id = ?`, name, phone, Now(), id)
	return err
}

func (s *Store) SaveEmailChoices(ctx context.Context, id int64, reminders, tickets bool) error {
	_, err := s.exec(ctx, `UPDATE users SET email_reminders = ?, email_tickets = ?, updated_at = ? WHERE id = ?`, reminders, tickets, Now(), id)
	return err
}

// EndSessions invalidates every session and emailed link of the user.
func (s *Store) EndSessions(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE users SET session_version = session_version + 1, updated_at = ? WHERE id = ?`, Now(), id)
	return err
}

// ReplaceEmail takes an address that was proven, and ends every session. It returns false when the address is
// no longer the old one.
func (s *Store) ReplaceEmail(ctx context.Context, id int64, oldEmail, newEmail string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE users SET email = ?, email_verified_at = ?, session_version = session_version + 1, updated_at = ? WHERE id = ? AND email = ?`,
		newEmail, Now(), Now(), id, oldEmail)
	return n > 0, err
}

// SaveAvatar replaces the photo. Run it in a transaction.
func (s *Store) SaveAvatar(ctx context.Context, userID int64, key string, jpeg []byte) error {
	if err := s.DeleteAvatar(ctx, userID); err != nil {
		return err
	}
	if _, err := s.exec(ctx, `INSERT INTO user_avatars (avatar_key, user_id, jpeg, created_at) VALUES (?, ?, ?, ?)`, key, userID, jpeg, Now()); err != nil {
		return err
	}
	_, err := s.exec(ctx, `UPDATE users SET avatar_key = ?, updated_at = ? WHERE id = ?`, key, Now(), userID)
	return err
}

// DeleteAvatar needs a transaction too. It locks the user first, so that two
// uploads at once do not collide.
func (s *Store) DeleteAvatar(ctx context.Context, userID int64) error {
	if _, err := s.exec(ctx, `UPDATE users SET avatar_key = NULL, updated_at = ? WHERE id = ?`, Now(), userID); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM user_avatars WHERE user_id = ?`, userID)
	return err
}

func (s *Store) AvatarByKey(ctx context.Context, key string) (jpeg []byte, err error) {
	return jpeg, s.get(ctx, &jpeg, `SELECT jpeg FROM user_avatars WHERE avatar_key = ?`, key)
}

func (s *Store) HasGoogle(ctx context.Context, userID int64) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM user_identities WHERE provider = 'google' AND user_id = ?)`, userID)
}

func (s *Store) UnlinkGoogle(ctx context.Context, userID int64) error {
	_, err := s.exec(ctx, `DELETE FROM user_identities WHERE provider = 'google' AND user_id = ?`, userID)
	return err
}

// BillingProfile is empty for clients who never filled it in.
func (s *Store) BillingProfile(ctx context.Context, userID int64) (b domain.BillingProfile, err error) {
	err = s.get(ctx, &b, `SELECT * FROM billing_profiles WHERE user_id = ?`, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.BillingProfile{UserID: userID}, nil
	}
	return b, err
}

func (s *Store) SaveBillingProfile(ctx context.Context, b domain.BillingProfile) error {
	_, err := s.exec(ctx, `INSERT INTO billing_profiles (user_id, company, address, tax_id, updated_at) VALUES (?, ?, ?, ?, ?) AS new
		ON DUPLICATE KEY UPDATE company = new.company, address = new.address, tax_id = new.tax_id, updated_at = new.updated_at`,
		b.UserID, b.Company, b.Address, b.TaxID, Now())
	return err
}

const (
	buyerJSON = `JSON_OBJECT('name', u.name, 'email', u.email, 'company', COALESCE(b.company, ''),
		'address', COALESCE(b.address, ''), 'tax_id', COALESCE(b.tax_id, ''))`
	joinBilling = ` LEFT JOIN billing_profiles b ON b.user_id = u.id`
)

// CurrentBuyer is who an unpaid invoice is billed to.
func (s *Store) CurrentBuyer(ctx context.Context, userID int64) (b domain.Buyer, err error) {
	return b, s.get(ctx, &b, `SELECT `+buyerJSON+` FROM users u`+joinBilling+` WHERE u.id = ?`, userID)
}

// keepBuyer writes the buyer on an invoice for good.
func (s *Store) keepBuyer(ctx context.Context, invoiceID int64) error {
	_, err := s.exec(ctx, `UPDATE invoices i JOIN users u ON u.id = i.user_id`+joinBilling+`
		SET i.buyer = `+buyerJSON+` WHERE i.id = ? AND i.buyer IS NULL`, invoiceID)
	return err
}

// DeletionBlockers count what a client has to settle before leaving.
type DeletionBlockers struct {
	Services       int `db:"services" json:"services"`
	UnpaidInvoices int `db:"unpaid_invoices" json:"unpaid_invoices"`
}

func (b DeletionBlockers) Any() bool { return b.Services > 0 || b.UnpaidInvoices > 0 }

func (s *Store) DeletionBlockers(ctx context.Context, userID int64) (b DeletionBlockers, err error) {
	return b, s.get(ctx, &b, `SELECT
		(SELECT COUNT(*) FROM deployments d WHERE d.user_id = ? AND `+liveDeployment+`)
			+ (SELECT COUNT(*) FROM domains WHERE user_id = ? AND status IN ('registering','active')) AS services,
		(SELECT COUNT(*) FROM invoices WHERE user_id = ? AND status = 'unpaid') AS unpaid_invoices`, userID, userID, userID)
}

// EraseUser removes what identifies a client. Orders and invoices stay, because
// the law asks for them. Run it in a transaction.
func (s *Store) EraseUser(ctx context.Context, u domain.User) error {
	if err := s.DeleteAvatar(ctx, u.ID); err != nil {
		return err
	}
	for _, query := range []string{
		`DELETE FROM user_identities WHERE user_id = ?`,
		`DELETE FROM github_accounts WHERE user_id = ?`,
		`DELETE FROM two_step_logins WHERE user_id = ?`,
		`DELETE FROM billing_profiles WHERE user_id = ?`,
		`UPDATE domains SET contact = '{}' WHERE user_id = ?`,
		`DELETE m FROM support_messages m JOIN support_tickets t ON t.id = m.ticket_id WHERE t.user_id = ?`,
		`DELETE FROM support_tickets WHERE user_id = ?`,
		`DELETE l FROM deployment_logs l JOIN deployments d ON d.id = l.deployment_id WHERE d.user_id = ?`,
		// The files go with the next sweep.
		`DELETE p FROM site_photos p JOIN deployments d ON d.id = p.deployment_id WHERE d.user_id = ?`,
		// The name of the service stays: it is on the invoice.
		`UPDATE deployments SET content = NULL, encrypted_env = NULL, repo_or_image = '', upload_id = NULL,
			github_repo_id = NULL, git_branch = '', pushed_commit = NULL, git_commit = NULL, git_commit_message = '' WHERE user_id = ?`,
	} {
		if _, err := s.exec(ctx, query, u.ID); err != nil {
			return err
		}
	}
	if _, err := s.exec(ctx, `DELETE FROM emails WHERE recipient = ?`, u.Email); err != nil {
		return err
	}
	now := Now()
	_, err := s.exec(ctx, `UPDATE users SET name = 'Akun dihapus', email = ?, email_verified_at = NULL, phone = '', password_hash = '', is_active = FALSE,
		session_version = session_version + 1, deleted_at = ?, updated_at = ? WHERE id = ?`,
		fmt.Sprintf("deleted-%d@%s", u.ID, domain.NoMailDomain), now, now, u.ID)
	return err
}
