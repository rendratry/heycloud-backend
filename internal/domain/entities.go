// Package domain holds the entities and errors shared by every layer.
// All timestamps are Unix epoch milliseconds (UTC).
package domain

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"
)

type Role string

const (
	RoleClient     Role = "client"
	RoleSuperadmin Role = "superadmin"
)

type User struct {
	ID           int64  `db:"id" json:"id"`
	Name         string `db:"name" json:"name"`
	Email        string `db:"email" json:"email"`
	Phone        string `db:"phone" json:"phone"`
	PasswordHash string `db:"password_hash" json:"-"`
	Role         Role   `db:"role" json:"role"`
	CreatedAt    int64  `db:"created_at" json:"created_at"`
	UpdatedAt    int64  `db:"updated_at" json:"updated_at"`
}

const (
	NodeActive      = "active"
	NodeMaintenance = "maintenance"
	NodeOffline     = "offline"
	NodeFull        = "full"

	AuthSSHKey   = "ssh_key"
	AuthPassword = "password"
)

type Node struct {
	ID                  int64      `db:"id"`
	Name                string     `db:"name"`
	Provider            string     `db:"provider"`
	Region              string     `db:"region"`
	IPAddress           string     `db:"ip_address"`
	SSHPort             int        `db:"ssh_port"`
	SSHUser             string     `db:"ssh_user"`
	AuthType            string     `db:"auth_type"`
	EncryptedCredential string     `db:"encrypted_credential"`
	SSHHostKey          *string    `db:"ssh_host_key"`
	MaxDeployments      int        `db:"max_deployments"`
	CurrentDeployments  int        `db:"current_deployments"`
	CPUCores            int        `db:"cpu_cores"`
	RAMMB               int        `db:"ram_mb"`
	DiskGB              int        `db:"disk_gb"`
	Status              string     `db:"status"`
	Tags                StringList `db:"tags"`
	LastCheckedAt       *int64     `db:"last_checked_at"`
	CreatedAt           int64      `db:"created_at"`
	UpdatedAt           int64      `db:"updated_at"`
}

// PackageFeatures carries the resource limits enforced on the node and the
// marketing lines shown on the pricing page.
type PackageFeatures struct {
	StorageGB int      `json:"storage_gb" validate:"gte=1,lte=10000"`
	RAMMB     int      `json:"ram_mb" validate:"gte=64,lte=1048576"`
	CPU       float64  `json:"cpu" validate:"gte=0.1,lte=256"`
	Items     []string `json:"items" validate:"max=20,dive,required,max=120"`
}

type Package struct {
	ID              int64           `db:"id" json:"id"`
	Slug            string          `db:"slug" json:"slug"`
	Name            string          `db:"name" json:"name"`
	Description     string          `db:"description" json:"description"`
	PriceMonthlyIDR int64           `db:"price_monthly_idr" json:"price_monthly_idr"`
	PriceYearlyIDR  int64           `db:"price_yearly_idr" json:"price_yearly_idr"`
	Features        PackageFeatures `db:"features" json:"features"`
	TargetNodeTag   string          `db:"target_node_tag" json:"target_node_tag"`
	IsActive        bool            `db:"is_active" json:"is_active"`
	CreatedAt       int64           `db:"created_at" json:"created_at"`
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
	TemplateCompanyProfile = "company_profile"
	TemplateProductCatalog = "product_catalog"
	TemplateStaticSite     = "static_site"
	TemplateDockerApp      = "docker_app"

	SSLPending = "pending"
	SSLActive  = "active"
	SSLFailed  = "failed"
)

type Deployment struct {
	ID             int64            `db:"id"`
	UserID         int64            `db:"user_id"`
	PackageID      int64            `db:"package_id"`
	NodeID         *int64           `db:"vps_node_id"`
	PreviousNodeID *int64           `db:"previous_node_id"`
	SiteName       string           `db:"site_name"`
	Subdomain      *string          `db:"subdomain"`
	CustomDomain   *string          `db:"custom_domain"`
	TemplateType   string           `db:"template_type"`
	RepoOrImage    string           `db:"repo_or_image"`
	ContainerPort  int              `db:"container_port"`
	Status         DeploymentStatus `db:"status"`
	SSLStatus      string           `db:"ssl_status"`
	DeployedAt     *int64           `db:"deployed_at"`
	ExpiresAt      *int64           `db:"expires_at"`
	CreatedAt      int64            `db:"created_at"`
	UpdatedAt      int64            `db:"updated_at"`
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
	ID               int64   `db:"id" json:"id"`
	InvoiceNumber    string  `db:"invoice_number" json:"invoice_number"`
	UserID           int64   `db:"user_id" json:"user_id"`
	DeploymentID     int64   `db:"deployment_id" json:"deployment_id"`
	AmountIDR        int64   `db:"amount_idr" json:"amount_idr"`
	BillingCycle     string  `db:"billing_cycle" json:"billing_cycle"`
	Status           string  `db:"status" json:"status"`
	PaymentProvider  string  `db:"payment_provider" json:"payment_provider"`
	PaymentReference *string `db:"payment_reference" json:"payment_reference"`
	PaymentURL       *string `db:"payment_url" json:"payment_url"`
	PaidAt           *int64  `db:"paid_at" json:"paid_at"`
	DueAt            int64   `db:"due_at" json:"due_at"`
	CreatedAt        int64   `db:"created_at" json:"created_at"`
}

const (
	ActionProvision   = "provision"
	ActionRestart     = "restart"
	ActionSuspend     = "suspend"
	ActionUnsuspend   = "unsuspend"
	ActionMigrate     = "migrate"
	ActionHealthCheck = "health_check"

	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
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

func (l *StringList) Scan(src any) error { return scanJSON(src, l) }

func (f PackageFeatures) Value() (driver.Value, error) {
	if f.Items == nil {
		f.Items = []string{}
	}
	b, err := json.Marshal(f)
	return string(b), err
}

func (f *PackageFeatures) Scan(src any) error { return scanJSON(src, f) }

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
