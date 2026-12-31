package handler

import (
	"context"
	"net/http"
	"strings"

	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

type ticketSummary struct {
	// Count is tickets with an unread reply for clients, and tickets waiting
	// for an answer for staff.
	Count int `json:"count"`
}

func client(r *http.Request) service.Viewer { return service.Viewer{UserID: currentUser(r).ID} }
func staff(r *http.Request) service.Viewer {
	return service.Viewer{UserID: currentUser(r).ID, Staff: true}
}

func (a *API) tickets(w http.ResponseWriter, r *http.Request, f repository.TicketFilter) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	f.Status, f.Limit, f.Offset = r.URL.Query().Get("status"), p.PerPage, p.offset()
	rows, total, err := a.Store.TicketRows(r.Context(), f)
	if err != nil {
		return err
	}
	return okPage(w, rows, p, total)
}

func (a *API) listTickets(w http.ResponseWriter, r *http.Request) error {
	return a.tickets(w, r, repository.TicketFilter{UserID: currentUser(r).ID})
}

func (a *API) adminListTickets(w http.ResponseWriter, r *http.Request) error {
	return a.tickets(w, r, repository.TicketFilter{Query: strings.TrimSpace(r.URL.Query().Get("q")), WaitingFirst: true})
}

func (a *API) ticketSummary(w http.ResponseWriter, r *http.Request) error {
	n, err := a.Store.CountUnreadTickets(r.Context(), currentUser(r).ID)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, ticketSummary{n})
}

func (a *API) adminTicketSummary(w http.ResponseWriter, r *http.Request) error {
	n, err := a.Store.CountWaitingTickets(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, ticketSummary{n})
}

func (a *API) createTicket(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.TicketInput](w, r)
	if err != nil {
		return err
	}
	t, err := a.Tickets.Create(r.Context(), currentUser(r).ID, in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusCreated, t)
}

type viewerOf func(r *http.Request) service.Viewer

// ticketAction serves an endpoint without a body that returns the ticket.
func ticketAction(as viewerOf, do func(context.Context, service.Viewer, int64) (service.TicketDetail, error)) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		t, err := do(r.Context(), as(r), id)
		if err != nil {
			return err
		}
		return ok(w, http.StatusOK, t)
	}
}

func (a *API) replyTicket(as viewerOf) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		in, err := decode[service.TicketReply](w, r)
		if err != nil {
			return err
		}
		t, err := a.Tickets.Reply(r.Context(), as(r), id, in)
		if err != nil {
			return err
		}
		return ok(w, http.StatusCreated, t)
	}
}
