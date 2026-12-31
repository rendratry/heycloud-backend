// Package handler exposes the REST API.
package handler

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"

	"github.com/rendratry/heycloud-backend/internal/config"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/payment"
	"github.com/rendratry/heycloud-backend/internal/registrar"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

const webhookPath = "/api/v1/webhooks/ipaymu"

type API struct {
	Config      *config.Config
	Store       *repository.Store
	Auth        *service.Auth
	Nodes       *service.Nodes
	Deployments *service.Deployments
	Billing     *service.Billing
	Templates   *service.Templates
	Vouchers    *service.Vouchers
	Tickets     *service.Tickets
	Registrar   registrar.Registrar
	// Mock is set only while the mock payment gateway is in use.
	Mock *payment.MockGateway
}

func (a *API) Routes() (http.Handler, error) {
	// Client sites live on sibling subdomains, which browsers treat as
	// same-site, so SameSite cookies alone do not stop CSRF from them.
	csrf := http.NewCrossOriginProtection()
	for _, origin := range a.Config.AllowedOrigins {
		if err := csrf.AddTrustedOrigin(origin); err != nil {
			return nil, err
		}
	}
	csrf.AddInsecureBypassPattern("POST " + webhookPath)
	csrf.SetDenyHandler(endpoint(func(http.ResponseWriter, *http.Request) error {
		return domain.E(domain.KindForbidden, "origin_not_allowed", "this origin may not call the API")
	}))

	r := chi.NewRouter()
	if a.Config.TrustProxyHeaders {
		r.Use(realIP)
	}
	r.Use(trace)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   a.Config.AllowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE"},
		AllowedHeaders:   []string{"Content-Type"},
		ExposedHeaders:   []string{"X-Request-ID", "Retry-After"},
		AllowCredentials: true,
		MaxAge:           600,
	}))
	r.Use(csrf.Handler)
	r.NotFound(endpoint(func(http.ResponseWriter, *http.Request) error { return domain.NotFound("route") }).ServeHTTP)
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": errorBody{Code: "method_not_allowed", Message: "method not allowed"}})
	})

	get := func(r chi.Router, p string, e endpoint) { r.Method(http.MethodGet, p, e) }
	post := func(r chi.Router, p string, e endpoint) { r.Method(http.MethodPost, p, e) }

	get(r, "/healthz", a.health)
	r.With(limit(120, time.Minute)).Method(http.MethodPost, webhookPath, endpoint(a.ipaymuWebhook))

	r.Route("/api/v1", func(r chi.Router) {
		get(r, "/packages", a.listPackages)
		get(r, "/templates", a.listTemplates)
		get(r, "/templates/{id}/preview", a.previewTemplate)
		r.Group(func(r chi.Router) {
			r.Use(limit(60, time.Minute))
			get(r, "/domains/check", a.checkDomain)
			get(r, "/subdomains/check", a.checkSubdomain)
		})
		r.Group(func(r chi.Router) {
			r.Use(limit(10, time.Minute))
			post(r, "/auth/register", a.register)
			post(r, "/auth/login", a.login)
		})
		post(r, "/auth/logout", a.logout)

		r.Group(func(r chi.Router) {
			r.Use(a.requireUser)
			get(r, "/auth/me", a.me)
			// One budget for everything that accepts a voucher code, so that
			// codes cannot be guessed.
			r.Group(func(r chi.Router) {
				r.Use(limit(30, time.Minute))
				post(r, "/vouchers/check", a.checkVoucher)
				post(r, "/orders", a.createOrder)
				post(r, "/deployments/{id}/database", a.addDatabase)
			})
			get(r, "/deployments", a.listDeployments)
			get(r, "/deployments/{id}", a.getDeployment)
			r.Method(http.MethodPatch, "/deployments/{id}", endpoint(a.updateDeployment))
			get(r, "/deployments/{id}/logs", a.deploymentLogs)
			get(r, "/deployments/{id}/content", a.getContent)
			r.Method(http.MethodPut, "/deployments/{id}/content", endpoint(a.updateContent))
			get(r, "/deployments/{id}/app", a.getApp)
			r.Method(http.MethodPut, "/deployments/{id}/app", endpoint(a.updateApp))
			post(r, "/deployments/{id}/redeploy", a.redeploy)
			get(r, "/deployments/{id}/database", a.getDatabase)
			get(r, "/invoices", a.listInvoices)
			get(r, "/invoices/{id}", a.getInvoice)
			post(r, "/invoices/{id}/pay", a.payInvoice)
			if a.Mock != nil {
				post(r, "/dev/invoices/{id}/simulate-payment", a.simulatePayment)
			}

			get(r, "/tickets", a.listTickets)
			get(r, "/tickets/summary", a.ticketSummary)
			get(r, "/tickets/{id}", ticketAction(client, a.Tickets.Get))
			post(r, "/tickets/{id}/close", ticketAction(client, a.Tickets.Close))
			r.Group(func(r chi.Router) {
				r.Use(limit(20, time.Minute))
				post(r, "/tickets", a.createTicket)
				post(r, "/tickets/{id}/messages", a.replyTicket(client))
			})

			r.Route("/admin", func(r chi.Router) {
				r.Use(requireSuperadmin)
				get(r, "/overview", a.adminOverview)

				get(r, "/nodes", a.adminListNodes)
				post(r, "/nodes", a.adminCreateNode)
				get(r, "/nodes/{id}", a.adminGetNode)
				r.Method(http.MethodPut, "/nodes/{id}", endpoint(a.adminUpdateNode))
				r.Method(http.MethodDelete, "/nodes/{id}", endpoint(a.adminDeleteNode))
				post(r, "/nodes/{id}/test", a.adminTestNode)

				get(r, "/deployments", a.adminListDeployments)
				get(r, "/deployments/{id}", a.adminGetDeployment)
				get(r, "/deployments/{id}/logs", a.adminDeploymentLogs)
				r.Method(http.MethodPut, "/deployments/{id}/node", endpoint(a.adminAssignNode))
				post(r, "/deployments/{id}/provision", a.adminProvision)
				for _, action := range []string{domain.ActionRestart, domain.ActionSuspend, domain.ActionUnsuspend} {
					post(r, "/deployments/{id}/"+action, a.adminAction(action))
				}

				get(r, "/packages", a.adminListPackages)
				post(r, "/packages", a.adminCreatePackage)
				r.Method(http.MethodPut, "/packages/{id}", endpoint(a.adminUpdatePackage))

				get(r, "/templates", a.adminListTemplates)
				post(r, "/templates", a.adminCreateTemplate)
				post(r, "/templates/preview", a.adminPreviewTemplate)
				get(r, "/templates/{id}", a.adminGetTemplate)
				r.Method(http.MethodPut, "/templates/{id}", endpoint(a.adminUpdateTemplate))
				r.Method(http.MethodDelete, "/templates/{id}", endpoint(a.adminDeleteTemplate))

				get(r, "/vouchers", a.adminListVouchers)
				post(r, "/vouchers", a.adminCreateVoucher)
				get(r, "/vouchers/{id}", a.adminGetVoucher)
				r.Method(http.MethodPut, "/vouchers/{id}", endpoint(a.adminUpdateVoucher))
				r.Method(http.MethodDelete, "/vouchers/{id}", endpoint(a.adminDeleteVoucher))

				get(r, "/tickets", a.adminListTickets)
				get(r, "/tickets/summary", a.adminTicketSummary)
				get(r, "/tickets/{id}", ticketAction(staff, a.Tickets.Get))
				post(r, "/tickets/{id}/messages", a.replyTicket(staff))
				post(r, "/tickets/{id}/close", ticketAction(staff, a.Tickets.Close))

				get(r, "/invoices", a.adminListInvoices)
				post(r, "/invoices/{id}/mark-paid", a.adminMarkPaid)
				post(r, "/invoices/{id}/cancel", a.adminCancelInvoice)
			})
		})
	})
	return r, nil
}

func (a *API) health(w http.ResponseWriter, r *http.Request) error {
	if err := a.Store.Ping(r.Context()); err != nil {
		return domain.E(domain.KindUnavailable, "database_unavailable", "database unavailable")
	}
	return ok(w, http.StatusOK, map[string]string{"status": "ok"})
}
