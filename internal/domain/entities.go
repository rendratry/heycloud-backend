// Package domain holds the entities and errors shared by every layer.
// All timestamps are Unix epoch milliseconds (UTC).
package domain

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
)

type Role string

// CompanyDomain holds the website, API and email of Hey Cloud. Free client
// sites live on SITES_DOMAIN, a domain of their own.
const CompanyDomain = "heycloud.id"

const (
	RoleClient     Role = "client"
	RoleSuperadmin Role = "superadmin"
	// RoleAdmin is staff limited to the features in User.Permissions.
	RoleAdmin Role = "admin"
)

type User struct {
	ID    int64  `db:"id" json:"id"`
	Name  string `db:"name" json:"name"`
	Email string `db:"email" json:"email"`
	// EmailVerifiedAt is when the client proved to own Email, nil if never.
	EmailVerifiedAt *int64 `db:"email_verified_at" json:"email_verified_at"`
	Phone           string `db:"phone" json:"phone"`
	PasswordHash    string `db:"password_hash" json:"-"`
	Role            Role   `db:"role" json:"role"`
	// Language is "id" or "en", for emails and invoices.
	Language string `db:"language" json:"language"`
	// Permissions only matter for admins, see Can.
	Permissions StringList `db:"permissions" json:"permissions"`
	// IsActive is false for accounts that may not sign in.
	IsActive bool `db:"is_active" json:"is_active"`
	// AvatarKey names the profile photo, nil without one.
	AvatarKey *string `db:"avatar_key" json:"avatar_key"`
	// SessionVersion is raised to end every session.
	SessionVersion int `db:"session_version" json:"-"`
	// EmailReminders and EmailTickets are the emails a client can switch off.
	EmailReminders bool   `db:"email_reminders" json:"email_reminders"`
	EmailTickets   bool   `db:"email_tickets" json:"email_tickets"`
	CreatedAt      int64  `db:"created_at" json:"created_at"`
	UpdatedAt      int64  `db:"updated_at" json:"updated_at"`
	DeletedAt      *int64 `db:"deleted_at" json:"-"`
}

const (
	NodeActive      = "active"
	NodeMaintenance = "maintenance"
	NodeOffline     = "offline"
	NodeFull        = "full"

	// SetupNone marks nodes that were prepared by hand before setup existed.
	SetupNone    = "none"
	SetupQueued  = "queued"
	SetupRunning = "running"
	SetupReady   = "ready"
	SetupFailed  = "failed"

	AuthSSHKey   = "ssh_key"
	AuthPassword = "password"
)

type Node struct {
	ID                  int64   `db:"id"`
	Name                string  `db:"name"`
	Provider            string  `db:"provider"`
	Region              string  `db:"region"`
	IPAddress           string  `db:"ip_address"`
	SSHPort             int     `db:"ssh_port"`
	SSHUser             string  `db:"ssh_user"`
	AuthType            string  `db:"auth_type"`
	EncryptedCredential string  `db:"encrypted_credential"`
	SSHHostKey          *string `db:"ssh_host_key"`
	MaxDeployments      int     `db:"max_deployments"`
	CurrentDeployments  int     `db:"current_deployments"`
	CPUCores            int     `db:"cpu_cores"`
	RAMMB               int     `db:"ram_mb"`
	DiskGB              int     `db:"disk_gb"`
	Status              string  `db:"status"`
	SetupStatus         string  `db:"setup_status"`
	SetupError          string  `db:"setup_error"`
	// IsPrepared nodes can receive sites. A failed repeat of the setup keeps it.
	IsPrepared    bool       `db:"is_prepared"`
	Tags          StringList `db:"tags"`
	LastCheckedAt *int64     `db:"last_checked_at"`
	CreatedAt     int64      `db:"created_at"`
	UpdatedAt     int64      `db:"updated_at"`
}

// PackageFeatures carries the resource limits enforced on the node and the
// marketing lines shown on the pricing page. Bundles only have lines: their
// limits come from the packages they contain.
type PackageFeatures struct {
	// StorageGB is a hard limit for the data of databases, the files that
	// backends keep and the photos on landing pages. With 0 there is no room for
	// any. 0.1 is 100 MB, see StorageMB. Deployment.StorageMB is the limit of one
	// service.
	StorageGB float64  `json:"storage_gb" validate:"gte=0,lte=10000"`
	RAMMB     int      `json:"ram_mb" validate:"gte=0,lte=1048576"`
	CPU       float64  `json:"cpu" validate:"gte=0,lte=256"`
	Items     []string `json:"items" validate:"max=20,dive,required,max=120"`
	// ItemsEN is the English version of Items. Empty shows Items.
	ItemsEN []string `json:"items_en" validate:"max=20,dive,required,max=120"`
}

// StorageMB turns the storage of a package into the limit that is enforced.
// Sizes below 1 GB are sold in round megabytes: 0.1 GB is 100 MB, not 102.
func StorageMB(gb float64) int {
	if gb < 1 {
		return int(math.Round(gb * 1000))
	}
	return int(math.Round(gb * 1024))
}

const (
	ProductLandingPage = "landing_page"
	ProductBackend     = "backend"
	// ProductDatabase is sold on its own, or as an add-on to a backend.
	ProductDatabase = "database"
	ProductBundle   = "bundle"
)

// Bundle names the packages whose limits the parts of a bundle get.
type Bundle struct {
	LandingPageID int64 `json:"landing_page_id" validate:"required"`
	BackendID     int64 `json:"backend_id" validate:"required"`
	DatabaseID    int64 `json:"database_id" validate:"required"`
}

type Package struct {
	ID              int64           `db:"id" json:"id"`
	Product         string          `db:"product" json:"product"`
	Slug            string          `db:"slug" json:"slug"`
	Name            string          `db:"name" json:"name"`
	NameEN          string          `db:"name_en" json:"name_en"` // empty shows Name
	Description     string          `db:"description" json:"description"`
	DescriptionEN   string          `db:"description_en" json:"description_en"`
	PriceMonthlyIDR int64           `db:"price_monthly_idr" json:"price_monthly_idr"`
	PriceYearlyIDR  int64           `db:"price_yearly_idr" json:"price_yearly_idr"`
	Features        PackageFeatures `db:"features" json:"features"`
	TargetNodeTag   string          `db:"target_node_tag" json:"target_node_tag"`
	BundleLandingID *int64          `db:"bundle_landing_page_id" json:"-"`
	BundleBackendID *int64          `db:"bundle_backend_id" json:"-"`
	BundleDBID      *int64          `db:"bundle_database_id" json:"-"`
	Bundle          *Bundle         `db:"-" json:"bundle"`
	IsActive        bool            `db:"is_active" json:"is_active"`
	CreatedAt       int64           `db:"created_at" json:"created_at"`
}

const (
	FieldText     = "text"
	FieldTextarea = "textarea"
	FieldURL      = "url"
	FieldList     = "list"
	// FieldImage holds an uploaded photo as "/photos/<name>", or an https link.
	FieldImage = "image"
)

// TemplateField is one value that clients fill in. HTML reads it by its key.
type TemplateField struct {
	Key   string `json:"key" validate:"required,max=40"`
	Label string `json:"label" validate:"required,max=120"`
	Hint  string `json:"hint" validate:"max=200"`
	Type  string `json:"type" validate:"required,oneof=text textarea url list image"`
	// Columns describes one row of a list, and is empty for other types.
	Columns []TemplateField `json:"columns,omitempty" validate:"max=10,dive"`
}

type TemplateFields []TemplateField

// Content maps field keys to strings, or to arrays of objects for lists.
type Content map[string]any

type SiteTemplate struct {
	ID          int64          `db:"id" json:"id"`
	Name        string         `db:"name" json:"name"`
	Description string         `db:"description" json:"description"`
	HTML        string         `db:"html" json:"html,omitempty"` // left out of lists
	Fields      TemplateFields `db:"fields" json:"fields"`
	SampleName  string         `db:"sample_name" json:"sample_name"`
	Sample      Content        `db:"sample" json:"sample"`
	IsActive    bool           `db:"is_active" json:"is_active"`
	CreatedAt   int64          `db:"created_at" json:"created_at"`
	UpdatedAt   int64          `db:"updated_at" json:"updated_at"`
}

type DeploymentStatus string

const (
	StatusPendingPayment DeploymentStatus = "pending_payment"
	StatusQueued         DeploymentStatus = "queued"
	StatusProvisioning   DeploymentStatus = "provisioning"
	StatusActive         DeploymentStatus = "active"
	StatusSuspended      DeploymentStatus = "suspended"
	StatusFailed         DeploymentStatus = "failed"
	StatusCancelled      DeploymentStatus = "cancelled"
)

const (
	// TemplatePage is a page rendered from a SiteTemplate.
	TemplatePage = "page"
	// TemplateStaticSite is no longer sold, but existing sites keep it.
	TemplateStaticSite = "static_site"
	TemplateDockerApp  = "docker_app"
	// TemplateGitApp is built on the node from the repository's Dockerfile.
	TemplateGitApp = "git_app"
	// TemplateZipApp is built on the node from an AppUpload.
	TemplateZipApp = "zip_app"
	// TemplateDatabase is a database without a backend. It has no website, and
	// its ClientDatabase holds everything about it.
	TemplateDatabase = "database"
	// The same three sources for a landing page, see SourceOf.
	TemplateDockerSite = "docker_site"
	TemplateGitSite    = "git_site"
	TemplateZipSite    = "zip_site"

	SSLPending = "pending"
	SSLActive  = "active"
	SSLFailed  = "failed"
)

type Deployment struct {
	ID        int64 `db:"id"`
	UserID    int64 `db:"user_id"`
	PackageID int64 `db:"package_id"`
	// ResizedFrom is the package that still runs while an upgrade is not deployed.
	ResizedFrom *int64 `db:"resized_from"`
	// StorageGB is what the package offered before it was lowered, ExtraStorageGB
	// what the client bought on top. Read both through StorageMB.
	StorageGB      float64 `db:"storage_gb"`
	ExtraStorageGB int     `db:"extra_storage_gb"`
	// ExtraStorageEndsAt is set once a renewal without the extra storage is paid.
	ExtraStorageEndsAt *int64  `db:"extra_storage_ends_at"`
	InvoiceID          *int64  `db:"invoice_id"` // the order that pays for it
	NodeID             *int64  `db:"vps_node_id"`
	PreviousNodeID     *int64  `db:"previous_node_id"`
	SiteName           string  `db:"site_name"`
	Subdomain          *string `db:"subdomain"`
	CustomDomain       *string `db:"custom_domain"` // only next to a Subdomain
	// DomainWWW means that the www name of CustomDomain is served as well.
	DomainWWW     bool   `db:"domain_www"`
	DomainState   string `db:"domain_state"`
	DomainCheckAt *int64 `db:"domain_checked_at"`
	// HostsStale means the node still serves the previous hostnames.
	HostsStale    bool    `db:"hosts_stale"`
	TemplateType  string  `db:"template_type"`
	TemplateID    *int64  `db:"template_id"` // set for TemplatePage
	Content       Content `db:"content"`
	RepoOrImage   string  `db:"repo_or_image"`
	UploadID      *int64  `db:"upload_id"` // set when the source is a ZIP
	ContainerPort int     `db:"container_port"`
	EncryptedEnv  *string `db:"encrypted_env"`
	// StorageFolders are kept next to the automatic ones.
	StorageFolders StringList `db:"storage_folders"`
	// FilesNodeID is where the kept files live, nil while there are none. It
	// differs from NodeID while a migration is unfinished.
	FilesNodeID *int64 `db:"files_node_id"`
	// FilesLimitMB is the limit that the node enforces now.
	FilesLimitMB   int        `db:"files_limit_mb"`
	FilesUsedMB    int        `db:"files_used_mb"`
	FilesFolders   StringList `db:"files_folders"`
	FilesCheckedAt *int64     `db:"files_checked_at"`
	FilesCreatedAt *int64     `db:"files_created_at"`
	// FilesRestore is set from the request until the backup is in place.
	FilesRestore *Restore         `db:"files_restore"`
	Status       DeploymentStatus `db:"status"`
	// SuspendedUnpaid tells a missed renewal from a suspension by an admin.
	SuspendedUnpaid bool `db:"suspended_unpaid"`
	// SuspendedMining is a suspension by an admin because the service mined.
	SuspendedMining bool   `db:"suspended_mining"`
	SSLStatus       string `db:"ssl_status"`
	DeployedAt      *int64 `db:"deployed_at"`
	ExpiresAt       *int64 `db:"expires_at"`
	CreatedAt       int64  `db:"created_at"`
	UpdatedAt       int64  `db:"updated_at"`
	// UpdateState is none, queued, running or failed. The status stays active.
	UpdateState string `db:"update_state"`
	// UpdateError tells the client why the last update failed.
	UpdateError    *string `db:"update_error"`
	UpdateUploadID *int64  `db:"update_upload_id"`
	// GitHubRepoID is set when the repository comes from the client's GitHub
	// account. A public address has none, and no branch either.
	GitHubRepoID *int64 `db:"github_repo_id"`
	GitBranch    string `db:"git_branch"`
	// AutoDeploy updates the service after every push to GitBranch.
	AutoDeploy bool `db:"auto_deploy"`
	// PushedCommit waits for a deployment. GitCommit is the one that runs.
	PushedCommit     *string `db:"pushed_commit"`
	GitCommit        *string `db:"git_commit"`
	GitCommitMessage string  `db:"git_commit_message"`
}

const (
	UpdateNone    = "none"
	UpdateQueued  = "queued"
	UpdateRunning = "running"
	UpdateFailed  = "failed"
)

// IsUpdating reports an update that has not finished.
func (d Deployment) IsUpdating() bool {
	return d.UpdateState == UpdateQueued || d.UpdateState == UpdateRunning
}

// Where the DNS of a custom domain leads. Only a connected one is served.
const (
	DomainUnchecked = "unchecked"
	DomainMissing   = "missing"
	DomainElsewhere = "elsewhere"
	DomainConnected = "connected"
)

// StorageDir is a kept folder that every application gets. Its path is also in
// the variable STORAGE_DIR.
const StorageDir = "/data"

// IsApp tells a client's own application from a website.
func (d Deployment) IsApp() bool { return IsAppType(d.TemplateType) }

// OwnSite is a landing page from the client's own code instead of a template.
func (d Deployment) OwnSite() bool { return d.Source() != "" && !d.IsApp() }

// Source is SourceOf for this service.
func (d Deployment) Source() string { return SourceOf(d.TemplateType) }

func (d Deployment) IsDatabase() bool { return d.TemplateType == TemplateDatabase }

func IsAppType(templateType string) bool {
	return templateType == TemplateDockerApp || templateType == TemplateGitApp || templateType == TemplateZipApp
}

var siteSources = map[string]string{TemplateDockerSite: TemplateDockerApp, TemplateGitSite: TemplateGitApp, TemplateZipSite: TemplateZipApp}

// SourceOf tells where the client's own code comes from: TemplateDockerApp,
// TemplateGitApp or TemplateZipApp, for backends and landing pages alike. It is
// empty for services without code of the client.
func SourceOf(templateType string) string {
	if IsAppType(templateType) {
		return templateType
	}
	return siteSources[templateType]
}

// SiteType is the template type of a landing page with this source.
func SiteType(source string) string {
	for site, s := range siteSources {
		if s == source {
			return site
		}
	}
	return ""
}

// IncludedStorageGB is the storage that comes with the package. A client keeps
// what was sold when the superadmin lowers a package, and gets more at once when
// it is raised.
func (d Deployment) IncludedStorageGB(pkg PackageFeatures) float64 {
	return max(pkg.StorageGB, d.StorageGB)
}

// StorageMB is the limit for the files of an application, or for the photos on
// a landing page.
func (d Deployment) StorageMB(pkg PackageFeatures) int {
	return StorageMB(d.IncludedStorageGB(pkg)) + d.ExtraStorageGB*1024
}

// AppUpload is a project that a client sent as a ZIP and that passed the checks.
type AppUpload struct {
	ID          int64  `db:"id" json:"id"`
	UserID      int64  `db:"user_id" json:"-"`
	FileName    string `db:"file_name" json:"file_name"`
	StorageName string `db:"storage_name" json:"-"`
	SHA256      string `db:"sha256" json:"-"`
	Kind        string `db:"kind" json:"kind"`
	// NeedsServer means that it does not end up as finished files, so it cannot
	// be a landing page. False for a Dockerfile, because only the client knows.
	NeedsServer   bool       `db:"needs_server" json:"needs_server"`
	FileCount     int        `db:"file_count" json:"file_count"`
	UnpackedBytes int64      `db:"unpacked_bytes" json:"unpacked_bytes"`
	Skipped       StringList `db:"skipped" json:"skipped"`
	CreatedAt     int64      `db:"created_at" json:"created_at"`
}

type EnvVar struct {
	Key   string `json:"key" validate:"required,max=100"`
	Value string `json:"value" validate:"max=8192"`
}

const (
	DatabasePendingPayment = "pending_payment"
	// DatabaseQueued is paid for and created by the backend's next deployment.
	DatabaseQueued    = "queued"
	DatabaseActive    = "active"
	DatabaseCancelled = "cancelled"

	EngineMySQL      = "mysql"
	EngineMariaDB    = "mariadb"
	EnginePostgreSQL = "postgresql"
	// EngineValkey is the open source fork of Redis.
	EngineValkey = "valkey"
)

// DatabaseLogin is how a backend reaches its database. Every database has a
// server of its own, so only the password differs between clients.
type DatabaseLogin struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Name     string `json:"name"`
	User     string `json:"user"`
	Password string `json:"password"`
	URL      string `json:"url"`
	// Env is what the application gets.
	Env []EnvVar `json:"env"`
}

func NewDatabaseLogin(engine, password string) DatabaseLogin {
	l := DatabaseLogin{Host: "db", Port: 3306, Name: "app", User: "app", Password: password}
	// MariaDB speaks the MySQL protocol, and few libraries know mariadb://.
	scheme, prefix, urlKey := "mysql", "DB", "DATABASE_URL"
	switch engine {
	case EnginePostgreSQL:
		l.Port, scheme = 5432, "postgresql"
	case EngineValkey:
		// The names Redis libraries look for. DATABASE_URL would make a
		// framework treat it as its SQL database.
		l.Port, l.Name, l.User, scheme, prefix, urlKey = 6379, "0", "default", "redis", "REDIS", "REDIS_URL"
	}
	port := strconv.Itoa(l.Port)
	l.URL = fmt.Sprintf("%s://%s:%s@%s:%s/%s", scheme, l.User, password, l.Host, port, l.Name)
	l.Env = []EnvVar{{prefix + "_HOST", l.Host}, {prefix + "_PORT", port}}
	if engine != EngineValkey {
		l.Env = append(l.Env, EnvVar{"DB_NAME", l.Name}, EnvVar{"DB_USER", l.User})
	}
	l.Env = append(l.Env, EnvVar{prefix + "_PASSWORD", password}, EnvVar{urlKey, l.URL})
	return l
}

// Public turns the login into the one for a database without a backend, which
// is reached over the internet and only with encryption.
func (l DatabaseLogin) Public(engine, host string, port int) DatabaseLogin {
	scheme, options, urlKey, prefix := "mysql", "?ssl-mode=REQUIRED", "DATABASE_URL", "DB"
	switch engine {
	case EnginePostgreSQL:
		scheme, options = "postgresql", "?sslmode=require"
	case EngineValkey:
		scheme, options, urlKey, prefix = "rediss", "", "REDIS_URL", "REDIS"
	}
	l.Host, l.Port = host, port
	l.URL = fmt.Sprintf("%s://%s:%s@%s:%d/%s%s", scheme, l.User, l.Password, host, port, l.Name, options)
	env := slices.Clone(l.Env)
	for i := range env {
		switch env[i].Key {
		case prefix + "_HOST":
			env[i].Value = host
		case prefix + "_PORT":
			env[i].Value = strconv.Itoa(port)
		case urlKey:
			env[i].Value = l.URL
		}
	}
	l.Env = env
	return l
}

// Network is one address or range that may connect to a public database.
type Network struct {
	CIDR string `json:"cidr"`
	Note string `json:"note"`
}

// NetworkList is a JSON column. Nil means that every address may connect, and
// an empty list that none may.
type NetworkList []Network

func (l NetworkList) Value() (driver.Value, error) {
	if l == nil {
		return nil, nil
	}
	b, err := json.Marshal([]Network(l))
	return string(b), err
}

func (l *NetworkList) Scan(src any) error {
	if src == nil {
		*l = nil
		return nil
	}
	return scanJSON(src, l)
}

// ValkeyMaxMemoryMB is what fits in a Valkey database. It keeps all data in
// RAM, and needs the other half to rewrite its file.
func ValkeyMaxMemoryMB(ramMB int) int { return ramMB / 2 }

// ClientDatabase is a private database server, next to one backend or on its own.
type ClientDatabase struct {
	ID           int64 `db:"id"`
	DeploymentID int64 `db:"deployment_id"`
	PackageID    int64 `db:"package_id"`
	InvoiceID    int64 `db:"invoice_id"`
	// NodeID is where the data lives. It differs from the backend's node while
	// a migration is unfinished.
	NodeID *int64 `db:"vps_node_id"`
	Engine string `db:"engine"`
	// StorageGB is the least the client gets, see LimitMB of DatabaseRow.
	StorageGB             float64 `db:"storage_gb"`
	Status                string  `db:"status"`
	EncryptedPassword     string  `db:"encrypted_password"`
	EncryptedRootPassword string  `db:"encrypted_root_password"`
	UsedMB                int     `db:"used_mb"`
	IsOverLimit           bool    `db:"is_over_limit"`
	CheckedAt             *int64  `db:"checked_at"`
	ExpiresAt             *int64  `db:"expires_at"`
	CreatedAt             int64   `db:"created_at"`
	UpdatedAt             int64   `db:"updated_at"`
	LiveDeploymentID      *int64  `db:"live_deployment_id"`
	// The rest is only set for a database without a backend.
	PublicPort      *int        `db:"public_port"`
	AllowedNetworks NetworkList `db:"allowed_networks"`
	// The node has the current list when both numbers are equal.
	AccessRevision  int     `db:"access_revision"`
	AppliedRevision int     `db:"applied_revision"`
	TLSCA           *string `db:"tls_ca"`
	TLSCertificate  *string `db:"tls_certificate"`
	EncryptedTLSKey *string `db:"encrypted_tls_key"`
	// Restore is set from the request until the backup is in the database.
	Restore *Restore `db:"restore_request"`
	// BackupDays is how long the client paid to keep daily backups. 0 without
	// the add-on.
	BackupDays int `db:"backup_days"`
	// BackupEndsAt is when an add-on that is not renewed stops.
	BackupEndsAt *int64 `db:"backup_ends_at"`
}

const (
	InvoiceUnpaid    = "unpaid"
	InvoicePaid      = "paid"
	InvoiceExpired   = "expired"
	InvoiceCancelled = "cancelled"

	CycleMonthly = "monthly"
	CycleYearly  = "yearly"
)

type Invoice struct {
	ID            int64  `db:"id" json:"id"`
	InvoiceNumber string `db:"invoice_number" json:"invoice_number"`
	UserID        int64  `db:"user_id" json:"user_id"`
	DeploymentID  int64  `db:"deployment_id" json:"deployment_id"`
	// RenewalOf is the order whose services get another term. Nil on orders.
	RenewalOf *int64 `db:"renewal_of" json:"renewal_of"`
	// UpgradeOf is the order whose services get a bigger package.
	UpgradeOf *int64 `db:"upgrade_of" json:"upgrade_of"`
	// DomainID is set when the invoice pays for nothing but a domain.
	DomainID    *int64 `db:"domain_id" json:"domain_id"`
	Description string `db:"description" json:"description"`
	// DescriptionEN is empty on invoices from before there was English.
	DescriptionEN string `db:"description_en" json:"description_en"`
	SubtotalIDR   int64  `db:"subtotal_idr" json:"subtotal_idr"`
	DiscountIDR   int64  `db:"discount_idr" json:"discount_idr"` // of the voucher, or credit on a renewal
	AmountIDR     int64  `db:"amount_idr" json:"amount_idr"`     // to pay, after the discount
	// CreditIDR is what the client pays above the price, because the gateway takes
	// no smaller amount. An order keeps the sum here until renewals gave it back.
	CreditIDR    int64   `db:"credit_idr" json:"credit_idr"`
	VoucherID    *int64  `db:"voucher_id" json:"voucher_id"`
	VoucherCode  *string `db:"voucher_code" json:"voucher_code"`
	BillingCycle string  `db:"billing_cycle" json:"billing_cycle"`
	// The term this invoice pays for. Nil on orders that are not paid.
	PeriodStart      *int64  `db:"period_start" json:"period_start"`
	PeriodEnd        *int64  `db:"period_end" json:"period_end"`
	Status           string  `db:"status" json:"status"`
	PaymentProvider  string  `db:"payment_provider" json:"payment_provider"`
	PaymentReference *string `db:"payment_reference" json:"payment_reference"`
	PaymentURL       *string `db:"payment_url" json:"payment_url"`
	// PaymentExpiresAt is when PaymentURL stops working, nil for at DueAt.
	PaymentExpiresAt *int64        `db:"payment_expires_at" json:"-"`
	Notice           RenewalNotice `db:"renewal_notice" json:"-"`
	PaidAt           *int64        `db:"paid_at" json:"paid_at"`
	DueAt            int64         `db:"due_at" json:"due_at"`
	CreatedAt        int64         `db:"created_at" json:"created_at"`
	// Buyer is set once paid. Until then the invoice follows the account.
	Buyer *Buyer `db:"buyer" json:"-"`
}

const (
	ActionProvision   = "provision"
	ActionRestart     = "restart"
	ActionSuspend     = "suspend"
	ActionUnsuspend   = "unsuspend"
	ActionMigrate     = "migrate"
	ActionHealthCheck = "health_check"
	ActionBackup      = "backup"
	ActionRestore     = "restore"

	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
	// LevelOutput marks raw lines of the client's own build or application.
	LevelOutput = "output"
)

type DeploymentLog struct {
	ID              int64  `db:"id" json:"id"`
	DeploymentID    int64  `db:"deployment_id" json:"deployment_id"`
	NodeID          *int64 `db:"vps_node_id" json:"vps_node_id"`
	Action          string `db:"action" json:"action"`
	Level           string `db:"level" json:"level"`
	Message         string `db:"message" json:"message"`
	IsClientVisible bool   `db:"is_client_visible" json:"is_client_visible"`
	CreatedAt       int64  `db:"created_at" json:"created_at"`
}

type NodeLog struct {
	ID        int64  `db:"id" json:"id"`
	NodeID    int64  `db:"vps_node_id" json:"vps_node_id"`
	Level     string `db:"level" json:"level"`
	Message   string `db:"message" json:"message"`
	CreatedAt int64  `db:"created_at" json:"created_at"`
}

// StringList maps a JSON array column.
type StringList []string

func (l StringList) Contains(s string) bool { return slices.Contains(l, s) }

func (l StringList) Value() (driver.Value, error) {
	if l == nil {
		return "[]", nil
	}
	b, err := json.Marshal([]string(l))
	return string(b), err
}

func (l *StringList) Scan(src any) error {
	if src == nil {
		*l = nil
		return nil
	}
	return scanJSON(src, l)
}

func (f PackageFeatures) Value() (driver.Value, error) {
	if f.Items == nil {
		f.Items = []string{}
	}
	if f.ItemsEN == nil {
		f.ItemsEN = []string{}
	}
	b, err := json.Marshal(f)
	return string(b), err
}

func (f *PackageFeatures) Scan(src any) error { return scanJSON(src, f) }

func (f TemplateFields) Value() (driver.Value, error) {
	if f == nil {
		return "[]", nil
	}
	b, err := json.Marshal([]TemplateField(f))
	return string(b), err
}

func (f *TemplateFields) Scan(src any) error { return scanJSON(src, f) }

func (c Content) Value() (driver.Value, error) {
	if c == nil {
		return "{}", nil
	}
	b, err := json.Marshal(map[string]any(c))
	return string(b), err
}

func (c *Content) Scan(src any) error {
	if src == nil {
		*c = Content{}
		return nil
	}
	return scanJSON(src, c)
}

func scanJSON(src, dst any) error {
	switch v := src.(type) {
	case []byte:
		return json.Unmarshal(v, dst)
	case string:
		return json.Unmarshal([]byte(v), dst)
	default:
		return fmt.Errorf("cannot scan %T as JSON", src)
	}
}

// Move is a service on its way to another node while it keeps running. The
// migration that made the table explains the statuses.
type Move struct {
	ID              int64  `db:"id"`
	DeploymentID    int64  `db:"deployment_id"`
	FromNodeID      *int64 `db:"from_node_id"`
	ToNodeID        *int64 `db:"to_node_id"`
	Status          string `db:"status"`
	OpenDeployment  *int64 `db:"open_deployment_id"`
	RequestedBy     *int64 `db:"requested_by"`
	AllowLongPause  bool   `db:"allow_long_pause"`
	CancelRequested bool   `db:"cancel_requested"`
	FinishRequested bool   `db:"finish_requested"`
	// DomainOnOld means that a custom domain still has the address of the old node.
	DomainOnOld bool   `db:"domain_on_old"`
	ErrorCode   string `db:"error_code"`
	Error       string `db:"error"`
	SizeMB      *int   `db:"size_mb"`
	// EstimateMS is how long visitors will have to wait, PauseMS how long they did.
	EstimateMS *int64 `db:"estimate_ms"`
	PauseMS    *int64 `db:"pause_ms"`
	StartedAt  *int64 `db:"started_at"`
	SwitchedAt *int64 `db:"switched_at"`
	KeepUntil  *int64 `db:"keep_until"`
	FinishedAt *int64 `db:"finished_at"`
	CreatedAt  int64  `db:"created_at"`
	UpdatedAt  int64  `db:"updated_at"`
}

const (
	MoveQueued    = "queued"
	MoveCopying   = "copying"
	MoveSwitching = "switching"
	MoveReverting = "reverting"
	MoveOpening   = "opening"
	MoveRelaying  = "relaying"
	MoveDone      = "done"
	MoveFailed    = "failed"
	MoveCancelled = "cancelled"
)
