package handler

import (
	"context"
	"net/http"
)

func (a *API) adminMining(w http.ResponseWriter, r *http.Request) error {
	report, err := a.Mining.Report(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, report)
}

func (a *API) adminMiningSummary(w http.ResponseWriter, r *http.Request) error {
	open, err := a.Store.CountOpenMiningCases(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]int{"count": open})
}

func (a *API) decideMining(do func(ctx context.Context, id, by int64) error) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if err := do(r.Context(), id, currentUser(r).ID); err != nil {
			return err
		}
		m, err := a.Store.MiningCaseByID(r.Context(), id)
		if err != nil {
			return err
		}
		return ok(w, http.StatusAccepted, m)
	}
}
