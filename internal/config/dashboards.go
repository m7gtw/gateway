package config

import "fmt"

// CustomDashboardsFlag turns custom dashboards on.
const CustomDashboardsFlag = "custom_dashboards"

// DashboardsConfig is the YAML block `dashboards`
// (features.custom_dashboards): the bounds of custom dashboards. Unset
// numbers take their defaults; the block is read at startup.
type DashboardsConfig struct {
	// PerOwner and Total bound the stored dashboards.
	PerOwner int `yaml:"per_owner" json:"per_owner,omitempty"`
	Total    int `yaml:"total" json:"total,omitempty"`
	// WidgetsPerDashboard bounds the widgets of one dashboard.
	WidgetsPerDashboard int `yaml:"widgets_per_dashboard" json:"widgets_per_dashboard,omitempty"`
	// VersionsKept is how many saved versions of a dashboard are kept;
	// the oldest go first.
	VersionsKept int `yaml:"versions_kept" json:"versions_kept,omitempty"`
	// LibraryPerOwner and LibraryTotal bound the widget library.
	LibraryPerOwner int `yaml:"library_per_owner" json:"library_per_owner,omitempty"`
	LibraryTotal    int `yaml:"library_total" json:"library_total,omitempty"`
}

// Defaults and bounds of the dashboards block.
const (
	DashboardsDefaultPerOwner     = 50
	DashboardsMaxPerOwner         = 500
	DashboardsDefaultTotal        = 5000
	DashboardsMaxTotal            = 100000
	DashboardsDefaultWidgets      = 24
	DashboardsMaxWidgets          = 60
	DashboardsDefaultVersionsKept = 50
	DashboardsMaxVersionsKept     = 500
	DashboardsDefaultLibraryOwner = 100
	DashboardsMaxLibraryOwner     = 1000
	DashboardsDefaultLibraryTotal = 10000
	DashboardsMaxLibraryTotal     = 100000
)

// LibraryOwnerLimit is the effective number of library widgets one person
// keeps.
func (c DashboardsConfig) LibraryOwnerLimit() int {
	if c.LibraryPerOwner == 0 {
		return DashboardsDefaultLibraryOwner
	}
	return c.LibraryPerOwner
}

// LibraryTotalLimit is the effective number of library widgets in all.
func (c DashboardsConfig) LibraryTotalLimit() int {
	if c.LibraryTotal == 0 {
		return DashboardsDefaultLibraryTotal
	}
	return c.LibraryTotal
}

// OwnerLimit is the effective number of dashboards one person keeps.
func (c DashboardsConfig) OwnerLimit() int {
	if c.PerOwner == 0 {
		return DashboardsDefaultPerOwner
	}
	return c.PerOwner
}

// TotalLimit is the effective number of dashboards the gateway keeps.
func (c DashboardsConfig) TotalLimit() int {
	if c.Total == 0 {
		return DashboardsDefaultTotal
	}
	return c.Total
}

// Widgets is the effective number of widgets one dashboard holds.
func (c DashboardsConfig) Widgets() int {
	if c.WidgetsPerDashboard == 0 {
		return DashboardsDefaultWidgets
	}
	return c.WidgetsPerDashboard
}

// Versions is the effective number of saved versions kept per dashboard.
func (c DashboardsConfig) Versions() int {
	if c.VersionsKept == 0 {
		return DashboardsDefaultVersionsKept
	}
	return c.VersionsKept
}

// Validate refuses a value outside its bounds.
func (c DashboardsConfig) Validate() error {
	if n := c.PerOwner; n != 0 && (n < 1 || n > DashboardsMaxPerOwner) {
		return fmt.Errorf("dashboards.per_owner must be 1 to %d", DashboardsMaxPerOwner)
	}
	if n := c.Total; n != 0 && (n < 1 || n > DashboardsMaxTotal) {
		return fmt.Errorf("dashboards.total must be 1 to %d", DashboardsMaxTotal)
	}
	if n := c.WidgetsPerDashboard; n != 0 && (n < 1 || n > DashboardsMaxWidgets) {
		return fmt.Errorf("dashboards.widgets_per_dashboard must be 1 to %d", DashboardsMaxWidgets)
	}
	if n := c.VersionsKept; n != 0 && (n < 1 || n > DashboardsMaxVersionsKept) {
		return fmt.Errorf("dashboards.versions_kept must be 1 to %d", DashboardsMaxVersionsKept)
	}
	if n := c.LibraryPerOwner; n != 0 && (n < 1 || n > DashboardsMaxLibraryOwner) {
		return fmt.Errorf("dashboards.library_per_owner must be 1 to %d", DashboardsMaxLibraryOwner)
	}
	if n := c.LibraryTotal; n != 0 && (n < 1 || n > DashboardsMaxLibraryTotal) {
		return fmt.Errorf("dashboards.library_total must be 1 to %d", DashboardsMaxLibraryTotal)
	}
	if c.LibraryOwnerLimit() > c.LibraryTotalLimit() {
		return fmt.Errorf("dashboards.library_per_owner must not exceed dashboards.library_total")
	}
	if c.OwnerLimit() > c.TotalLimit() {
		return fmt.Errorf("dashboards.per_owner must not exceed dashboards.total")
	}
	return nil
}
