package domain

import "slices"

// Features are the parts of the console a superadmin can assign to an admin.
// Managing admins is not one of them: only superadmins can do that.
const (
	FeatureOverview    = "overview"
	FeatureNodes       = "nodes"
	FeatureMonitoring  = "monitoring"
	FeatureDeployments = "deployments"
	FeatureSecurity    = "security"
	FeatureBackups     = "backups"
	FeatureOrders      = "orders"
	FeatureDomains     = "domains"
	FeatureCustomers   = "customers"
	FeaturePackages    = "packages"
	FeatureVouchers    = "vouchers"
	FeatureTemplates   = "templates"
	FeatureSupport     = "support"
)

// Features lists every assignable feature, in console order.
var Features = []string{FeatureOverview, FeatureNodes, FeatureMonitoring, FeatureDeployments, FeatureSecurity, FeatureBackups,
	FeatureOrders, FeatureDomains, FeatureCustomers, FeaturePackages, FeatureVouchers, FeatureTemplates, FeatureSupport}

// Can reports whether the user may use at least one of the features.
func (u User) Can(features ...string) bool {
	switch u.Role {
	case RoleSuperadmin:
		return true
	case RoleAdmin:
		return slices.ContainsFunc(features, u.Permissions.Contains)
	default:
		return false
	}
}
