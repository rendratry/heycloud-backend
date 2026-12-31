package handler

import "net/http"

func (a *API) adminSetupNode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Nodes.RequestSetup(r.Context(), id); err != nil {
		return err
	}
	n, err := a.Nodes.Get(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusAccepted, viewNode(n))
}

func (a *API) adminNodeLogs(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	after, err := queryInt(r, "after_id")
	if err != nil {
		return err
	}
	logs, err := a.Store.NodeLogs(r.Context(), id, after, 500)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, logs)
}

func (a *API) adminNodeMetrics(w http.ResponseWriter, r *http.Request) error {
	states, err := a.Monitoring.States(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, states)
}

func (a *API) adminNodeSeries(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	series, err := a.Monitoring.NodeSeries(r.Context(), id, r.URL.Query().Get("range"))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, series)
}

func (a *API) adminSiteUsage(w http.ResponseWriter, r *http.Request) error {
	nodeID, err := queryInt(r, "node_id")
	if err != nil {
		return err
	}
	loads, err := a.Monitoring.SiteLoads(r.Context(), nodeID, r.URL.Query().Get("range"))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, loads)
}

func (a *API) adminSiteSeries(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	series, err := a.Monitoring.SiteSeries(r.Context(), id, r.URL.Query().Get("range"))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, series)
}

func (a *API) adminIncidents(w http.ResponseWriter, r *http.Request) error {
	report, err := a.Alerts.Report(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, report)
}

func (a *API) adminTestAlert(w http.ResponseWriter, r *http.Request) error {
	to, err := a.Alerts.SendTest(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusAccepted, map[string]any{"recipients": to})
}

// --- Client ----------------------------------------------------------------

func (a *API) deploymentVisits(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	days, err := a.Monitoring.Visits(r.Context(), d, r.URL.Query().Get("days"))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, days)
}

func (a *API) deploymentUsage(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	report, err := a.Monitoring.ClientReport(r.Context(), d, r.URL.Query().Get("range"))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, report)
}
