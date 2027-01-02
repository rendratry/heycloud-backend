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
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

const webhookPath = "/api/v1/webhooks/ipaymu"

type API struct {
	Config *config.Config
	Store  *repository.Store
	Auth   *service.Auth
	// Google is nil when Google sign-in is not configured.
	Google      *service.Google
	Passwords   *service.Passwords
	TwoStep     *service.TwoStep
	Accounts    *service.Accounts
	Nodes       *service.Nodes
	Deployments *service.Deployments
	Uploads     *service.Uploads
	Photos      *service.Photos
	Billing     *service.Billing
	Templates   *service.Templates
	Vouchers    *service.Vouchers
	Admins      *service.Admins
	Monitoring  *service.Monitoring
	Alerts      *service.Alerts
	Mining      *service.Mining
	Analytics   *service.Analytics
	Tickets     *service.Tickets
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
	csrf.AddInsecureBypassPattern("POST " + service.GitHubWebhookPath)
	csrf.SetDenyHandler(endpoint(func(http.ResponseWriter, *http.Request) error {
		return domain.E(domain.KindForbidden, "origin_not_allowed", "this origin may not call the API")
	}))

	r := chi.NewRouter()
	if a.Config.TrustProxyHeaders {
		r.Use(realIP)
	}
	r.Use(trace, a.secureHeaders)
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
	// Generous, because all pushes come from a few addresses of GitHub.
	r.With(limit(1200, time.Minute)).Method(http.MethodPost, service.GitHubWebhookPath, endpoint(a.githubWebhook))

	r.Route("/api/v1", func(r chi.Router) {
		get(r, "/packages", a.listPackages)
		get(r, "/backup-policy", a.backupPolicy)
		get(r, "/payment-options", a.paymentOptions)
		get(r, "/avatars/{key}", a.getAvatar)
		get(r, "/photos/{name}", a.getPhoto)
		get(r, "/addons", a.listAddons)
		get(r, "/templates", a.listTemplates)
		get(r, "/templates/{id}/preview", a.previewTemplate)
		r.Group(func(r chi.Router) {
			r.Use(limit(60, time.Minute))
			get(r, "/domains/check", a.checkDomain)
			get(r, "/domains/prices", a.domainPrices)
			get(r, "/vouchers/offer", a.publicOffer)
			get(r, "/subdomains/check", a.checkSubdomain)
		})
		r.Group(func(r chi.Router) {
			r.Use(limit(10, time.Minute))
			post(r, "/auth/register", a.register)
			post(r, "/auth/login", a.login)
			post(r, "/auth/password/forgot", a.forgotPassword)
			post(r, "/auth/password/reset", a.resetPassword)
			post(r, "/auth/email/confirm", a.confirmEmail)
			post(r, "/auth/email/verify", a.verifyEmail)
		})
		r.Group(func(r chi.Router) {
			// TwoStep limits the wrong codes of an account by itself.
			r.Use(limit(20, time.Minute))
			post(r, "/auth/two-step/verify", a.twoStepVerify)
			get(r, "/auth/two-step/setup", a.twoStepSetup)
			post(r, "/auth/two-step/enable", a.twoStepEnable)
			post(r, "/auth/two-step/unlock", a.twoStepUnlock)
			r.Group(func(r chi.Router) {
				r.Use(a.requireUser)
				get(r, "/auth/two-step", a.twoStepStatus)
				post(r, "/auth/two-step/recovery-codes", a.twoStepRenewCodes)
				post(r, "/auth/two-step/replace", a.twoStepReplace)
				post(r, "/auth/two-step/start", a.twoStepStart)
				post(r, "/auth/two-step/disable", a.twoStepDisable)
			})
		})
		post(r, "/auth/logout", a.logout)
		get(r, "/auth/providers", a.authProviders)
		r.Group(func(r chi.Router) {
			// One sign-in takes up to four of these.
			r.Use(limit(60, time.Minute))
			get(r, "/auth/google/start", a.googleStart)
			get(r, "/auth/google/callback", a.googleCallback)
			get(r, "/auth/google/pending", a.googlePending)
			post(r, "/auth/google/register", a.googleRegister)
		})

		r.Group(func(r chi.Router) {
			r.Use(a.requireUser)
			get(r, "/auth/me", a.me)
			r.Method(http.MethodPut, "/auth/me/language", endpoint(a.setLanguage))
			r.Route("/account", func(r chi.Router) {
				r.Use(requireClient)
				get(r, "/", a.getAccount)
				r.Method(http.MethodDelete, "/avatar", endpoint(a.deleteAvatar))
				r.Method(http.MethodPut, "/billing", accountChange(a, func(r *http.Request, u domain.User, in service.BillingInput) error {
					return a.Accounts.SaveBilling(r.Context(), u.ID, in)
				}))
				r.Method(http.MethodPut, "/emails", accountChange(a, func(r *http.Request, u domain.User, in service.EmailChoicesInput) error {
					return a.Accounts.SaveEmailChoices(r.Context(), u.ID, in)
				}))
				r.Group(func(r chi.Router) {
					// These check the password, or cost much work.
					r.Use(limit(10, time.Minute))
					r.Method(http.MethodPut, "/profile", accountChange(a, func(r *http.Request, u domain.User, in service.ProfileInput) error {
						return a.Accounts.SaveProfile(r.Context(), u, in)
					}))
					r.Method(http.MethodPut, "/avatar", endpoint(a.saveAvatar))
					r.Method(http.MethodPut, "/password", endpoint(a.changePassword))
					post(r, "/email", a.requestEmail)
					post(r, "/email/verification", a.requestVerification)
					post(r, "/sessions/end-others", a.endOtherSessions)
					post(r, "/google", a.connectGoogle)
					post(r, "/google/disconnect", accountChange(a, func(r *http.Request, u domain.User, in service.PasswordInput) error {
						return a.Accounts.DisconnectGoogle(r.Context(), u, in)
					}))
					get(r, "/export", a.exportAccount)
					post(r, "/delete", a.deleteAccount)
				})
			})
			// One budget for everything that accepts a voucher code, so that
			// codes cannot be guessed.
			r.Group(func(r chi.Router) {
				r.Use(limit(30, time.Minute))
				post(r, "/vouchers/check", a.checkVoucher)
				post(r, "/orders", a.createOrder)
				post(r, "/deployments/{id}/database", a.addDatabase)
			})
			get(r, "/vouchers/welcome", a.welcomeOffer)
			r.Route("/github", func(r chi.Router) {
				r.Use(requireClient)
				// Most of these ask GitHub.
				r.Use(limit(60, time.Minute))
				get(r, "/", a.githubConnection)
				r.Method(http.MethodDelete, "/", endpoint(a.githubDisconnect))
				get(r, "/connect", a.githubConnect)
				get(r, "/callback", a.githubCallback)
				get(r, "/install", a.githubInstall)
				get(r, "/installed", a.githubInstalled)
				get(r, "/repositories", a.githubRepositories)
				get(r, "/branches", a.githubBranches)
			})
			get(r, "/uploads/rules", a.uploadRules)
			r.With(limit(10, time.Minute)).Method(http.MethodPost, "/uploads", endpoint(a.createUpload))
			get(r, "/deployments", a.listDeployments)
			get(r, "/deployments/{id}", a.getDeployment)
			r.Method(http.MethodPatch, "/deployments/{id}", endpoint(a.updateDeployment))
			get(r, "/deployments/{id}/logs", a.deploymentLogs)
			get(r, "/deployments/{id}/visits", a.deploymentVisits)
			// These read from the node.
			r.With(limit(60, time.Minute)).Method(http.MethodGet, "/deployments/{id}/usage", endpoint(a.deploymentUsage))
			get(r, "/deployments/{id}/content", a.getContent)
			r.Method(http.MethodPut, "/deployments/{id}/content", endpoint(a.updateContent))
			r.With(limit(60, time.Minute)).Method(http.MethodPost, "/deployments/{id}/content/preview", endpoint(a.previewContent))
			r.With(limit(60, time.Minute)).Method(http.MethodPost, "/deployments/{id}/photos", endpoint(a.savePhoto))
			get(r, "/deployments/{id}/storage", a.getStorage)
			get(r, "/deployments/{id}/app", a.getApp)
			r.Method(http.MethodPut, "/deployments/{id}/app", endpoint(a.updateApp))
			post(r, "/deployments/{id}/redeploy", a.redeploy)
			// Asks the Docker registry or Git server, through the node.
			r.With(limit(20, time.Minute)).Method(http.MethodGet, "/deployments/{id}/update", endpoint(a.checkUpdate))
			post(r, "/deployments/{id}/update", a.updateToLatest)
			r.Method(http.MethodPut, "/deployments/{id}/auto-deploy", endpoint(a.setAutoDeploy))
			get(r, "/deployments/{id}/database", a.getDatabase)
			r.With(limit(30, time.Minute)).Method(http.MethodPut, "/deployments/{id}/database/access", endpoint(a.setDatabaseAccess))
			post(r, "/deployments/{id}/renewal", a.renew(a.ownDeployment, false))
			post(r, "/deployments/{id}/database/renewal", a.renew(a.ownDeployment, true))
			get(r, "/deployments/{id}/upgrade", a.upgrades(false))
			get(r, "/deployments/{id}/database/upgrade", a.upgrades(true))
			r.Group(func(r chi.Router) {
				// Each of these can create an invoice and an email.
				r.Use(limit(20, time.Minute))
				post(r, "/deployments/{id}/upgrade", a.upgrade(false))
				post(r, "/deployments/{id}/database/upgrade", a.upgrade(true))
				post(r, "/deployments/{id}/storage", a.addStorage)
				r.Method(http.MethodPut, "/deployments/{id}/storage/renewal", endpoint(a.keepStorage))
				post(r, "/deployments/{id}/backups/addon", a.buyBackups)
				r.Method(http.MethodPut, "/deployments/{id}/backups/addon/renewal", endpoint(a.keepBackups))
			})
			get(r, "/deployments/{id}/backups", a.listBackups)
			get(r, "/deployments/{id}/backups/addon", a.backupPlan)
			r.With(limit(10, time.Minute)).Method(http.MethodPost, "/deployments/{id}/restore", endpoint(a.restoreBackup))
			r.With(limit(10, time.Minute)).Method(http.MethodGet, "/deployments/{id}/backups/{backup}/download", endpoint(a.downloadBackup))
			r.Group(func(r chi.Router) {
				// These cause DNS lookups.
				r.Use(limit(30, time.Minute))
				r.Method(http.MethodPut, "/deployments/{id}/domain", endpoint(a.setDomain))
				r.Method(http.MethodDelete, "/deployments/{id}/domain", endpoint(a.removeDomain))
				post(r, "/deployments/{id}/domain/check", a.checkDomainDNS)
			})
			get(r, "/domains", a.listDomains)
			r.Group(func(r chi.Router) {
				// Each of these can create an invoice, and a purchase asks the registrar.
				r.Use(limit(20, time.Minute))
				post(r, "/deployments/{id}/domain/purchase", a.buyDomain)
				post(r, "/domains/{id}/renewal", a.renewDomain)
			})
			r.Group(func(r chi.Router) {
				// These ask the registrar.
				r.Use(limit(60, time.Minute))
				get(r, "/domains/{id}/records", a.domainRecords)
				post(r, "/domains/{id}/records", a.addDomainRecord)
				r.Method(http.MethodPut, "/domains/{id}/records/{record}", endpoint(a.changeDomainRecord))
				r.Method(http.MethodDelete, "/domains/{id}/records/{record}", endpoint(a.deleteDomainRecord))
				r.Method(http.MethodPut, "/domains/{id}/google-mail", endpoint(a.useGoogleMail))
				r.Method(http.MethodPut, "/domains/{id}/nameservers", endpoint(a.setNameservers))
			})
			get(r, "/invoices", a.listInvoices)
			get(r, "/invoices/{id}", a.getInvoice)
			get(r, "/invoices/{id}/pdf", a.downloadInvoice)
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

			r.Route("/admin", func(admin chi.Router) {
				// Routes on r are for superadmins only. To let a superadmin assign
				// a route to admins, register it on the router of its feature.
				r := admin.With(requireSuperadmin)
				feature := func(name string) chi.Router { return admin.With(allow(name)) }
				overview := feature(domain.FeatureOverview)
				nodes := feature(domain.FeatureNodes)
				monitoring := feature(domain.FeatureMonitoring)
				deployments := feature(domain.FeatureDeployments)
				backups := feature(domain.FeatureBackups)
				security := feature(domain.FeatureSecurity)
				orders := feature(domain.FeatureOrders)
				domains := feature(domain.FeatureDomains)
				customers := feature(domain.FeatureCustomers)
				packages := feature(domain.FeaturePackages)
				vouchers := feature(domain.FeatureVouchers)
				templates := feature(domain.FeatureTemplates)
				support := feature(domain.FeatureSupport)

				get(r, "/admins", a.adminListAdmins)
				post(r, "/admins", a.adminCreateAdmin)
				r.Method(http.MethodPut, "/admins/{id}", endpoint(a.adminUpdateAdmin))
				r.Method(http.MethodDelete, "/admins/{id}", endpoint(a.adminDeleteAdmin))
				r.Method(http.MethodDelete, "/admins/{id}/two-step", endpoint(a.adminResetTwoStep))

				get(r, "/github", a.adminGitHub)
				post(r, "/github", a.adminRegisterGitHub)
				get(r, "/github/registered", a.adminGitHubRegistered)
				r.Method(http.MethodDelete, "/github", endpoint(a.adminDeleteGitHub))

				get(overview, "/overview", a.adminOverview)
				get(overview, "/analytics", a.adminAnalytics)

				get(customers, "/customers", a.adminListCustomers)
				get(customers, "/customers/{id}", a.adminGetCustomer)
				post(customers, "/customers/{id}/two-step-unlock", a.adminSendTwoStepUnlock)

				get(admin.With(allow(domain.FeatureNodes, domain.FeatureMonitoring, domain.FeatureDeployments, domain.FeatureBackups)), "/nodes", a.adminListNodes)
				post(nodes, "/nodes", a.adminCreateNode)
				get(nodes, "/nodes/{id}", a.adminGetNode)
				nodes.Method(http.MethodPut, "/nodes/{id}", endpoint(a.adminUpdateNode))
				nodes.Method(http.MethodDelete, "/nodes/{id}", endpoint(a.adminDeleteNode))
				post(nodes, "/nodes/{id}/test", a.adminTestNode)
				post(nodes, "/nodes/{id}/setup", a.adminSetupNode)
				get(nodes, "/nodes/{id}/logs", a.adminNodeLogs)
				get(nodes, "/nodes/{id}/evacuation", a.adminEvacuation)
				post(nodes, "/nodes/{id}/evacuation", a.adminEvacuate)
				post(nodes, "/nodes/{id}/evacuation/cancel", a.adminChangeEvacuation(a.Deployments.CancelEvacuation))
				post(nodes, "/nodes/{id}/evacuation/finish", a.adminChangeEvacuation(a.Deployments.FinishEvacuation))

				get(monitoring, "/monitoring/nodes", a.adminNodeMetrics)
				get(monitoring, "/monitoring/nodes/{id}", a.adminNodeSeries)
				get(monitoring, "/monitoring/sites", a.adminSiteUsage)
				get(monitoring, "/monitoring/sites/{id}", a.adminSiteSeries)
				get(monitoring, "/monitoring/incidents", a.adminIncidents)
				post(monitoring, "/monitoring/alerts/test", a.adminTestAlert)

				get(deployments, "/deployments", a.adminListDeployments)
				get(admin.With(allow(domain.FeatureDeployments, domain.FeatureMonitoring)), "/deployments/{id}", a.adminGetDeployment)
				get(deployments, "/deployments/{id}/logs", a.adminDeploymentLogs)
				deployments.Method(http.MethodPut, "/deployments/{id}/node", endpoint(a.adminAssignNode))
				post(deployments, "/deployments/{id}/move/cancel", a.adminMove(a.Deployments.CancelMove))
				post(deployments, "/deployments/{id}/move/finish", a.adminMove(a.Deployments.FinishMove))
				post(deployments, "/deployments/{id}/provision", a.adminProvision)
				post(deployments, "/deployments/{id}/renewal", a.renew(a.anyDeployment, false))
				post(deployments, "/deployments/{id}/database/renewal", a.renew(a.anyDeployment, true))
				for _, action := range []string{domain.ActionRestart, domain.ActionSuspend, domain.ActionUnsuspend} {
					post(deployments, "/deployments/{id}/"+action, a.adminAction(action))
				}

				get(backups, "/backups", a.adminListProtected)
				get(backups, "/backups/summary", a.adminBackupSummary)
				post(backups, "/backups/check", a.adminCheckStorage)
				get(backups, "/backups/{id}", a.adminListBackups)
				post(backups, "/backups/{id}/run", a.adminRunBackup)
				post(backups, "/backups/{id}/restore", a.adminRestoreBackup)

				get(security, "/security/mining", a.adminMining)
				get(security, "/security/mining/summary", a.adminMiningSummary)
				post(security, "/security/mining/{id}/suspend", a.decideMining(a.Mining.Suspend))
				post(security, "/security/mining/{id}/safe", a.decideMining(a.Mining.MarkSafe))
				post(security, "/security/mining/{id}/restore", a.decideMining(a.Mining.Restore))

				get(packages, "/packages", a.adminListPackages)
				post(packages, "/packages", a.adminCreatePackage)
				packages.Method(http.MethodPut, "/packages/{id}", endpoint(a.adminUpdatePackage))

				get(packages, "/addons", a.adminListAddons)
				post(packages, "/addons", a.adminCreateAddon)
				packages.Method(http.MethodPut, "/addons/{id}", endpoint(a.adminUpdateAddon))

				get(templates, "/templates", a.adminListTemplates)
				post(templates, "/templates", a.adminCreateTemplate)
				post(templates, "/templates/preview", a.adminPreviewTemplate)
				get(templates, "/templates/{id}", a.adminGetTemplate)
				templates.Method(http.MethodPut, "/templates/{id}", endpoint(a.adminUpdateTemplate))
				templates.Method(http.MethodDelete, "/templates/{id}", endpoint(a.adminDeleteTemplate))

				get(vouchers, "/vouchers", a.adminListVouchers)
				post(vouchers, "/vouchers", a.adminCreateVoucher)
				get(vouchers, "/vouchers/{id}", a.adminGetVoucher)
				vouchers.Method(http.MethodPut, "/vouchers/{id}", endpoint(a.adminUpdateVoucher))
				vouchers.Method(http.MethodDelete, "/vouchers/{id}", endpoint(a.adminDeleteVoucher))

				get(support, "/tickets", a.adminListTickets)
				get(support, "/tickets/summary", a.adminTicketSummary)
				get(support, "/tickets/{id}", ticketAction(staff, a.Tickets.Get))
				post(support, "/tickets/{id}/messages", a.replyTicket(staff))
				post(support, "/tickets/{id}/close", ticketAction(staff, a.Tickets.Close))

				get(domains, "/domains", a.adminListDomains)
				post(domains, "/domains/{id}/retry", a.adminRetryDomain)
				get(domains, "/domains/prices", a.adminDomainPrices)
				domains.Method(http.MethodPut, "/domains/prices", endpoint(a.adminSaveDomainPrice))

				get(orders, "/invoices", a.adminListInvoices)
				post(orders, "/invoices/{id}/mark-paid", a.adminMarkPaid)
				post(orders, "/invoices/{id}/cancel", a.adminCancelInvoice)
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
