package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// storage.database.admin_timeout and background_timeout: 250ms to 30s,
// default 5 s each, refused outside the range like admission_timeout; a
// configuration built in code with an invalid value falls back to the
// default, never to zero.
func TestDatabaseStepBoundsDefaultsAndRanges(t *testing.T) {
	for _, tc := range []struct {
		key   string
		set   func(*DatabaseConfig, string)
		bound func(DatabaseConfig) time.Duration
	}{
		{"admin_timeout", func(p *DatabaseConfig, v string) { p.AdminTimeout = v }, DatabaseConfig.AdminBound},
		{"background_timeout", func(p *DatabaseConfig, v string) { p.BackgroundTimeout = v }, DatabaseConfig.BackgroundBound},
	} {
		for raw, want := range map[string]time.Duration{"": 5 * time.Second, "250ms": 250 * time.Millisecond, "12s": 12 * time.Second, "30s": 30 * time.Second} {
			var p DatabaseConfig
			tc.set(&p, raw)
			if err := (Storage{Database: p}).Validate(); err != nil || tc.bound(p) != want {
				t.Fatal(tc.key, raw, err, tc.bound(p))
			}
		}
		for _, raw := range []string{"249ms", "31s", "0", "0s", "-1s", "soon"} {
			var p DatabaseConfig
			tc.set(&p, raw)
			err := (Storage{Database: p}).Validate()
			if err == nil || !strings.Contains(err.Error(), "storage.database."+tc.key+" must be a duration from 250ms to 30s") {
				t.Fatal(tc.key, raw, err)
			}
			if tc.bound(p) != 5*time.Second {
				t.Fatal("an invalid value must fall back to the default bound", tc.key, raw)
			}
		}
	}
	c, err := decodeConfig([]byte("storage: {database: {admin_timeout: 8s, background_timeout: 3s, lock_timeout: 0, admission_reserved_connections: 3, admin_max_connections: 2, background_max_connections: 1}}"), true)
	if err != nil || c.Storage.Validate() != nil {
		t.Fatal("the YAML keys", err)
	}
	if p := c.Storage.Database; p.AdminBound() != 8*time.Second || p.BackgroundBound() != 3*time.Second || p.Normalized().LockTimeout != "0" {
		t.Fatal("decoded bounds", p.AdminBound(), p.BackgroundBound(), p.Normalized().LockTimeout)
	}
	if (DatabaseConfig{StartupTimeout: "45s"}).StartupBound() != 45*time.Second || (DatabaseConfig{}).StartupBound() != 10*time.Second {
		t.Fatal("startup bound")
	}
}

// lock_timeout: derived as twice the largest value a step bound may take
// (60 s) when left out, whatever the bounds in effect, so a step whose own
// budget is above its bound (a rollup, a 30 s console step) never loses a
// lock wait before its statements would; "0" disables it, anything else
// from 1ms to 24h. Before, it was twice the largest bound in effect (10 s
// by default) and ended such waits early.
func TestDatabaseLockTimeoutDerivedAndValidated(t *testing.T) {
	for _, tc := range []struct {
		p    DatabaseConfig
		want string
	}{
		{DatabaseConfig{}, "1m"},
		{DatabaseConfig{AdmissionTimeout: "9s"}, "1m"},
		{DatabaseConfig{BackgroundTimeout: "30s"}, "1m"},
		{DatabaseConfig{LockTimeout: "750ms", AdminTimeout: "20s"}, "750ms"},
		{DatabaseConfig{LockTimeout: "0"}, "0"},
	} {
		if got := tc.p.Normalized().LockTimeout; got != tc.want {
			t.Error(tc.p, got, tc.want)
		}
	}
	for _, raw := range []string{"-1s", "25h", "later"} {
		if err := (Storage{Database: DatabaseConfig{LockTimeout: raw}}).Validate(); err == nil || !strings.Contains(err.Error(), "storage.database.lock_timeout must be 0 or a duration from 1ms to 24h") {
			t.Fatal(raw, err)
		}
	}
}

func int32p(v int32) *int32 { return &v }

// The connection shares are derived from max_connections when left out and
// validated against it when written: a reservation must leave the other
// steps a connection, and a cap must fit the unreserved share.
func TestDatabaseConnectionShares(t *testing.T) {
	for _, tc := range []struct {
		max                         int32
		reserved, admin, background int32
	}{
		{1, 0, 1, 1}, {2, 1, 1, 1}, {4, 1, 1, 1}, {5, 1, 2, 1}, {10, 2, 4, 2}, {50, 10, 20, 10},
	} {
		c := DatabaseConfig{MaxConns: tc.max}.ConnectionShares()
		if c.Reserved != tc.reserved || c.Admin != tc.admin || c.Background != tc.background || c.ReservedSource != "derived" || c.AdminSource != "derived" || c.BackgroundSource != "derived" {
			t.Error(tc.max, c)
		}
		if err := (Storage{Database: DatabaseConfig{MaxConns: tc.max}}).Validate(); err != nil {
			t.Error("derived shares refused", tc.max, err)
		}
	}
	explicit := DatabaseConfig{MaxConns: 10, AdmissionReservedConnections: int32p(0), AdminMaxConnections: int32p(10), BackgroundMaxConnections: int32p(1)}.ConnectionShares()
	if explicit.Reserved != 0 || explicit.Admin != 10 || explicit.Background != 1 || explicit.ReservedSource != "yaml" || explicit.AdminSource != "yaml" {
		t.Fatal("explicit shares", explicit)
	}
	for _, tc := range []struct {
		p    DatabaseConfig
		want string
	}{
		{DatabaseConfig{MaxConns: 10, AdmissionReservedConnections: int32p(10)}, "admission_reserved_connections must be 0 to 9"},
		{DatabaseConfig{MaxConns: 10, AdmissionReservedConnections: int32p(11)}, "admission_reserved_connections must be 0 to 9"},
		{DatabaseConfig{MaxConns: 1, AdmissionReservedConnections: int32p(1)}, "admission_reserved_connections must be 0 to 0"},
		{DatabaseConfig{MaxConns: 10, AdmissionReservedConnections: int32p(-1)}, "admission_reserved_connections must be 0 to 9"},
		{DatabaseConfig{MaxConns: 10, AdminMaxConnections: int32p(0)}, "admin_max_connections must be 1 to 8"},
		{DatabaseConfig{MaxConns: 10, AdminMaxConnections: int32p(9)}, "admin_max_connections must be 1 to 8"},
		{DatabaseConfig{MaxConns: 10, AdmissionReservedConnections: int32p(5), BackgroundMaxConnections: int32p(6)}, "background_max_connections must be 1 to 5"},
	} {
		if err := (Storage{Database: tc.p}).Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Error(tc.want, err)
		}
	}
	if err := (Storage{Database: DatabaseConfig{MaxConns: 10, AdmissionReservedConnections: int32p(9), AdminMaxConnections: int32p(1), BackgroundMaxConnections: int32p(1)}}).Validate(); err != nil {
		t.Fatal("the largest reservation", err)
	}
	if _, err := decodeConfig([]byte("storage: {database: {admission_reserved_connections: 1.5}}"), true); err == nil {
		t.Fatal("a fractional connection count was accepted")
	}
}

// The console override of the step bounds is complete and validated; it
// beats the YAML at the next restart only with boot_settings_management on,
// and the settings view says so row by row.
func TestDatabaseStepBoundsOverridePrecedence(t *testing.T) {
	for _, bad := range []DatabaseStepBounds{
		{AdminTimeout: "5s", BackgroundTimeout: "5s"},
		{AdmissionTimeout: "2s", AdminTimeout: "100ms", BackgroundTimeout: "5s"},
		{AdmissionTimeout: "2s", AdminTimeout: "5s", BackgroundTimeout: "-1s"},
		{AdmissionTimeout: "0s", AdminTimeout: "5s", BackgroundTimeout: "5s"},
		{AdmissionTimeout: "2s", AdminTimeout: "31s", BackgroundTimeout: "5s"},
	} {
		if bad.Validate() == nil {
			t.Error("accepted", bad)
		}
		if _, err := (DatabaseConfig{}).AdoptStepBounds(&bad); err == nil {
			t.Error("adopted", bad)
		}
	}
	yaml := DatabaseConfig{AdmissionTimeout: "3s"}
	override := &DatabaseStepBounds{AdmissionTimeout: "4000ms", AdminTimeout: "12s", BackgroundTimeout: "6s"}

	// Before the restart: YAML applies, the override is what comes next.
	view := yaml.SettingsView(override, true)
	rows := map[string]DatabaseSetting{}
	for _, r := range view.Settings {
		rows[r.Key] = r
		if !r.ReloadToApply {
			t.Error("every database setting needs a restart", r.Key)
		}
	}
	admission, admin := rows["storage.database.admission_timeout"], rows["storage.database.admin_timeout"]
	if admission.Value != "3s" || admission.Source != "yaml" || *admission.YAML != "3s" || admission.Desired != "4s" || admission.DesiredSource != "console" || !admission.Editable {
		t.Fatal("admission row before the restart", admission)
	}
	if admin.Value != "5s" || admin.Source != "default" || admin.YAML != nil || admin.Desired != "12s" || admin.DesiredSource != "console" || !view.PendingRestart {
		t.Fatal("admin row before the restart", admin, view.PendingRestart)
	}
	if lock := rows["storage.database.lock_timeout"]; lock.Editable || lock.Value != "1m" || lock.Source != "derived" || lock.Desired != "1m" || lock.DerivedFrom != nil {
		t.Fatal("lock row", lock)
	}
	// With the flag off a stored override is not adopted: YAML is desired.
	if off := yaml.SettingsView(override, false); off.PendingRestart || off.Settings[0].DesiredSource != "yaml" || off.Settings[0].Desired != "3s" {
		t.Fatal("flag off", off.Settings[0], off.PendingRestart)
	}

	// After the restart: the override applies with source console, the YAML
	// value is still shown, lock_timeout keeps describing the pool (derived
	// from the bounds' range, so an override never changes it), and nothing
	// is pending.
	adopted, err := yaml.AdoptStepBounds(override)
	if err != nil {
		t.Fatal(err)
	}
	if adopted.AdmissionBound() != 4*time.Second || adopted.AdminBound() != 12*time.Second || adopted.BackgroundBound() != 6*time.Second || !adopted.StepBoundsConsole() {
		t.Fatal("adopted bounds")
	}
	after := adopted.SettingsView(override, true)
	if after.PendingRestart || after.Settings[0].Source != "console" || *after.Settings[0].YAML != "3s" || after.Settings[2].Value != "6s" || after.Settings[3].Value != "1m" || after.Settings[3].Source != "derived" {
		t.Fatal("after the restart", after.Settings[:4], after.PendingRestart)
	}
	// Removing the override (DELETE) makes the YAML desired again.
	if reverted := adopted.SettingsView(nil, true); !reverted.PendingRestart || reverted.Settings[0].Desired != "3s" || reverted.Settings[0].DesiredSource != "yaml" || reverted.Settings[1].DesiredSource != "default" {
		t.Fatal("reverted", reverted.Settings[:2])
	}
	// No override: nothing changes.
	if same, _ := yaml.AdoptStepBounds(nil); same.StepBoundsConsole() || same.AdmissionBound() != 3*time.Second {
		t.Fatal("nil override")
	}
	// A stored body written by a later release with more members decodes.
	var later DatabaseStepBounds
	if json.Unmarshal([]byte(`{"admission_timeout":"2s","admin_timeout":"5s","background_timeout":"5s","added_later":"1s"}`), &later) != nil || later.Validate() != nil {
		t.Fatal("a later body must stay readable")
	}
}

// The legacy database rows cannot name a console source: the admission row
// becomes unavailable (paired null) once an override applies.
func TestDatabaseLegacyAdmissionRowWithConsoleOverride(t *testing.T) {
	p, err := DatabaseConfig{}.CaptureSettings(postgresDefaultFacts())
	if err != nil {
		t.Fatal(err)
	}
	p.settings.originKnown, p.settings.captured = true, true
	if row := p.Settings().Configured[11]; row.Value == nil || *row.Value != "2s" {
		t.Fatal("admission row before adoption", row)
	}
	adopted, err := p.AdoptStepBounds(&DatabaseStepBounds{AdmissionTimeout: "7s", AdminTimeout: "5s", BackgroundTimeout: "5s"})
	if err != nil {
		t.Fatal(err)
	}
	if row := adopted.Settings().Configured[11]; row.Value != nil || row.Source != nil {
		t.Fatal("a console-sourced admission row must be paired null", row)
	}
	if row := adopted.Settings().Configured[4]; row.Value == nil {
		t.Fatal("other rows are unchanged", row)
	}
}

// The load-time cross-checks name only keys and durations.
func TestDatabaseBoundWarnings(t *testing.T) {
	checks := func(p DatabaseConfig) map[string]DatabaseBoundWarning {
		out := map[string]DatabaseBoundWarning{}
		for _, w := range p.BoundWarnings() {
			out[w.Check] = w
		}
		return out
	}
	if got := checks(DatabaseConfig{}); len(got) != 0 {
		t.Fatal("the shipped defaults warn", got)
	}
	got := checks(DatabaseConfig{StatementTimeout: "3s", IdleInTransactionTimeout: "4s", LockTimeout: "1s", AcquireTimeout: "3s", AdminTimeout: "1s", AdmissionTimeout: "2s", BackgroundTimeout: "6s"})
	for check, want := range map[string]DatabaseBoundWarning{
		"statement_timeout_below_step_bound":           {"statement_timeout_below_step_bound", "storage.database.statement_timeout", "3s", "storage.database.background_timeout", "6s"},
		"idle_in_transaction_timeout_below_step_bound": {"idle_in_transaction_timeout_below_step_bound", "storage.database.idle_in_transaction_timeout", "4s", "storage.database.background_timeout", "6s"},
		"lock_timeout_below_step_bound":                {"lock_timeout_below_step_bound", "storage.database.lock_timeout", "1s", "storage.database.background_timeout", "6s"},
		"acquire_timeout_above_step_bound":             {"acquire_timeout_above_step_bound", "storage.database.acquire_timeout", "3s", "storage.database.admin_timeout", "1s"},
		"admin_timeout_below_admission_timeout":        {"admin_timeout_below_admission_timeout", "storage.database.admin_timeout", "1s", "storage.database.admission_timeout", "2s"},
	} {
		if got[check] != want {
			t.Error(check, got[check])
		}
	}
	// Zero disables a ceiling: nothing to warn about.
	if got := checks(DatabaseConfig{StatementTimeout: "0", LockTimeout: "0"}); len(got) != 0 {
		t.Fatal("a disabled ceiling warned", got)
	}
	// A statement_timeout the connection URL pins counts, not the fallback.
	pinned := postgresDefaultFacts()
	pinned.SessionDefaults[0] = PostgresSessionSelection{Value: time.Second, Source: "connection"}
	p, err := DatabaseConfig{}.CaptureSettings(pinned)
	if err != nil {
		t.Fatal(err)
	}
	p.settings.captured = true
	if w := checks(p)["statement_timeout_below_step_bound"]; w.Value != "1s" || w.BoundValue != "5s" {
		t.Fatal("a URL-pinned statement_timeout below the largest bound", w)
	}
	reserved := int32(2)
	if w := checks(DatabaseConfig{MaxConns: 10, AdmissionReservedConnections: &reserved, AdminMaxConnections: int32p(6), BackgroundMaxConnections: int32p(2)}); w["step_connection_caps_fill_shared_pool"] != (DatabaseBoundWarning{"step_connection_caps_fill_shared_pool", "storage.database.admin_max_connections", "8", "storage.database.max_connections - admission_reserved_connections", "8"}) {
		t.Fatal("caps filling the unreserved share", w)
	}
	raw, _ := json.Marshal(checks(DatabaseConfig{StatementTimeout: "1s"}))
	if strings.Contains(string(raw), "postgres://") || strings.Contains(string(raw), "@") {
		t.Fatal("a warning carries more than keys and durations", string(raw))
	}
}

// admin_timeout left out (in the YAML and in a saved override) is derived:
// 5 s, or admission_timeout when larger, shown with source derived and
// what it came from. An explicit value wins and still warns below
// admission_timeout; background_timeout is never derived.
func TestDatabaseAdminTimeoutDerivedFromAdmission(t *testing.T) {
	for _, tc := range []struct {
		p                 DatabaseConfig
		admin, background time.Duration
		source            string
	}{
		{DatabaseConfig{}, 5 * time.Second, 5 * time.Second, "default"},
		{DatabaseConfig{AdmissionTimeout: "5s"}, 5 * time.Second, 5 * time.Second, "default"},
		{DatabaseConfig{AdmissionTimeout: "20s"}, 20 * time.Second, 5 * time.Second, "derived"},
		{DatabaseConfig{AdmissionTimeout: "20s", AdminTimeout: "5s"}, 5 * time.Second, 5 * time.Second, "yaml"},
		{DatabaseConfig{AdmissionTimeout: "20s", AdminTimeout: "25s"}, 25 * time.Second, 5 * time.Second, "yaml"},
	} {
		if tc.p.AdminBound() != tc.admin || tc.p.BackgroundBound() != tc.background {
			t.Error(tc.p, tc.p.AdminBound(), tc.p.BackgroundBound())
		}
		row := tc.p.SettingsView(nil, true).Settings[stepAdmin]
		if row.Source != tc.source || row.Value != httpDurationString(tc.admin) {
			t.Error("row", tc.p, row)
		}
		if (tc.source == "derived") != (row.DerivedFrom != nil && *row.DerivedFrom == "storage.database.admission_timeout") {
			t.Error("derived_from", tc.p, row.DerivedFrom)
		}
	}
	warns := func(p DatabaseConfig) bool {
		for _, w := range p.BoundWarnings() {
			if w.Check == "admin_timeout_below_admission_timeout" {
				return true
			}
		}
		return false
	}
	if warns(DatabaseConfig{AdmissionTimeout: "20s"}) || !warns(DatabaseConfig{AdmissionTimeout: "20s", AdminTimeout: "5s"}) {
		t.Fatal("the warning is for an explicit admin_timeout below admission_timeout only")
	}
	// The derivation follows the bound applied: a saved override sets all
	// three, so nothing is derived after it; the next restart without one
	// derives again from the YAML.
	yaml := DatabaseConfig{AdmissionTimeout: "20s"}
	view := yaml.SettingsView(&DatabaseStepBounds{AdmissionTimeout: "20s", AdminTimeout: "6s", BackgroundTimeout: "5s"}, true)
	if r := view.Settings[stepAdmin]; r.Source != "derived" || r.Desired != "6s" || r.DesiredSource != "console" {
		t.Fatal("derived now, console next", r)
	}
	adopted, _ := yaml.AdoptStepBounds(&DatabaseStepBounds{AdmissionTimeout: "20s", AdminTimeout: "6s", BackgroundTimeout: "5s"})
	if r := adopted.SettingsView(nil, true).Settings[stepAdmin]; r.Source != "console" || r.Desired != "20s" || r.DesiredSource != "derived" || r.DerivedFrom == nil {
		t.Fatal("console now, derived next", r)
	}
	// lock_timeout does not follow the bounds: 2 × the 30 s maximum.
	if yaml.Normalized().LockTimeout != "1m" {
		t.Fatal("lock_timeout", yaml.Normalized().LockTimeout)
	}
}

// The connection shares of a small pool warn when they are derived too:
// before, only explicit caps were checked, so a 2-connection pool (one
// unreserved connection for the console, background work and every other
// step) and a 5-connection pool (one background connection) said nothing.
// The bound of the share warnings is the unreserved share, max_connections
// minus the reservation; it named admission_reserved_connections.
func TestDatabaseSmallPoolShareWarnings(t *testing.T) {
	shares := func(max int32) map[string][]DatabaseBoundWarning {
		out := map[string][]DatabaseBoundWarning{}
		for _, w := range (DatabaseConfig{MaxConns: max}).BoundWarnings() {
			out[w.Check] = append(out[w.Check], w)
		}
		return out
	}
	for _, tc := range []struct {
		max  int32
		want map[string][]DatabaseBoundWarning
	}{
		{1, map[string][]DatabaseBoundWarning{"shared_pool_single_connection": {{"shared_pool_single_connection", "storage.database.max_connections", "1", "storage.database.max_connections - admission_reserved_connections", "1"}}}},
		{2, map[string][]DatabaseBoundWarning{"shared_pool_single_connection": {{"shared_pool_single_connection", "storage.database.max_connections", "2", "storage.database.max_connections - admission_reserved_connections", "1"}}}},
		{3, map[string][]DatabaseBoundWarning{"step_connection_caps_fill_shared_pool": {{"step_connection_caps_fill_shared_pool", "storage.database.admin_max_connections", "2", "storage.database.max_connections - admission_reserved_connections", "2"}}}},
		{4, map[string][]DatabaseBoundWarning{"step_connection_cap_single": {{"step_connection_cap_single", "storage.database.admin_max_connections", "1", "storage.database.max_connections", "4"}, {"step_connection_cap_single", "storage.database.background_max_connections", "1", "storage.database.max_connections", "4"}}}},
		{5, map[string][]DatabaseBoundWarning{"step_connection_cap_single": {{"step_connection_cap_single", "storage.database.background_max_connections", "1", "storage.database.max_connections", "5"}}}},
		{6, map[string][]DatabaseBoundWarning{}},
		{10, map[string][]DatabaseBoundWarning{}},
	} {
		if got := shares(tc.max); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("max_connections %d: %v, want %v", tc.max, got, tc.want)
		}
	}
	// A pool of six or seven derives two background connections where that
	// still leaves the other steps one: one long background job no longer
	// holds back every other.
	for max, want := range map[int32][2]int32{6: {2, 2}, 7: {3, 2}, 8: {3, 2}} {
		if c := (DatabaseConfig{MaxConns: max}).ConnectionShares(); c.Admin != want[0] || c.Background != want[1] || c.Admin+c.Background >= c.Shared() {
			t.Errorf("max_connections %d: %+v", max, c)
		}
	}
	// An explicit cap of one is the operator's choice: no warning.
	if got := (DatabaseConfig{MaxConns: 10, BackgroundMaxConnections: int32p(1)}).BoundWarnings(); len(got) != 0 {
		t.Fatal("an explicit cap of one warned", got)
	}
}

// The infrastructure view shows the step bounds applied: a derived
// admin_timeout is the value derived, not the 5 s default Normalized
// writes in its place.
func TestDatabaseAppliedStepBounds(t *testing.T) {
	for _, tc := range []struct {
		p    DatabaseConfig
		want DatabaseStepBounds
	}{
		{DatabaseConfig{}, DatabaseStepBounds{"2s", "5s", "5s"}},
		{DatabaseConfig{AdmissionTimeout: "10s"}, DatabaseStepBounds{"10s", "10s", "5s"}},
		{DatabaseConfig{AdmissionTimeout: "10000ms", AdminTimeout: "3s", BackgroundTimeout: "1500ms"}, DatabaseStepBounds{"10s", "3s", "1.5s"}},
	} {
		if got := tc.p.AppliedStepBounds(); got != tc.want {
			t.Errorf("%+v: %+v, want %+v", tc.p, got, tc.want)
		}
	}
}
