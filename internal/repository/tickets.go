package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

type TicketRow struct {
	domain.Ticket
	UserName  string  `db:"user_name" json:"user_name"`
	UserEmail string  `db:"user_email" json:"user_email"`
	UserPhone string  `db:"user_phone" json:"user_phone"`
	SiteName  *string `db:"site_name" json:"site_name"`
}

type TicketMessageRow struct {
	domain.TicketMessage
	AuthorName string `db:"author_name" json:"author_name"`
}

type TicketFilter struct {
	UserID        int64
	Query, Status string
	// WaitingFirst puts the clients who have waited longest for staff on top.
	// Otherwise the latest message comes first.
	WaitingFirst  bool
	Limit, Offset int
}

const ticketFrom = ` FROM support_tickets t JOIN users u ON u.id = t.user_id LEFT JOIN deployments d ON d.id = t.deployment_id`
const ticketRows = `SELECT t.*, u.name AS user_name, u.email AS user_email, u.phone AS user_phone, d.site_name` + ticketFrom

func (s *Store) TicketRows(ctx context.Context, f TicketFilter) ([]TicketRow, int, error) {
	where, args := ` WHERE 1 = 1`, []any{}
	if f.UserID != 0 {
		where, args = where+" AND t.user_id = ?", append(args, f.UserID)
	}
	if f.Status != "" {
		where, args = where+" AND t.status = ?", append(args, f.Status)
	}
	if f.Query != "" {
		// LOCATE has no wildcards to escape.
		where += " AND (LOCATE(?, t.subject) > 0 OR LOCATE(?, u.name) > 0 OR LOCATE(?, u.email) > 0 OR LOCATE(?, d.site_name) > 0 OR CONCAT('#', t.id) = ?)"
		args = append(args, f.Query, f.Query, f.Query, f.Query, f.Query)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*)`+ticketFrom+where, args...); err != nil {
		return nil, 0, err
	}
	order := " ORDER BY t.last_message_at DESC, t.id DESC"
	if f.WaitingFirst {
		order = " ORDER BY t.waiting_since IS NULL, t.waiting_since, t.last_message_at DESC, t.id DESC"
	}
	out := []TicketRow{}
	err := s.list(ctx, &out, ticketRows+where+order+" LIMIT ? OFFSET ?", append(args, f.Limit, f.Offset)...)
	return out, total, err
}

func (s *Store) TicketRowByID(ctx context.Context, id int64) (t TicketRow, err error) {
	return t, s.get(ctx, &t, ticketRows+` WHERE t.id = ?`, id)
}

// LockTicket makes replies and status changes on one ticket wait for each other.
func (s *Store) LockTicket(ctx context.Context, id int64) (t domain.Ticket, err error) {
	return t, s.get(ctx, &t, `SELECT * FROM support_tickets WHERE id = ? FOR UPDATE`, id)
}

func (s *Store) TicketMessages(ctx context.Context, ticketID int64) ([]TicketMessageRow, error) {
	out := []TicketMessageRow{}
	return out, s.list(ctx, &out, `SELECT m.*, u.name AS author_name FROM support_messages m JOIN users u ON u.id = m.user_id
		WHERE m.ticket_id = ? ORDER BY m.id`, ticketID)
}

func (s *Store) CountActiveTickets(ctx context.Context, userID int64) (n int, err error) {
	return n, s.get(ctx, &n, `SELECT COUNT(*) FROM support_tickets WHERE user_id = ? AND status <> 'closed'`, userID)
}

func (s *Store) CountUnreadTickets(ctx context.Context, userID int64) (n int, err error) {
	return n, s.get(ctx, &n, `SELECT COUNT(*) FROM support_tickets WHERE user_id = ? AND is_client_unread`, userID)
}

func (s *Store) CountWaitingTickets(ctx context.Context) (n int, err error) {
	return n, s.get(ctx, &n, `SELECT COUNT(*) FROM support_tickets WHERE status = 'open'`)
}

func (s *Store) CreateTicket(ctx context.Context, t *domain.Ticket) (err error) {
	t.ID, err = s.insert(ctx, `INSERT INTO support_tickets
		(user_id, deployment_id, subject, category, status, waiting_since, is_client_unread, last_message_at, created_at, updated_at)
		VALUES (:user_id, :deployment_id, :subject, :category, :status, :waiting_since, :is_client_unread, :last_message_at, :created_at, :updated_at)`, t)
	return err
}

func (s *Store) UpdateTicketState(ctx context.Context, t *domain.Ticket) error {
	_, err := s.exec(ctx, `UPDATE support_tickets SET status = ?, waiting_since = ?, is_client_unread = ?, last_message_at = ?, updated_at = ? WHERE id = ?`,
		t.Status, t.WaitingSince, t.IsClientUnread, t.LastMessageAt, Now(), t.ID)
	return err
}

func (s *Store) MarkTicketRead(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE support_tickets SET is_client_unread = FALSE WHERE id = ?`, id)
	return err
}

func (s *Store) AddTicketMessage(ctx context.Context, m *domain.TicketMessage) (err error) {
	m.ID, err = s.insert(ctx, `INSERT INTO support_messages (ticket_id, user_id, is_staff, body, created_at)
		VALUES (:ticket_id, :user_id, :is_staff, :body, :created_at)`, m)
	return err
}
