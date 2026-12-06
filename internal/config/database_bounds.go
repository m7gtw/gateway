package config

import (
	"fmt"
	"strconv"
	"time"
)

// The three named bounds of one database step, in the order every list of
// them uses: request admission, console and admin API, background jobs.
const (
	stepAdmission = iota
	stepAdmin
	stepBackground
	stepBoundCount
)

var stepBoundParameters = [stepBoundCount]durationParameterID{postgresAdmissionParameter, postgresAdminParameter, postgresBackgroundParameter}

// DatabaseStepBounds is the console override of the three step bounds:
// saved in the database now, adopted by each replica at its next restart
// (DatabaseConfig.AdoptStepBounds). Every field is required and validated
// with the YAML key's range. A stored body with members a later release
// added still decodes: the bounds it names are the ones this release knows.
type DatabaseStepBounds struct {
	AdmissionTimeout  string `json:"admission_timeout"`
	AdminTimeout      string `json:"admin_timeout"`
	BackgroundTimeout string `json:"background_timeout"`
}

func (b DatabaseStepBounds) values() [stepBoundCount]string {
	return [stepBoundCount]string{b.AdmissionTimeout, b.AdminTimeout, b.BackgroundTimeout}
}

// Validate refuses an empty or out-of-range bound: an override always
// states all three.
func (b DatabaseStepBounds) Validate() error {
	for i, raw := range b.values() {
		if raw == "" {
			return fmt.Errorf("%s is required", durationParameters[stepBoundParameters[i]].key)
		}
	}
	return validateStepBounds(b.AdmissionTimeout, b.AdminTimeout, b.BackgroundTimeout)
}

// Canonical spells each bound the way the API shows it (2000ms becomes 2s).
// It is called only after Validate accepted the bounds.
func (b DatabaseStepBounds) Canonical() DatabaseStepBounds {
	var out [stepBoundCount]string
	for i, raw := range b.values() {
		d, _ := time.ParseDuration(raw)
		out[i] = httpDurationString(d)
	}
	return DatabaseStepBounds{out[0], out[1], out[2]}
}

// validateStepBounds checks admission_timeout, admin_timeout and
// background_timeout; an empty value is the default and is valid.
func validateStepBounds(raw ...string) error {
	for i, value := range raw {
		if value == "" {
			continue
		}
		id := stepBoundParameters[i]
		if d, err := time.ParseDuration(value); err != nil || !validDurationApplied(id, d) {
			spec := durationParameters[id]
			return fmt.Errorf("%s must be a duration from %s to %s", spec.key, httpDurationString(spec.minimum), httpDurationString(spec.maximum))
		}
	}
	return nil
}

// stepBound is one effective step bound. A value Validate would refuse (a
// configuration built in code) falls back to the default, so a step bound
// is never zero or unbounded.
func stepBound(id durationParameterID, raw string) time.Duration {
	spec := durationParameters[id]
	if raw == "" {
		return spec.fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || !validDurationApplied(id, d) {
		return spec.fallback
	}
	return d
}

// AdminBound is the effective admin_timeout: the least time a console or
// admin API database step gets. Left out (in the YAML and in a saved
// override), it is derived: 5 s, or admission_timeout when that is larger,
// so an operator who raised admission_timeout for a far database keeps
// console steps at least as long, as before admin_timeout existed. An
// explicit value wins, even below admission_timeout (BoundWarnings says so).
func (p DatabaseConfig) AdminBound() time.Duration {
	if p.AdminTimeout == "" {
		return max(stepBound(postgresAdminParameter, ""), p.AdmissionBound())
	}
	return stepBound(postgresAdminParameter, p.AdminTimeout)
}

// adminDerived reports an admin_timeout left out and raised to
// admission_timeout by the derivation.
func (p DatabaseConfig) adminDerived() bool {
	return p.AdminTimeout == "" && p.AdmissionBound() > stepBound(postgresAdminParameter, "")
}

// BackgroundBound is the effective background_timeout: the least time a
// background job's database step gets. The other bounds never raise it.
func (p DatabaseConfig) BackgroundBound() time.Duration {
	return stepBound(postgresBackgroundParameter, p.BackgroundTimeout)
}

// StartupBound is the effective startup_timeout: the bound of the boot's
// database steps, before the gateway serves.
func (p DatabaseConfig) StartupBound() time.Duration {
	return stepBound(postgresStartupParameter, p.StartupTimeout)
}

func (p DatabaseConfig) stepBounds() [stepBoundCount]time.Duration {
	return [stepBoundCount]time.Duration{p.AdmissionBound(), p.AdminBound(), p.BackgroundBound()}
}

// AppliedStepBounds are the three step bounds this configuration applies,
// spelled as the API shows them: a derived admin_timeout is the value
// derived (admission_timeout when larger), never the 5 s default that
// Normalized writes in its place.
func (p DatabaseConfig) AppliedStepBounds() DatabaseStepBounds {
	b := p.stepBounds()
	return DatabaseStepBounds{httpDurationString(b[stepAdmission]), httpDurationString(b[stepAdmin]), httpDurationString(b[stepBackground])}
}

// largestStepBound is the largest of the three step bounds and its key.
func (p DatabaseConfig) largestStepBound() (time.Duration, string) {
	bounds := p.stepBounds()
	at := 0
	for i, d := range bounds {
		if d > bounds[at] {
			at = i
		}
	}
	return bounds[at], durationParameters[stepBoundParameters[at]].key
}

// derivedLockTimeout is lock_timeout when the YAML leaves it out: twice the
// largest value any step bound may take (2 × 30 s), which is also the
// default statement_timeout. It ends a lock wait whose client is gone (a
// crashed replica, a cut connection). It does not follow the step bounds
// in effect: a step whose own budget is above them (a rollup, a span
// export, a console step of 30 s) keeps its lock waits up to the same
// 60 s its statements get, and a console override of the bounds, adopted
// after the pool opened, never needs another value. A step that must wait
// longer runs relaxed (relaxStatementTimeout) or sets its own
// SET LOCAL lock_timeout.
func (p DatabaseConfig) derivedLockTimeout() time.Duration {
	most := time.Duration(0)
	for _, id := range stepBoundParameters {
		most = max(most, durationParameters[id].maximum)
	}
	return 2 * most
}

// ConnectionShares is how the application pool's connections are split
// between the kinds of database step. Request admission may take any
// connection; every other step shares Max-Reserved, and inside that share
// console steps hold at most Admin and background steps at most Background
// connections at once.
type ConnectionShares struct {
	Max, Reserved, Admin, Background              int32
	ReservedSource, AdminSource, BackgroundSource string
}

// Shared is the part of the pool every step but admission may use.
func (c ConnectionShares) Shared() int32 { return c.Max - c.Reserved }

// ConnectionShares derives the omitted shares from max_connections: one
// fifth reserved for admission (at least one, none in a one-connection
// pool), half of the rest for console steps and a quarter for background
// steps (at least one each; two when that still leaves the other steps a
// connection while both are busy, so one long background job does not
// hold back every other). Explicit values are kept as written. The
// admission class also carries the steps a small pool must never starve:
// the control sync, the emergency stop and the usage write.
func (p DatabaseConfig) ConnectionShares() ConnectionShares {
	n := p.Normalized()
	out := ConnectionShares{Max: n.MaxConns, ReservedSource: "derived", AdminSource: "derived", BackgroundSource: "derived"}
	if out.Max >= 2 {
		out.Reserved = max(1, out.Max/5)
	}
	if p.AdmissionReservedConnections != nil {
		out.Reserved, out.ReservedSource = *p.AdmissionReservedConnections, "yaml"
	}
	shared := out.Shared()
	out.Admin, out.Background = max(1, shared/2), max(1, shared/4)
	if out.Background < 2 && out.Admin+2 < shared {
		out.Background = 2
	}
	if p.AdminMaxConnections != nil {
		out.Admin, out.AdminSource = *p.AdminMaxConnections, "yaml"
	}
	if p.BackgroundMaxConnections != nil {
		out.Background, out.BackgroundSource = *p.BackgroundMaxConnections, "yaml"
	}
	return out
}

// validateConnectionShares refuses a reservation that would leave the
// console and background work no connection, and a cap outside the share
// they draw from.
func (p DatabaseConfig) validateConnectionShares() error {
	c := p.ConnectionShares()
	if c.Reserved < 0 || c.Reserved >= c.Max {
		return fmt.Errorf("storage.database.admission_reserved_connections must be 0 to %d (one less than max_connections), so other steps keep at least one connection", c.Max-1)
	}
	for _, limit := range []struct {
		key   string
		value int32
	}{{"admin_max_connections", c.Admin}, {"background_max_connections", c.Background}} {
		if limit.value < 1 || limit.value > c.Shared() {
			return fmt.Errorf("storage.database.%s must be 1 to %d (max_connections minus admission_reserved_connections)", limit.key, c.Shared())
		}
	}
	return nil
}

// AdoptStepBounds applies a stored console override of the step bounds at
// boot, before the gateway serves; nil keeps the YAML. lock_timeout was
// already derived from the YAML bounds when the pool opened, so a derived
// value is pinned here and keeps describing the pool. The YAML values stay
// known for the settings view.
func (p DatabaseConfig) AdoptStepBounds(o *DatabaseStepBounds) (DatabaseConfig, error) {
	if o == nil {
		return p, nil
	}
	if err := o.Validate(); err != nil {
		return DatabaseConfig{}, err
	}
	c := o.Canonical()
	p.settings.yamlStep = [stepBoundCount]string{p.AdmissionTimeout, p.AdminTimeout, p.BackgroundTimeout}
	p.settings.yamlKept = true
	if p.LockTimeout == "" {
		p.LockTimeout, p.settings.lockDerived = httpDurationString(p.derivedLockTimeout()), true
	}
	p.AdmissionTimeout, p.AdminTimeout, p.BackgroundTimeout = c.AdmissionTimeout, c.AdminTimeout, c.BackgroundTimeout
	p.console = [stepBoundCount]bool{true, true, true}
	p.settings.values.AdmissionTimeout = p.AdmissionBound()
	return p, nil
}

// StepBoundsConsole reports whether a console override set the step bounds
// at boot; the legacy database rows then show admission_timeout as
// unavailable, and the dedicated settings view is authoritative.
func (p DatabaseConfig) StepBoundsConsole() bool { return p.console[stepAdmission] }

// yamlStepValues are the step bounds as the YAML wrote them ("" when left
// out), whether or not a console override replaced them at boot.
func (p DatabaseConfig) yamlStepValues() [stepBoundCount]string {
	if p.settings.yamlKept {
		return p.settings.yamlStep
	}
	return [stepBoundCount]string{p.AdmissionTimeout, p.AdminTimeout, p.BackgroundTimeout}
}

// DatabaseSetting is one row of the database settings view: the value this
// process applies and where it came from, the YAML value, and what the next
// restart applies. Every row needs a restart to change (reload_to_apply);
// only the step bounds are editable from the API and the console.
type DatabaseSetting struct {
	Key           string  `json:"key"`
	Kind          string  `json:"kind"`
	Value         string  `json:"value"`
	Source        string  `json:"source"`
	Default       string  `json:"default"`
	Minimum       string  `json:"minimum"`
	Maximum       string  `json:"maximum"`
	YAML          *string `json:"yaml"`
	Desired       string  `json:"desired"`
	DesiredSource string  `json:"desired_source"`
	Editable      bool    `json:"editable"`
	ReloadToApply bool    `json:"reload_to_apply"`
	// DerivedFrom names the setting a derived value (source or
	// desired_source "derived") comes from; null otherwise.
	DerivedFrom *string `json:"derived_from"`
}

// DatabaseSettingsView is the database settings the API and the console
// show: the step bounds, the pool's lock_timeout and connection shares, and
// the cross-checks of what applies now and of what the next restart applies.
type DatabaseSettingsView struct {
	Settings        []DatabaseSetting      `json:"settings"`
	Warnings        []DatabaseBoundWarning `json:"warnings"`
	DesiredWarnings []DatabaseBoundWarning `json:"desired_warnings"`
	PendingRestart  bool                   `json:"pending_restart"`
}

// SettingsView projects the settings. desired is the stored override and
// manage whether boot_settings_management is on: with it off a stored
// override is not adopted at the next restart, so the YAML is what is desired.
// Precedence, for each step bound: a console override (with
// boot_settings_management on), then the YAML, then the default.
func (p DatabaseConfig) SettingsView(desired *DatabaseStepBounds, manage bool) DatabaseSettingsView {
	yaml := p.yamlStepValues()
	next := p
	// The pool's lock_timeout is derived from the YAML when the pool opens,
	// before any override is adopted: the next restart keeps it.
	next.LockTimeout = p.Normalized().LockTimeout
	next.settings.lockDerived = p.LockTimeout == "" || p.settings.lockDerived
	next.AdmissionTimeout, next.AdminTimeout, next.BackgroundTimeout = yaml[0], yaml[1], yaml[2]
	next.console = [stepBoundCount]bool{}
	if manage && desired != nil && desired.Validate() == nil {
		c := desired.Canonical()
		next.AdmissionTimeout, next.AdminTimeout, next.BackgroundTimeout = c.AdmissionTimeout, c.AdminTimeout, c.BackgroundTimeout
		next.console = [stepBoundCount]bool{true, true, true}
	}
	out := DatabaseSettingsView{}
	applied, upcoming := p.stepBounds(), next.stepBounds()
	for i, id := range stepBoundParameters {
		spec := durationParameters[id]
		row := DatabaseSetting{Key: spec.key, Kind: "duration", Value: httpDurationString(applied[i]), Source: p.stepSource(i, yaml[i]), Default: httpDurationString(spec.fallback), Minimum: httpDurationString(spec.minimum), Maximum: httpDurationString(spec.maximum), Desired: httpDurationString(upcoming[i]), DesiredSource: next.stepSource(i, yaml[i]), Editable: true, ReloadToApply: true}
		if yaml[i] != "" {
			v := yaml[i]
			row.YAML = &v
		}
		if row.Source == "derived" || row.DesiredSource == "derived" {
			row.DerivedFrom = keyRef(durationParameters[postgresAdmissionParameter].key)
		}
		out.PendingRestart = out.PendingRestart || row.Value != row.Desired || row.Source != row.DesiredSource
		out.Settings = append(out.Settings, row)
	}
	lock, lockSource := p.appliedLockTimeout()
	lockRow := DatabaseSetting{Key: durationParameters[postgresLockParameter].key, Kind: "duration", Value: httpDurationString(lock), Source: lockSource, Default: "derived", Minimum: "1ms", Maximum: "24h", Desired: httpDurationString(lock), DesiredSource: lockSource, ReloadToApply: true}
	if p.LockTimeout != "" && !p.settings.lockDerived {
		v := p.LockTimeout
		lockRow.YAML = &v
	}
	// A derived lock_timeout comes from the step bounds' range, not from a
	// setting: derived_from stays null.
	out.Settings = append(out.Settings, lockRow)
	shares := p.ConnectionShares()
	for _, share := range []struct {
		key           string
		value         int32
		source        string
		minimum, most int32
		raw           *int32
	}{
		{"storage.database.admission_reserved_connections", shares.Reserved, shares.ReservedSource, 0, shares.Max - 1, p.AdmissionReservedConnections},
		{"storage.database.admin_max_connections", shares.Admin, shares.AdminSource, 1, shares.Shared(), p.AdminMaxConnections},
		{"storage.database.background_max_connections", shares.Background, shares.BackgroundSource, 1, shares.Shared(), p.BackgroundMaxConnections},
	} {
		value := strconv.Itoa(int(share.value))
		row := DatabaseSetting{Key: share.key, Kind: "integer", Value: value, Source: share.source, Default: "derived", Minimum: strconv.Itoa(int(share.minimum)), Maximum: strconv.Itoa(int(share.most)), Desired: value, DesiredSource: share.source, ReloadToApply: true}
		if share.raw != nil {
			row.YAML = &value
		} else {
			row.DerivedFrom = keyRef("storage.database.max_connections")
		}
		out.Settings = append(out.Settings, row)
	}
	out.Warnings, out.DesiredWarnings = p.BoundWarnings(), next.BoundWarnings()
	return out
}

func (p DatabaseConfig) stepSource(i int, yaml string) string {
	switch {
	case p.console[i]:
		return "console"
	case yaml != "":
		return "yaml"
	case i == stepAdmin && p.adminDerived():
		return "derived"
	}
	return "default"
}

func keyRef(key string) *string { return &key }

// appliedLockTimeout is the pool's lock_timeout: the value the connection
// URL pins when it sets one (source connection), else the policy sent in the
// startup packet, derived from the step bounds or written in the YAML.
func (p DatabaseConfig) appliedLockTimeout() (time.Duration, string) {
	if s := p.settings.values.LockSession; p.settings.captured && s.Source == "connection" {
		return s.Value, "connection"
	}
	n := p.Normalized()
	source := "yaml"
	if p.LockTimeout == "" || p.settings.lockDerived {
		source = "derived"
	}
	return n.Duration(n.LockTimeout), source
}

// effectiveSession is the statement_timeout (0) or the
// idle_in_transaction_session_timeout (1) the pool applies: the connection
// URL's value when it pins one and the startup capture could read it, else
// the configured fallback.
func (p DatabaseConfig) effectiveSession(i int) time.Duration {
	if s := p.settings.values.SessionDefaults[i]; p.settings.captured && s.Source == "connection" {
		return s.Value
	}
	n := p.Normalized()
	if i == 0 {
		return n.Duration(n.StatementTimeout)
	}
	return n.Duration(n.IdleInTransactionTimeout)
}

// DatabaseBoundWarning is one inconsistency between the database settings
// that the gateway accepts but that defeats a bound: only key names and
// durations, never a host or a URL.
type DatabaseBoundWarning struct {
	Check      string `json:"check"`
	Setting    string `json:"setting"`
	Value      string `json:"value"`
	Bound      string `json:"bound"`
	BoundValue string `json:"bound_value"`
}

// BoundWarnings are the cross-checks logged once at boot and shown with the
// settings:
//   - a database-side ceiling (statement_timeout, idle_in_transaction_timeout,
//     lock_timeout) below the largest step bound ends steps before their bound;
//   - an acquire_timeout above the smallest step bound lets a wait for a pool
//     connection take that step's whole bound;
//   - an admin_timeout below admission_timeout gives console steps less room
//     than one request's admission;
//   - the connection shares of a small pool (shareWarnings).
func (p DatabaseConfig) BoundWarnings() []DatabaseBoundWarning {
	out := []DatabaseBoundWarning{}
	largest, largestKey := p.largestStepBound()
	lock, _ := p.appliedLockTimeout()
	for _, ceiling := range []struct {
		check, key string
		value      time.Duration
	}{
		{"statement_timeout_below_step_bound", "storage.database.statement_timeout", p.effectiveSession(0)},
		{"idle_in_transaction_timeout_below_step_bound", "storage.database.idle_in_transaction_timeout", p.effectiveSession(1)},
		{"lock_timeout_below_step_bound", "storage.database.lock_timeout", lock},
	} {
		if ceiling.value > 0 && ceiling.value < largest {
			out = append(out, DatabaseBoundWarning{ceiling.check, ceiling.key, httpDurationString(ceiling.value), largestKey, httpDurationString(largest)})
		}
	}
	bounds := p.stepBounds()
	smallest := 0
	for i, d := range bounds {
		if d < bounds[smallest] {
			smallest = i
		}
	}
	n := p.Normalized()
	if acquire := n.Duration(n.AcquireTimeout); acquire > bounds[smallest] {
		out = append(out, DatabaseBoundWarning{"acquire_timeout_above_step_bound", "storage.database.acquire_timeout", httpDurationString(acquire), durationParameters[stepBoundParameters[smallest]].key, httpDurationString(bounds[smallest])})
	}
	if bounds[stepAdmin] < bounds[stepAdmission] {
		out = append(out, DatabaseBoundWarning{"admin_timeout_below_admission_timeout", "storage.database.admin_timeout", httpDurationString(bounds[stepAdmin]), "storage.database.admission_timeout", httpDurationString(bounds[stepAdmission])})
	}
	return append(out, p.shareWarnings()...)
}

// sharedPoolBound names the unreserved share in a warning: it is not one
// setting but max_connections minus the reservation.
const sharedPoolBound = "storage.database.max_connections - admission_reserved_connections"

// shareWarnings are the cross-checks of the connection shares, derived or
// written, the most telling one only:
//   - an unreserved share of one connection: console, background and every
//     other step outside admission take turns on it;
//   - console and background caps that together fill the unreserved share
//     leave the other steps (span ingest, trace reads) none while both are
//     busy;
//   - a derived cap of one: one long step of that class (a rollup rebuild,
//     a console export) holds back every other of its class.
//
// Admission, the control sync, the emergency stop and the usage write are
// not in these shares and keep working in any pool.
func (p DatabaseConfig) shareWarnings() []DatabaseBoundWarning {
	c := p.ConnectionShares()
	size := strconv.Itoa(int(c.Max))
	switch {
	case c.Shared() == 1:
		return []DatabaseBoundWarning{{"shared_pool_single_connection", "storage.database.max_connections", size, sharedPoolBound, "1"}}
	case c.Admin+c.Background >= c.Shared():
		return []DatabaseBoundWarning{{"step_connection_caps_fill_shared_pool", "storage.database.admin_max_connections", strconv.Itoa(int(c.Admin + c.Background)), sharedPoolBound, strconv.Itoa(int(c.Shared()))}}
	}
	out := []DatabaseBoundWarning{}
	for _, derived := range []struct {
		key    string
		value  int32
		source string
	}{{"storage.database.admin_max_connections", c.Admin, c.AdminSource}, {"storage.database.background_max_connections", c.Background, c.BackgroundSource}} {
		if derived.source == "derived" && derived.value == 1 {
			out = append(out, DatabaseBoundWarning{"step_connection_cap_single", derived.key, "1", "storage.database.max_connections", size})
		}
	}
	return out
}

// LockTimeoutText is the pool's lock_timeout as the API shows it.
func (p DatabaseConfig) LockTimeoutText() string {
	d, _ := p.appliedLockTimeout()
	return httpDurationString(d)
}
