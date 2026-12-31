package handler

import (
	"cmp"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

func (a *API) adminAnalytics(w http.ResponseWriter, r *http.Request) error {
	report, err := a.Analytics.Report(r.Context(), cmp.Or(r.URL.Query().Get("range"), "30d"), time.Now())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, report)
}

func (a *API) adminListCustomers(w http.ResponseWriter, r *http.Request) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	if _, known := repository.CustomerSorts[q.Get("sort")]; !known {
		return domain.E(domain.KindInvalid, "invalid_query", "sort must be newest, spending or last_paid")
	}
	rows, total, err := a.Store.CustomerRows(r.Context(), repository.CustomerFilter{Query: strings.TrimSpace(q.Get("q")),
		Status: q.Get("status"), Sort: q.Get("sort"), Limit: p.PerPage, Offset: p.offset()})
	if err != nil {
		return err
	}
	return okPage(w, rows, p, total)
}

func (a *API) adminGetCustomer(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	c, err := a.Store.CustomerRowByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("customer")
	}
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, c)
}
