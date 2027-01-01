package handler

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// checkDomain accepts "tokoku" (checks every extension on sale) or "tokoku.id".
func (a *API) checkDomain(w http.ResponseWriter, r *http.Request) error {
	results, err := a.Billing.SearchDomains(r.Context(), r.URL.Query().Get("name"))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]any{"results": results, "simulated": a.Billing.Registrar.Simulated(), "for_sale": a.Billing.DomainSales})
}

func (a *API) domainPrices(w http.ResponseWriter, r *http.Request) error {
	prices, err := a.Store.DomainPrices(r.Context(), true)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]any{"prices": prices, "simulated": a.Billing.Registrar.Simulated(), "for_sale": a.Billing.DomainSales && len(prices) > 0})
}

func (a *API) listDomains(w http.ResponseWriter, r *http.Request) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	rows, total, err := a.Store.DomainRows(r.Context(), repository.DomainFilter{UserID: currentUser(r).ID, Limit: p.PerPage, Offset: p.offset()})
	if err != nil {
		return err
	}
	return okPage(w, rows, p, total)
}

func (a *API) renewDomain(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDomain(r)
	if err != nil {
		return err
	}
	inv, err := a.Billing.RenewDomain(r.Context(), d.ID)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, inv)
}

// ownDomain returns the domain in the path, if the caller bought it.
func (a *API) ownDomain(r *http.Request) (domain.SoldDomain, error) {
	id, err := pathID(r)
	if err != nil {
		return domain.SoldDomain{}, err
	}
	d, err := a.Store.DomainByID(r.Context(), id)
	if err != nil || d.UserID != currentUser(r).ID {
		return d, notFoundOr(err, "domain")
	}
	return d, nil
}

func (a *API) domainRecords(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDomain(r)
	if err != nil {
		return err
	}
	return okZone(w)(a.Billing.DomainZone(r.Context(), d))
}

func (a *API) addDomainRecord(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDomain(r)
	if err != nil {
		return err
	}
	in, err := decode[domain.DNSRecordInput](w, r)
	if err != nil {
		return err
	}
	return okZone(w)(a.Billing.AddRecord(r.Context(), d, in))
}

func (a *API) changeDomainRecord(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDomain(r)
	if err != nil {
		return err
	}
	in, err := decode[domain.DNSRecordInput](w, r)
	if err != nil {
		return err
	}
	return okZone(w)(a.Billing.ChangeRecord(r.Context(), d, chi.URLParam(r, "record"), in))
}

func (a *API) deleteDomainRecord(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDomain(r)
	if err != nil {
		return err
	}
	return okZone(w)(a.Billing.DeleteRecord(r.Context(), d, chi.URLParam(r, "record")))
}

func (a *API) useGoogleMail(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDomain(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Verification string `json:"verification" validate:"max=300"`
	}](w, r)
	if err != nil {
		return err
	}
	return okZone(w)(a.Billing.UseGoogleMail(r.Context(), d, in.Verification))
}

func (a *API) setNameservers(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDomain(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Nameservers []string `json:"nameservers" validate:"required,max=10,dive,max=255"`
	}](w, r)
	if err != nil {
		return err
	}
	return okZone(w)(a.Billing.SetNameservers(r.Context(), d, in.Nameservers))
}

func okZone(w http.ResponseWriter) func(service.ZoneView, error) error {
	return func(zone service.ZoneView, err error) error {
		if err != nil {
			return err
		}
		return ok(w, http.StatusOK, zone)
	}
}

func (a *API) buyDomain(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	in, err := decode[service.DomainPurchase](w, r)
	if err != nil {
		return err
	}
	inv, err := a.Billing.BuyDomain(r.Context(), d.Deployment, in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusCreated, inv)
}

// adminDomain adds what only staff sees.
type adminDomain struct {
	repository.DomainRow
	Reference string `json:"reference"`
	LastError string `json:"last_error"`
	NextTryAt int64  `json:"next_try_at"`
}

func viewAdminDomain(d repository.DomainRow) adminDomain {
	return adminDomain{d, d.Reference, d.LastError, d.NextTryAt}
}

func (a *API) adminListDomains(w http.ResponseWriter, r *http.Request) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := repository.DomainFilter{Status: q.Get("status"), Query: q.Get("q"), Limit: p.PerPage, Offset: p.offset()}
	if f.Status == "trouble" {
		f.Status, f.Trouble = "", true
	}
	rows, total, err := a.Store.DomainRows(r.Context(), f)
	if err != nil {
		return err
	}
	views := make([]adminDomain, len(rows))
	for i, d := range rows {
		views[i] = viewAdminDomain(d)
	}
	return okPage(w, views, p, total)
}

func (a *API) adminRetryDomain(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Billing.RetryDomain(r.Context(), id); err != nil {
		return err
	}
	d, err := a.Store.DomainRowByID(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, viewAdminDomain(d))
}

func (a *API) adminDomainPrices(w http.ResponseWriter, r *http.Request) error {
	prices, err := a.Store.DomainPrices(r.Context(), false)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]any{"prices": prices, "simulated": a.Billing.Registrar.Simulated(), "for_sale": a.Billing.DomainSales})
}

func (a *API) adminSaveDomainPrice(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.DomainPriceInput](w, r)
	if err != nil {
		return err
	}
	p, err := a.Billing.SaveDomainPrice(r.Context(), in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, p)
}

func notFoundOr(err error, what string) error {
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound(what)
	}
	return err
}
