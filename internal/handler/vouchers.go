package handler

import (
	"net/http"
	"strings"

	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

func (a *API) checkVoucher(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.QuoteInput](w, r)
	if err != nil {
		return err
	}
	quote, err := a.Billing.QuoteVoucher(r.Context(), currentUser(r).ID, in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, quote)
}

// publicOffer answers null when new clients are offered nothing.
func (a *API) publicOffer(w http.ResponseWriter, r *http.Request) error {
	offer, err := a.Billing.PublicOffer(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, offer)
}

// welcomeOffer answers null when there is nothing to claim.
func (a *API) welcomeOffer(w http.ResponseWriter, r *http.Request) error {
	offer, err := a.Billing.WelcomeOffer(r.Context(), currentUser(r))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, offer)
}

func (a *API) adminListVouchers(w http.ResponseWriter, r *http.Request) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	rows, total, err := a.Store.VoucherRows(r.Context(), repository.VoucherFilter{Query: strings.TrimSpace(q.Get("q")), Status: q.Get("status"),
		Limit: p.PerPage, Offset: p.offset()})
	if err != nil {
		return err
	}
	return okPage(w, rows, p, total)
}

func (a *API) adminGetVoucher(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	v, err := a.Vouchers.Get(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, v)
}

func (a *API) saveVoucher(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	in, err := decode[service.VoucherInput](w, r)
	if err != nil {
		return err
	}
	v, err := a.Vouchers.Save(r.Context(), id, in)
	if err != nil {
		return err
	}
	return ok(w, status, v)
}

func (a *API) adminCreateVoucher(w http.ResponseWriter, r *http.Request) error {
	return a.saveVoucher(w, r, 0, http.StatusCreated)
}

func (a *API) adminUpdateVoucher(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return a.saveVoucher(w, r, id, http.StatusOK)
}

func (a *API) adminDeleteVoucher(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Vouchers.Delete(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
