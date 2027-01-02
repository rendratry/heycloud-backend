// Package config loads and validates the environment.
package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/rendratry/heycloud-backend/internal/backup"
)

const (
	ModeMock = "mock"
	ModeLive = "live"
)

var zoneID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type Config struct {
	Env      string
	HTTPAddr string
	WebURL   string
	// APIURL is where browsers and GitHub reach this API.
	APIURL            string
	SitesDomain       string // of free client sites, apart from domain.CompanyDomain
	AllowedOrigins    []string
	TrustProxyHeaders bool

	// DBDSN is made from DB_HOST, DB_PORT, DB_NAME, DB_USER and DB_PASSWORD.
	DBDSN         string
	JWTSecret     []byte
	JWTTTL        time.Duration
	EncryptionKey []byte

	SuperadminName     string
	SuperadminEmail    string
	SuperadminPassword string

	OrchestratorMode string
	DeployWorkers    int
	// AlertEmails receive outages. Empty means every superadmin.
	AlertEmails []string
	ACMEEmail   string

	// UploadDir keeps the projects that clients send as a ZIP.
	UploadDir string
	// ClamAVAddr is the host:port of clamd.
	ClamAVAddr string

	// Both are empty when DNS records are made by hand.
	CloudflareAPIToken string
	CloudflareZoneID   string

	// Both are empty while domains are only sold in development, simulated.
	RNAResellerID string
	RNAAPIKey     string

	// Backup is empty when no storage for database backups is set.
	Backup backup.S3Config
	// BackupRetentionDays applies to databases without the backup add-on.
	BackupRetentionDays int
	// BackupFilesRetentionDays applies to the files of backends.
	BackupFilesRetentionDays int

	IPaymuEnv         string
	IPaymuVA          string
	IPaymuAPIKey      string
	IPaymuCallbackURL string

	GoogleClientID     string
	GoogleClientSecret string
	GoogleRedirectURL  string

	// SMTPHost is empty when emails are not sent.
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	MailFrom     string
	MailReplyTo  string

	// The business on PDF invoices. Empty fields are left out.
	InvoiceSellerName    string
	InvoiceSellerAddress string
	InvoiceSellerNPWP    string
	InvoiceSellerEmail   string
	InvoiceSellerPhone   string
}

// GoogleCallbackPath is where the API receives clients back from Google.
const GoogleCallbackPath = "/api/v1/auth/google/callback"

// AcceptsUploads is false when clients could upload files that no virus scanner
// has seen. Development makes do with the built-in checks.
func (c *Config) AcceptsUploads() bool { return c.ClamAVAddr != "" || c.Env == "development" }

func (c *Config) IsProduction() bool { return c.Env == "production" }

// HasIPaymu is false while one of the iPaymu credentials is missing.
func (c *Config) HasIPaymu() bool { return c.IPaymuVA != "" && c.IPaymuAPIKey != "" }

// UseMockPayments is only true in development, because mock payments let any
// client confirm their own invoice. Elsewhere, staff confirms every payment by
// hand while iPaymu is missing.
func (c *Config) UseMockPayments() bool { return !c.HasIPaymu() && c.Env == "development" }

// Load reads the process environment and reports every problem at once.
func Load() (*Config, error) {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	port := get("PORT", "3039")
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		fail("PORT must be a port number, such as 3039")
	}
	local := "http://localhost:" + port

	c := &Config{
		Env:                get("APP_ENV", "development"),
		HTTPAddr:           ":" + port,
		WebURL:             strings.TrimRight(get("WEB_URL", "http://localhost:3000"), "/"),
		APIURL:             strings.TrimRight(get("API_URL", local), "/"),
		SitesDomain:        strings.ToLower(get("SITES_DOMAIN", "heysite.cloud")),
		JWTSecret:          []byte(get("JWT_SECRET", "")),
		SuperadminName:     get("SUPERADMIN_NAME", "Hey Cloud Admin"),
		SuperadminEmail:    strings.ToLower(get("SUPERADMIN_EMAIL", "")),
		SuperadminPassword: os.Getenv("SUPERADMIN_PASSWORD"),
		OrchestratorMode:   get("ORCHESTRATOR_MODE", ModeMock),
		ACMEEmail:          get("ACME_EMAIL", ""),
		UploadDir:          get("UPLOAD_DIR", "data/uploads"),
		ClamAVAddr:         get("CLAMAV_ADDR", ""),
		CloudflareAPIToken: get("CLOUDFLARE_API_TOKEN", ""),
		CloudflareZoneID:   get("CLOUDFLARE_ZONE_ID", ""),
		RNAResellerID:      get("RNA_RESELLER_ID", ""),
		RNAAPIKey:          get("RNA_API_KEY", ""),
		Backup: backup.S3Config{Endpoint: get("BACKUP_S3_ENDPOINT", ""), Region: get("BACKUP_S3_REGION", ""), Bucket: get("BACKUP_S3_BUCKET", ""),
			AccessKeyID: get("BACKUP_S3_ACCESS_KEY_ID", ""), SecretAccessKey: get("BACKUP_S3_SECRET_ACCESS_KEY", "")},
		IPaymuEnv:          get("IPAYMU_ENV", "sandbox"),
		IPaymuVA:           get("IPAYMU_VA", ""),
		IPaymuAPIKey:       get("IPAYMU_API_KEY", ""),
		IPaymuCallbackURL:  get("IPAYMU_CALLBACK_URL", ""),
		GoogleClientID:     get("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret: get("GOOGLE_CLIENT_SECRET", ""),
		GoogleRedirectURL:  get("GOOGLE_REDIRECT_URL", local+GoogleCallbackPath),

		SMTPHost:     get("SMTP_HOST", ""),
		SMTPUsername: get("SMTP_USERNAME", ""),
		SMTPPassword: os.Getenv("SMTP_PASSWORD"),
		MailFrom:     get("MAIL_FROM", ""),
		MailReplyTo:  get("MAIL_REPLY_TO", ""),

		InvoiceSellerName:    get("INVOICE_SELLER_NAME", ""),
		InvoiceSellerAddress: get("INVOICE_SELLER_ADDRESS", ""),
		InvoiceSellerNPWP:    get("INVOICE_SELLER_NPWP", ""),
		InvoiceSellerEmail:   get("INVOICE_SELLER_EMAIL", ""),
		InvoiceSellerPhone:   get("INVOICE_SELLER_PHONE", ""),
	}

	switch c.Env {
	case "development", "staging", "production":
	default:
		fail("APP_ENV must be development, staging or production")
	}
	if u, err := url.Parse(c.APIURL); err != nil || u.Host == "" || u.Path != "" || u.Scheme != "https" && u.Scheme != "http" {
		fail("API_URL must be an origin such as https://api.heycloud.id")
	} else if c.Env != "development" && u.Scheme != "https" {
		fail("API_URL must start with https:// outside development")
	}
	// Development has cookies without "Secure" and payments that clients confirm
	// themselves, so a forgotten APP_ENV must not go online with it.
	if c.Env == "development" && strings.HasPrefix(c.WebURL, "https://") {
		fail("APP_ENV must be staging or production when WEB_URL starts with https://")
	}
	if c.Env != "development" && !strings.HasPrefix(c.WebURL, "https://") {
		fail("WEB_URL must start with https:// outside development")
	}
	origins := "https://heycloud.id,https://www.heycloud.id"
	if c.Env == "development" {
		origins = "http://localhost:3000"
	}
	for _, o := range strings.Split(get("CORS_ALLOWED_ORIGINS", origins), ",") {
		o = strings.TrimRight(strings.TrimSpace(o), "/")
		if u, err := url.Parse(o); err != nil || u.Scheme == "" || u.Host == "" || strings.Contains(o, "*") {
			fail("CORS_ALLOWED_ORIGINS: %q is not an exact origin", o)
			continue
		} else if c.Env != "development" && u.Scheme != "https" {
			fail("CORS_ALLOWED_ORIGINS: %q must start with https:// outside development", o)
			continue
		}
		c.AllowedOrigins = append(c.AllowedOrigins, o)
	}
	var err error
	if c.TrustProxyHeaders, err = strconv.ParseBool(get("TRUST_PROXY_HEADERS", "false")); err != nil {
		fail("TRUST_PROXY_HEADERS must be true or false")
	}
	if c.DBDSN, err = databaseDSN(); err != nil {
		errs = append(errs, err)
	}
	if len(c.JWTSecret) < 32 {
		fail("JWT_SECRET must be at least 32 bytes")
	}
	hours, err := strconv.Atoi(get("JWT_TTL_HOURS", "24"))
	if err != nil || hours < 1 {
		fail("JWT_TTL_HOURS must be a positive integer")
	}
	c.JWTTTL = time.Duration(hours) * time.Hour
	if c.EncryptionKey, err = ParseKey(get("ENCRYPTION_MASTER_KEY", "")); err != nil {
		fail("ENCRYPTION_MASTER_KEY: %w", err)
	}
	if (c.SuperadminEmail == "") != (c.SuperadminPassword == "") {
		fail("SUPERADMIN_EMAIL and SUPERADMIN_PASSWORD must be set together")
	}
	if n := len(c.SuperadminPassword); n > 0 && (n < 12 || n > 72) {
		fail("SUPERADMIN_PASSWORD must be 12 to 72 bytes")
	}
	if c.OrchestratorMode != ModeMock && c.OrchestratorMode != ModeLive {
		fail("ORCHESTRATOR_MODE must be mock or live")
	}
	if c.DeployWorkers, err = strconv.Atoi(get("DEPLOY_WORKERS", "3")); err != nil || c.DeployWorkers < 1 {
		fail("DEPLOY_WORKERS must be a positive integer")
	}
	for _, address := range strings.Split(get("ALERT_EMAILS", ""), ",") {
		if address = strings.TrimSpace(address); address == "" {
			continue
		}
		if parsed, err := mail.ParseAddress(address); err != nil || parsed.Address != address {
			fail("ALERT_EMAILS: %q is not an email address", address)
			continue
		}
		c.AlertEmails = append(c.AlertEmails, address)
	}
	if c.ClamAVAddr != "" {
		if _, _, err := net.SplitHostPort(c.ClamAVAddr); err != nil {
			fail("CLAMAV_ADDR must be host:port")
		}
	}
	if (c.CloudflareAPIToken == "") != (c.CloudflareZoneID == "") {
		fail("CLOUDFLARE_API_TOKEN and CLOUDFLARE_ZONE_ID must be set together")
	}
	if c.CloudflareZoneID != "" && !zoneID.MatchString(c.CloudflareZoneID) {
		fail("CLOUDFLARE_ZONE_ID must be the 32 character ID from the zone's Overview page")
	}
	// The nodes of the mock orchestrator have made-up addresses.
	if c.CloudflareAPIToken != "" && c.OrchestratorMode != ModeLive {
		fail("CLOUDFLARE_API_TOKEN needs ORCHESTRATOR_MODE=live")
	}
	if (c.RNAResellerID == "") != (c.RNAAPIKey == "") {
		fail("RNA_RESELLER_ID and RNA_API_KEY must be set together")
	}
	// Bought domains point at the nodes, and registrations cost real money.
	if c.RNAAPIKey != "" && c.OrchestratorMode != ModeLive {
		fail("RNA_API_KEY needs ORCHESTRATOR_MODE=live")
	}
	if c.BackupRetentionDays, err = strconv.Atoi(get("BACKUP_RETENTION_DAYS", "1")); err != nil || c.BackupRetentionDays < 1 {
		fail("BACKUP_RETENTION_DAYS must be a positive integer")
	}
	if c.BackupFilesRetentionDays, err = strconv.Atoi(get("BACKUP_FILES_RETENTION_DAYS", "7")); err != nil || c.BackupFilesRetentionDays < 1 {
		fail("BACKUP_FILES_RETENTION_DAYS must be a positive integer")
	}
	if b := c.Backup; b != (backup.S3Config{}) {
		// The region is optional, because many providers do not use it.
		if b.Endpoint == "" || b.Bucket == "" || b.AccessKeyID == "" || b.SecretAccessKey == "" {
			fail("BACKUP_S3_ENDPOINT, BACKUP_S3_BUCKET, BACKUP_S3_ACCESS_KEY_ID and BACKUP_S3_SECRET_ACCESS_KEY must be set together")
		}
		u, err := url.Parse(b.Endpoint)
		if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || strings.Trim(u.Path, "/") != "" {
			fail("BACKUP_S3_ENDPOINT must be an origin such as https://s3.example.com, without the bucket")
		} else if c.Env != "development" && u.Scheme != "https" {
			fail("BACKUP_S3_ENDPOINT must start with https:// outside development")
		}
		// The databases of the mock orchestrator do not exist.
		if c.OrchestratorMode != ModeLive {
			fail("BACKUP_S3_ENDPOINT needs ORCHESTRATOR_MODE=live")
		}
	}
	if c.IPaymuEnv != "sandbox" && c.IPaymuEnv != "production" {
		fail("IPAYMU_ENV must be sandbox or production")
	}
	if c.HasIPaymu() && c.IPaymuCallbackURL == "" {
		fail("IPAYMU_CALLBACK_URL is required with iPaymu credentials")
	}
	if (c.GoogleClientID == "") != (c.GoogleClientSecret == "") {
		fail("GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET must be set together")
	}
	if c.GoogleClientID != "" {
		u, err := url.Parse(c.GoogleRedirectURL)
		if err != nil || u.Host == "" || u.Path != GoogleCallbackPath {
			fail("GOOGLE_REDIRECT_URL must be the API origin followed by %s", GoogleCallbackPath)
		} else if c.Env != "development" && u.Scheme != "https" {
			fail("GOOGLE_REDIRECT_URL must start with https:// outside development")
		}
	}
	if c.SMTPPort, err = strconv.Atoi(get("SMTP_PORT", "587")); err != nil || c.SMTPPort < 1 || c.SMTPPort > 65535 {
		fail("SMTP_PORT must be a port number, usually 587 or 465")
	}
	if (c.SMTPUsername == "") != (c.SMTPPassword == "") {
		fail("SMTP_USERNAME and SMTP_PASSWORD must be set together")
	}
	if c.SMTPHost == "" && (c.SMTPUsername != "" || c.MailFrom != "") {
		fail("SMTP_HOST is required to send emails")
	}
	if _, err := mail.ParseAddress(c.MailFrom); err != nil && c.SMTPHost != "" {
		fail("MAIL_FROM must be an address, such as Hey Cloud <no-reply@heycloud.id>")
	}
	if _, err := mail.ParseAddress(c.MailReplyTo); err != nil && c.MailReplyTo != "" {
		fail("MAIL_REPLY_TO must be an address")
	}
	if c.IsProduction() {
		if c.OrchestratorMode == ModeMock {
			fail("ORCHESTRATOR_MODE=mock is not allowed in production")
		}
		// Anyone can pay an invoice at the sandbox without money.
		if c.IPaymuEnv != "production" {
			fail("IPAYMU_ENV must be production in production; use APP_ENV=staging to try the sandbox")
		}
	}
	return c, errors.Join(errs...)
}

// databaseDSN also accepts DB_DSN, which held everything in one line before. It
// only counts while the separate settings are empty.
func databaseDSN() (string, error) {
	host, name, user, password := get("DB_HOST", ""), get("DB_NAME", ""), get("DB_USER", ""), os.Getenv("DB_PASSWORD")
	if dsn := get("DB_DSN", ""); dsn != "" && host == "" && name == "" && user == "" && password == "" {
		return dsn, nil
	}
	var errs []error
	for _, s := range [][2]string{{"DB_HOST", host}, {"DB_NAME", name}, {"DB_USER", user}, {"DB_PASSWORD", password}} {
		if s[1] == "" {
			errs = append(errs, fmt.Errorf("%s is required", s[0]))
		}
	}
	// A DSN cannot carry this one.
	if strings.Contains(user, ":") {
		errs = append(errs, errors.New("DB_USER must not contain a colon"))
	}
	port := get("DB_PORT", "3306")
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		errs = append(errs, errors.New("DB_PORT must be a port number, usually 3306"))
	}
	c := mysql.NewConfig()
	c.Net, c.Addr, c.DBName, c.User, c.Passwd = "tcp", net.JoinHostPort(host, port), name, user, password
	if err := c.Apply(mysql.Charset("utf8mb4", "")); err != nil {
		errs = append(errs, err)
	}
	return c.FormatDSN(), errors.Join(errs...)
}

// ParseKey accepts 32 bytes encoded as base64 or hex.
func ParseKey(s string) ([]byte, error) {
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("must be 32 bytes encoded as base64 or hex")
}

func get(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
