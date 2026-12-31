package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// Tickets runs support conversations. Methods that take a viewer treat the
// client and staff differently: a client only reaches their own tickets.
type Tickets struct {
	Store *repository.Store
	Mail  *Mail
}

// Viewer is who reads or writes a ticket, and in which capacity.
type Viewer struct {
	UserID int64
	Staff  bool
}

type TicketInput struct {
	Subject      string `json:"subject" validate:"required,max=150"`
	Category     string `json:"category" validate:"required,oneof=technical billing other"`
	DeploymentID *int64 `json:"deployment_id" validate:"omitempty,gte=1"`
	Message      string `json:"message" validate:"required,max=5000"`
}

type TicketReply struct {
	Message string `json:"message" validate:"required,max=5000"`
}

type TicketDetail struct {
	repository.TicketRow
	Messages []repository.TicketMessageRow `json:"messages"`
}

func (s *Tickets) Create(ctx context.Context, userID int64, in TicketInput) (TicketDetail, error) {
	subject, body := strings.TrimSpace(in.Subject), strings.TrimSpace(in.Message)
	if subject == "" || body == "" {
		return TicketDetail{}, errEmptyTicket()
	}
	if in.DeploymentID != nil {
		d, err := s.Store.DeploymentRowByID(ctx, *in.DeploymentID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && d.UserID != userID {
			return TicketDetail{}, domain.NotFound("deployment")
		}
		if err != nil {
			return TicketDetail{}, err
		}
	}
	active, err := s.Store.CountActiveTickets(ctx, userID)
	if err != nil {
		return TicketDetail{}, err
	}
	if active >= domain.MaxActiveTickets {
		return TicketDetail{}, domain.E(domain.KindConflict, "too_many_open_tickets", "close or continue one of your %d open tickets first", active)
	}
	now := repository.Now()
	t := domain.Ticket{UserID: userID, DeploymentID: in.DeploymentID, Subject: subject, Category: in.Category, CreatedAt: now, UpdatedAt: now}
	m := domain.TicketMessage{UserID: userID, Body: body, CreatedAt: now}
	t.Receive(m)
	err = s.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := tx.CreateTicket(ctx, &t); err != nil {
			return err
		}
		m.TicketID = t.ID
		return tx.AddTicketMessage(ctx, &m)
	})
	if err != nil {
		return TicketDetail{}, err
	}
	return s.Get(ctx, Viewer{UserID: userID}, t.ID)
}

// Get returns the conversation. It marks the ticket as read when its client
// looks, and still reports it as unread in that one response.
func (s *Tickets) Get(ctx context.Context, v Viewer, id int64) (TicketDetail, error) {
	row, err := s.Store.TicketRowByID(ctx, id)
	if err == nil && !v.mayAccess(row.Ticket) {
		err = sql.ErrNoRows
	}
	if err != nil {
		return TicketDetail{}, orNotFound(err, "ticket")
	}
	// Mark before reading the messages: a reply in between then stays unread
	// instead of being missed.
	if row.IsClientUnread && !v.Staff {
		if err := s.Store.MarkTicketRead(ctx, id); err != nil {
			return TicketDetail{}, err
		}
	}
	messages, err := s.Store.TicketMessages(ctx, id)
	if !v.Staff {
		for i := range messages {
			if messages[i].IsStaff {
				messages[i].AuthorName = "" // clients talk to the team, not to a person
			}
		}
	}
	return TicketDetail{row, messages}, err
}

func (s *Tickets) Reply(ctx context.Context, v Viewer, id int64, in TicketReply) (TicketDetail, error) {
	body := strings.TrimSpace(in.Message)
	if body == "" {
		return TicketDetail{}, errEmptyTicket()
	}
	return s.change(ctx, v, id, func(tx *repository.Store, t *domain.Ticket) error {
		m := domain.TicketMessage{TicketID: id, UserID: v.UserID, IsStaff: v.Staff, Body: body, CreatedAt: repository.Now()}
		t.Receive(m)
		if err := tx.AddTicketMessage(ctx, &m); err != nil || !v.Staff {
			return err
		}
		return s.Mail.ticketAnswered(ctx, tx, *t, m)
	})
}

// Close ends a conversation. The next message opens it again.
func (s *Tickets) Close(ctx context.Context, v Viewer, id int64) (TicketDetail, error) {
	return s.change(ctx, v, id, func(_ *repository.Store, t *domain.Ticket) error {
		t.Status, t.WaitingSince = domain.TicketClosed, nil
		return nil
	})
}

// change runs fn on the locked ticket and saves its state.
func (s *Tickets) change(ctx context.Context, v Viewer, id int64, fn func(tx *repository.Store, t *domain.Ticket) error) (TicketDetail, error) {
	err := s.Store.InTx(ctx, func(tx *repository.Store) error {
		t, err := tx.LockTicket(ctx, id)
		if err == nil && !v.mayAccess(t) {
			err = sql.ErrNoRows
		}
		if err != nil {
			return orNotFound(err, "ticket")
		}
		if err := fn(tx, &t); err != nil {
			return err
		}
		return tx.UpdateTicketState(ctx, &t)
	})
	if err != nil {
		return TicketDetail{}, err
	}
	return s.Get(ctx, v, id)
}

func (v Viewer) mayAccess(t domain.Ticket) bool { return v.Staff || t.UserID == v.UserID }

func errEmptyTicket() error {
	return domain.E(domain.KindInvalid, "message_required", "subject and message cannot be blank")
}
