// Package app wires the services together.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/backup"
	"github.com/rendratry/heycloud-backend/internal/config"
	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/dns"
	"github.com/rendratry/heycloud-backend/internal/github"
	"github.com/rendratry/heycloud-backend/internal/handler"
	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/payment"
	"github.com/rendratry/heycloud-backend/internal/projectzip"
	"github.com/rendratry/heycloud-backend/internal/registrar"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

type App struct {
	Handler     http.Handler
	Google      *service.Google
	Billing     *service.Billing
	Nodes       *service.Nodes
	Monitoring  *service.Monitoring
	Mail        *service.Mail
	Deployments *service.Deployments
	Alerts      *service.Alerts
	Mining      *service.Mining
	Uploads     *service.Uploads
	Photos      *service.Photos
	wg          sync.WaitGroup
}

func New(cfg *config.Config, store *repository.Store, cipher *crypto.Cipher) (*App, error) {
	live := cfg.OrchestratorMode == config.ModeLive
	var executor interface {
		orchestrator.NodeExecutor
		orchestrator.Monitor
		orchestrator.MinerScanner
	} = orchestrator.MockExecutor{StepDelay: 700 * time.Millisecond}
	if live {
		executor = orchestrator.SSHExecutor{ACMEEmail: cfg.ACMEEmail}
	}
	var health orchestrator.HealthChecker = orchestrator.AlwaysUp{}
	if live {
		health = orchestrator.NetChecker{}
	}
	var gateway payment.PaymentGateway
	var mock *payment.MockGateway
	switch {
	case cfg.HasIPaymu():
		gateway = payment.NewIPaymu(cfg.IPaymuEnv, cfg.IPaymuVA, cfg.IPaymuAPIKey, cfg.IPaymuCallbackURL)
	case cfg.UseMockPayments():
		mock = &payment.MockGateway{WebURL: cfg.WebURL}
		gateway = mock
	default:
		gateway = payment.Manual{}
		slog.Warn("IPAYMU_VA or IPAYMU_API_KEY is not set: clients cannot pay online, and staff confirms payments at /admin/orders")
	}
	var domains registrar.Registrar = &registrar.Mock{}
	// Nobody may pay for a domain that is not registered for real.
	sellsDomains := cfg.Env == "development"
	if cfg.RNAAPIKey != "" {
		domains, sellsDomains = registrar.NewRNA(cfg.RNAResellerID, cfg.RNAAPIKey), true
	} else if !sellsDomains {
		slog.Warn("RNA_API_KEY is not set: domain checks are simulated and no domains are sold")
	}
	var records *dns.Cloudflare
	if cfg.CloudflareAPIToken != "" {
		records = dns.NewCloudflare(cfg.CloudflareAPIToken, cfg.CloudflareZoneID, cfg.Env)
	} else if live {
		slog.Warn("CLOUDFLARE_API_TOKEN is not set: create the DNS record of every subdomain by hand")
	}

	mailer := &service.Mail{Store: store, Cipher: cipher, Sender: NewSender(cfg), WebURL: cfg.WebURL}
	if !mailer.Enabled() {
		slog.Warn("SMTP_HOST is not set: no emails are sent and passwords cannot be reset")
	}

	auth, err := service.NewAuth(store, cfg.JWTSecret, cfg.JWTTTL)
	if err != nil {
		return nil, err
	}
	nodes := &service.Nodes{Store: store, Cipher: cipher, Executor: executor, Monitor: executor, ValidateKeys: live}
	monitoring := &service.Monitoring{Store: store, Nodes: nodes, Monitor: executor, SitesDomain: cfg.SitesDomain}
	uploads := &service.Uploads{Store: store, Dir: cfg.UploadDir, Enabled: cfg.AcceptsUploads()}
	if cfg.ClamAVAddr != "" {
		uploads.Scanner = projectzip.ClamAV{Addr: cfg.ClamAVAddr}
	} else {
		slog.Warn("CLAMAV_ADDR is not set: ZIP uploads are not scanned for viruses, and are only accepted in development")
	}
	if err := uploads.Prepare(); err != nil {
		return nil, err
	}
	photos := &service.Photos{Store: store, Dir: filepath.Join(cfg.UploadDir, "photos")}
	if err := photos.Prepare(); err != nil {
		return nil, err
	}
	deployments := &service.Deployments{Uploads: uploads, Photos: photos, Store: store, Nodes: nodes, Executor: executor, DNS: records,
		SitesDomain: cfg.SitesDomain, Workers: cfg.DeployWorkers, SSLAttempts: 6, SSLWait: 5 * time.Second}
	if err := addBackups(deployments, cfg); err != nil {
		return nil, err
	}
	if live {
		// Not the resolver of the C library, which hides the CNAME of a name.
		deployments.Resolver = &net.Resolver{PreferGo: true}
	}
	deployments.Mail = mailer
	deployments.GitHub = &service.GitHub{Store: store, Cipher: cipher, Client: github.New(), Secret: cfg.JWTSecret, APIURL: cfg.APIURL, WebURL: cfg.WebURL}
	billing := &service.Billing{Store: store, Gateway: gateway, Deployments: deployments, Mail: mailer, SitesDomain: cfg.SitesDomain, WebURL: cfg.WebURL,
		Registrar: domains, DomainSales: sellsDomains}
	billing.Init()

	alerts := &service.Alerts{Store: store, Checker: health, Mail: mailer, SitesDomain: cfg.SitesDomain, Recipients: cfg.AlertEmails}
	mining := &service.Mining{Store: store, Nodes: nodes, Deployments: deployments, Scanner: executor, Alerts: alerts, SitesDomain: cfg.SitesDomain}
	if live {
		mining.Resolver = net.DefaultResolver
	}

	var google *service.Google
	if cfg.GoogleClientID != "" {
		google = service.NewGoogle(auth, cfg.GoogleClientID, cfg.GoogleClientSecret, cfg.GoogleRedirectURL)
	}

	twoStep := &service.TwoStep{Auth: auth, Cipher: cipher, Mail: mailer}
	api := &handler.API{Config: cfg, Store: store, Auth: auth, Google: google, Passwords: &service.Passwords{Auth: auth, Mail: mailer},
		TwoStep:  twoStep,
		Accounts: &service.Accounts{Auth: auth, TwoStep: twoStep, Mail: mailer, Deployments: deployments, Uploads: uploads, Photos: photos}, Nodes: nodes, Deployments: deployments, Billing: billing,
		Templates: &service.Templates{Store: store}, Vouchers: &service.Vouchers{Store: store}, Monitoring: monitoring, Alerts: alerts, Mining: mining, Uploads: uploads, Photos: photos,
		Admins: &service.Admins{Store: store}, Analytics: &service.Analytics{Store: store}, Tickets: &service.Tickets{Store: store, Mail: mailer},
		Mock: mock}
	routes, err := api.Routes()
	return &App{Handler: routes, Google: google, Billing: billing, Nodes: nodes, Monitoring: monitoring, Mail: mailer, Deployments: deployments, Alerts: alerts, Mining: mining, Uploads: uploads, Photos: photos}, err
}

// NewSender returns nil when no mail service is configured.
func NewSender(cfg *config.Config) mail.Sender {
	development := cfg.Env == "development"
	switch {
	case cfg.SMTPHost != "":
		return mail.SMTP{Host: cfg.SMTPHost, Port: cfg.SMTPPort, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword,
			From: cfg.MailFrom, ReplyTo: cfg.MailReplyTo, AllowPlaintext: development}
	case development:
		return mail.Log{}
	}
	return nil
}

func addBackups(d *service.Deployments, cfg *config.Config) (err error) {
	var storage backup.Storage = backup.Dir(filepath.Join(os.TempDir(), "heycloud-simulated-backups"))
	if cfg.OrchestratorMode == config.ModeLive {
		if cfg.Backup.Endpoint == "" {
			slog.Warn("BACKUP_S3_ENDPOINT is not set: client databases and files are not backed up")
			return nil
		}
		if storage, err = backup.NewS3(cfg.Backup); err != nil {
			return fmt.Errorf("backup storage: %w", err)
		}
	}
	d.RetentionDays, d.FilesRetentionDays = cfg.BackupRetentionDays, cfg.BackupFilesRetentionDays
	d.Backups, err = backup.NewVault(storage, cfg.EncryptionKey, cfg.Env)
	return err
}

// Start runs the background work until ctx is cancelled.
func (a *App) Start(ctx context.Context) error {
	if err := a.Deployments.Start(ctx); err != nil {
		return err
	}
	if err := a.Nodes.Start(ctx); err != nil {
		return err
	}
	a.wg.Go(func() { a.Billing.Run(ctx) })
	a.wg.Go(func() { a.Monitoring.Run(ctx) })
	a.wg.Go(func() { a.Alerts.Run(ctx) })
	a.wg.Go(func() { a.Mining.Run(ctx) })
	a.wg.Go(func() { a.Mail.Run(ctx) })
	a.wg.Go(func() { a.Uploads.Run(ctx) })
	a.wg.Go(func() { a.Photos.Run(ctx) })
	return nil
}

func (a *App) Wait() {
	a.Deployments.Wait()
	a.Nodes.Wait()
	a.wg.Wait()
}
