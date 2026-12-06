package config

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"
)

// Definitions belong to already-consumed settings only. Each added family
// preserves the actual domain default, validation and startup-capture contract.
type durationParameterID uint8

const (
	serverReadParameter durationParameterID = iota
	serverHeaderParameter
	serverIdleParameter
	lifecycleDrainParameter
	lifecycleShutdownParameter
	networkRequestParameter
	networkHeaderParameter
	networkConnectParameter
	networkTLSParameter
	networkIdleParameter
	networkWaitParameter
	postgresLifetimeParameter
	postgresIdleParameter
	postgresHealthParameter
	postgresConnectParameter
	postgresAcquireParameter
	postgresStartupParameter
	postgresMigrationParameter
	postgresStatementParameter
	postgresIdleTransactionParameter
	postgresAdmissionParameter
	postgresAdminParameter
	postgresBackgroundParameter
	postgresLockParameter
)

type durationParameter struct {
	key, group                 string
	fallback, minimum, maximum time.Duration
	environment                string // private selector; never part of public definitions
	defaultText                string // legacy fallback spelling, distinct from parsed/applied canonical text
	zeroIsUnlimited            bool
}

var durationParameters = [...]durationParameter{
	{"server.read_timeout", "server", 30 * time.Second, 5 * time.Second, 5 * time.Minute, "GATEWAY_HTTP_READ_TIMEOUT", "", false},
	{"server.read_header_timeout", "server", 5 * time.Second, time.Second, time.Minute, "", "", false},
	{"server.idle_timeout", "server", time.Minute, time.Second, 30 * time.Minute, "", "", false},
	{"lifecycle.drain_delay", "lifecycle", 2 * time.Second, 0, 30 * time.Second, "GATEWAY_DRAIN_DELAY", "", false},
	{"lifecycle.shutdown_timeout", "lifecycle", 130 * time.Second, time.Second, 5 * time.Minute, "GATEWAY_SHUTDOWN_TIMEOUT", "", false},
	{"network.request_timeout", "network", 2 * time.Minute, 100 * time.Millisecond, 30 * time.Minute, "", "", false},
	{"network.response_header_timeout", "network", 30 * time.Second, 10 * time.Millisecond, 5 * time.Minute, "", "", false},
	{"network.connect_timeout", "network", 10 * time.Second, 10 * time.Millisecond, time.Minute, "", "", false},
	{"network.tls_handshake_timeout", "network", 10 * time.Second, 10 * time.Millisecond, time.Minute, "", "", false},
	{"network.idle_connection_timeout", "network", 90 * time.Second, time.Second, 30 * time.Minute, "", "", false},
	{"network.inflight_wait", "network", 2 * time.Second, 0, 30 * time.Second, "", "", false},

	{"storage.database.max_connection_lifetime", "database", 30 * time.Minute, time.Millisecond, 24 * time.Hour, "", "", false},
	{"storage.database.max_connection_idle_time", "database", 5 * time.Minute, time.Millisecond, 24 * time.Hour, "", "", false},
	{"storage.database.health_check_period", "database", time.Minute, time.Millisecond, 24 * time.Hour, "", "", false},
	{"storage.database.connect_timeout", "database", 5 * time.Second, time.Millisecond, 24 * time.Hour, "", "", false},
	{"storage.database.acquire_timeout", "database", 2 * time.Second, time.Millisecond, 24 * time.Hour, "", "", false},
	{"storage.database.startup_timeout", "database", 10 * time.Second, time.Millisecond, 24 * time.Hour, "", "", false},
	{"storage.database.migration_timeout", "database", time.Minute, time.Millisecond, 24 * time.Hour, "", "", false},
	{"storage.database.statement_timeout", "database", time.Minute, time.Millisecond, 24 * time.Hour, "", "60s", true},
	{"storage.database.idle_in_transaction_timeout", "database", time.Minute, time.Millisecond, 24 * time.Hour, "", "60s", true},
	// The bound of one request's database admission: 250ms leaves
	// room for a few round trips, 30s stays below every client timeout.
	{"storage.database.admission_timeout", "database", 2 * time.Second, 250 * time.Millisecond, 30 * time.Second, "", "", false},
	// The console/admin and background step bounds share admission's range.
	{"storage.database.admin_timeout", "database", 5 * time.Second, 250 * time.Millisecond, 30 * time.Second, "", "", false},
	{"storage.database.background_timeout", "database", 5 * time.Second, 250 * time.Millisecond, 30 * time.Second, "", "", false},
	// lock_timeout's fallback is unused: an empty value is derived from the
	// step bounds' range (DatabaseConfig.derivedLockTimeout).
	{"storage.database.lock_timeout", "database", 0, time.Millisecond, 24 * time.Hour, "", "", true},
}
var httpParameterIDs = [...]durationParameterID{serverReadParameter, serverHeaderParameter, serverIdleParameter}
var lifecycleParameterIDs = [...]durationParameterID{lifecycleDrainParameter, lifecycleShutdownParameter}

// parseParameterDuration shares the actual validation/default definition. Raw
// YAML kind checks and boot observation remain the existing domain's owners.
func parseParameterDuration(id durationParameterID, raw string) (time.Duration, error) {
	if int(id) >= len(durationParameters) {
		return 0, fmt.Errorf("unknown duration parameter")
	}
	spec := durationParameters[id]
	if raw == "" {
		return spec.fallback, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || !validDurationApplied(id, d) {
		return 0, fmt.Errorf("%s must be a duration between %s and %s", spec.key, spec.minimum, spec.maximum)
	}
	return d, nil
}

// ParameterDefinition contains only fixed, non-sensitive contract metadata.
// It is not an applied observation, arbitrary Config projection or a writer.
type ParameterDefinition struct {
	Key             string   `json:"key"`
	Group           string   `json:"group"`
	Kind            string   `json:"kind"`
	Default         string   `json:"default"`
	Minimum         string   `json:"minimum"`
	Maximum         string   `json:"maximum"`
	Sources         []string `json:"sources"`
	RestartRequired bool     `json:"restart_required"`
}
type ParameterCatalog struct {
	Version    int                   `json:"version"`
	Parameters []ParameterDefinition `json:"parameters"`
}

// ParameterDefinitions returns independently owned copies; caller mutation can
// neither alter validation/defaults nor another administrative response.
func ParameterDefinitions() ParameterCatalog {
	out := ParameterCatalog{Version: 1, Parameters: make([]ParameterDefinition, 5)}
	for i, spec := range durationParameters[:5] {
		sources := []string{"default", "yaml"}
		if spec.environment != "" {
			sources = append(sources, "environment")
		}
		out.Parameters[i] = ParameterDefinition{Key: spec.key, Group: spec.group, Kind: "duration", Default: httpDurationString(spec.fallback), Minimum: httpDurationString(spec.minimum), Maximum: httpDurationString(spec.maximum), Sources: sources, RestartRequired: true}
	}
	return out
}
func ParameterDefinitionsJSON() ([]byte, error) {
	b, err := json.MarshalIndent(ParameterDefinitionsV27(), "", "  ")
	return append(b, '\n'), err
}

// The integer limits apply to normalized constructed values. The only raw
// sentinel is zero, selecting the typed default while preserving YAML origin.
type integerParameterID uint8

const (
	networkIdleTotalParameter integerParameterID = iota
	networkIdleHostParameter
	networkMaxConnectionsParameter
	postgresMaxConnectionsParameter
	postgresMinConnectionsParameter
	serverListenBacklogParameter
)

type integerParameter struct {
	key, group                 string
	fallback, minimum, maximum int
	zeroIsDefault              bool
}

var integerParameters = [...]integerParameter{
	{"network.max_idle_connections", "network", 1024, 1, 10000, true},
	{"network.max_idle_connections_per_host", "network", 256, 1, 10000, true},
	{"network.max_connections_per_host", "network", 0, 0, 10000, false},
	{"storage.database.max_connections", "database", 10, 1, 1000, true},
	{"storage.database.min_connections", "database", 1, 0, 1000, false},
	// The accept-queue bounds are the range Windows accepts for
	// SOMAXCONN_HINT; the default matches Linux's net.core.somaxconn.
	{"server.listen_backlog", "server", 4096, 200, 65535, true},
}

const networkIPv4Default = false

func normalizedInteger(id integerParameterID, value int) int {
	if value == 0 && integerParameters[id].zeroIsDefault {
		return integerParameters[id].fallback
	}
	return value
}
func validIntegerApplied(id integerParameterID, value int) bool {
	s := integerParameters[id]
	return value >= s.minimum && value <= s.maximum
}
func validDurationApplied(id durationParameterID, value time.Duration) bool {
	s := durationParameters[id]
	return value == 0 && s.zeroIsUnlimited || value >= s.minimum && value <= s.maximum
}
func durationDefinition(id durationParameterID) ParameterDefinition {
	s := durationParameters[id]
	sources := []string{"default", "yaml"}
	if s.environment != "" {
		sources = append(sources, "environment")
	}
	return ParameterDefinition{Key: s.key, Group: s.group, Kind: "duration", Default: durationDefaultText(id), Minimum: httpDurationString(s.minimum), Maximum: httpDurationString(s.maximum), Sources: sources, RestartRequired: true}
}

// ParameterDescriptor is a closed typed wire union; it cannot project an
// arbitrary Config value or be constructed by an external implementation.
type ParameterDescriptor interface {
	parameterDescriptor()
	bootSpec() (string, string)
}

func (d ParameterDefinition) parameterDescriptor()       {}
func (d ParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }

type IntegerParameterDefinition struct {
	ParameterDefinition
	ZeroIsDefault bool `json:"zero_is_default"`
}

func (d IntegerParameterDefinition) parameterDescriptor()       {}
func (d IntegerParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }

type BooleanParameterDefinition struct {
	Key             string   `json:"key"`
	Group           string   `json:"group"`
	Kind            string   `json:"kind"`
	Default         bool     `json:"default"`
	Minimum         *string  `json:"minimum"`
	Maximum         *string  `json:"maximum"`
	Sources         []string `json:"sources"`
	RestartRequired bool     `json:"restart_required"`
}

func (d BooleanParameterDefinition) parameterDescriptor() {}
func (d BooleanParameterDefinition) bootSpec() (string, string) {
	return d.Key, strconv.FormatBool(d.Default)
}

type ParameterCatalogV2 struct {
	Version    int                   `json:"version"`
	Parameters []ParameterDescriptor `json:"parameters"`
}

func integerDefinition(id integerParameterID) IntegerParameterDefinition {
	s := integerParameters[id]
	return IntegerParameterDefinition{ParameterDefinition: ParameterDefinition{Key: s.key, Group: s.group, Kind: "integer", Default: strconv.Itoa(s.fallback), Minimum: strconv.Itoa(s.minimum), Maximum: strconv.Itoa(s.maximum), Sources: []string{"default", "yaml"}, RestartRequired: true}, ZeroIsDefault: s.zeroIsDefault}
}
func networkParameterDefinitions() []ParameterDescriptor {
	return []ParameterDescriptor{
		durationDefinition(networkRequestParameter), durationDefinition(networkHeaderParameter), durationDefinition(networkConnectParameter), durationDefinition(networkTLSParameter), durationDefinition(networkIdleParameter), integerDefinition(networkIdleTotalParameter), integerDefinition(networkIdleHostParameter), BooleanParameterDefinition{Key: "network.force_ipv4", Group: "network", Kind: "boolean", Default: networkIPv4Default, Sources: []string{"default", "yaml"}, RestartRequired: true}, durationDefinition(networkWaitParameter),
	}
}

// ParameterDefinitionsV2 is opt-in API metadata and the new console's generated
// contract. V1 remains the default API projection for existing clients.
func ParameterDefinitionsV2() ParameterCatalogV2 {
	out := ParameterCatalogV2{Version: 2, Parameters: make([]ParameterDescriptor, 0, 14)}
	for _, d := range ParameterDefinitions().Parameters {
		out.Parameters = append(out.Parameters, d)
	}
	out.Parameters = append(out.Parameters, networkParameterDefinitions()...)
	return out
}

// The pool family preserves three different zero contracts. In particular,
// zero minimum connections is an actual policy, not a default sentinel.
var poolParameterIDs = [...]integerParameterID{networkMaxConnectionsParameter, postgresMaxConnectionsParameter, postgresMinConnectionsParameter}

func poolParameterDefinitions() []IntegerParameterDefinition {
	out := make([]IntegerParameterDefinition, len(poolParameterIDs))
	for i, id := range poolParameterIDs {
		out[i] = integerDefinition(id)
	}
	return out
}

// ParameterDefinitionsV3 adds only the consumed pool family. Released V1/V2
// projections are unchanged and the console retains its existing V2 request.
func ParameterDefinitionsV3() ParameterCatalogV2 {
	out := ParameterDefinitionsV2()
	out.Version = 3
	for _, d := range poolParameterDefinitions() {
		out.Parameters = append(out.Parameters, d)
	}
	return out
}

func durationDefaultText(id durationParameterID) string {
	spec := durationParameters[id]
	if spec.defaultText != "" {
		return spec.defaultText
	}
	return httpDurationString(spec.fallback)
}

// Only the two session fallbacks accept zero outside their positive range.
// Existing duration descriptor shapes are unchanged; the marker is explicit
// only on those two new descriptors, and is never a lower-bound relaxation.
type UnlimitedDurationParameterDefinition struct {
	ParameterDefinition
	ZeroIsUnlimited bool `json:"zero_is_unlimited"`
}

func (d UnlimitedDurationParameterDefinition) parameterDescriptor()       {}
func (d UnlimitedDurationParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }

var postgresDurationParameterIDs = [...]durationParameterID{postgresLifetimeParameter, postgresIdleParameter, postgresHealthParameter, postgresConnectParameter, postgresAcquireParameter, postgresStartupParameter, postgresMigrationParameter, postgresStatementParameter, postgresIdleTransactionParameter}

func postgresParameterDefinitions() []ParameterDescriptor {
	out := make([]ParameterDescriptor, len(postgresDurationParameterIDs))
	for i, id := range postgresDurationParameterIDs {
		d := durationDefinition(id)
		out[i] = d
		if durationParameters[id].zeroIsUnlimited {
			out[i] = UnlimitedDurationParameterDefinition{d, true}
		}
	}
	return out
}

// ParameterDefinitionsV4 adds the nine consumed PostgreSQL durations without
// changing the released V1/V2/V3 projections or the console's V2 request.
func ParameterDefinitionsV4() ParameterCatalogV2 {
	out := ParameterDefinitionsV3()
	out.Version = 4
	out.Parameters = append(out.Parameters, postgresParameterDefinitions()...)
	return out
}

// Admission descriptors describe raw policy zero separately from positive
// inputs. A fallback is not a claim about a memory-derived applied limit.
type admissionParameterID uint8

const (
	admissionInflightParameter admissionParameterID = iota
	admissionBodyParameter
	admissionRelayCountParameter
	admissionRelayBufferParameter
	admissionPercentParameter
	admissionReserveParameter
)

type admissionParameter struct {
	key                        string
	minimum, maximum, fallback int
	zeroBehavior               string
}

var admissionParameters = [...]admissionParameter{
	{"network.max_inflight_requests", 1, 100000, 512, "default"},
	{"network.max_buffered_request_mib", 8, 65536, 256, "automatic_when_stream_admission"},
	{"network.max_relay_streams", 1, 100000, 2048, "automatic"},
	{"network.max_relay_buffer_mib", 16, 65536, 256, "automatic"},
	{"network.admission_memory_percent", 1, 100, 50, "default"},
	{"network.stream_reservation_kib", 80, 65536, 80, "default"},
}

func validAdmissionPolicy(id admissionParameterID, value int) bool {
	s := admissionParameters[id]
	return value == 0 || value >= s.minimum && value <= s.maximum
}
func admissionFallback(id admissionParameterID, value int) int {
	if value == 0 {
		return admissionParameters[id].fallback
	}
	return value
}

type AdmissionIntegerParameterDefinition struct {
	Key             string   `json:"key"`
	Group           string   `json:"group"`
	Kind            string   `json:"kind"`
	Default         string   `json:"default"`
	MinimumPositive string   `json:"minimum_positive"`
	Maximum         string   `json:"maximum"`
	Fallback        string   `json:"fallback"`
	ZeroBehavior    string   `json:"zero_behavior"`
	Sources         []string `json:"sources"`
	RestartRequired bool     `json:"restart_required"`
}

func (d AdmissionIntegerParameterDefinition) parameterDescriptor()       {}
func (d AdmissionIntegerParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }
func admissionDefinitions() []ParameterDescriptor {
	out := make([]ParameterDescriptor, len(admissionParameters))
	for i, s := range admissionParameters {
		out[i] = AdmissionIntegerParameterDefinition{Key: s.key, Group: "network", Kind: "admission_integer", Default: "0", MinimumPositive: strconv.Itoa(s.minimum), Maximum: strconv.Itoa(s.maximum), Fallback: strconv.Itoa(s.fallback), ZeroBehavior: s.zeroBehavior, Sources: []string{"default", "yaml"}, RestartRequired: true}
	}
	return out
}

// Configured runtime policy is separate from the runtime's observed ENV state.
// Sentinels are owned values, never an extensible operator expression language.
type runtimeIntegerParameterID uint8

const (
	runtimeGCParameter runtimeIntegerParameterID = iota
	runtimeMemoryParameter
)

type ParameterSentinel struct {
	Value    string `json:"value"`
	Behavior string `json:"behavior"`
}
type runtimeIntegerParameter struct {
	key                        string
	fallback, minimum, maximum int64
	sentinels                  []ParameterSentinel
}

var runtimeIntegerParameters = [...]runtimeIntegerParameter{
	{"runtime.gc_percent", DefaultGCPercent, -1, 2147483647, []ParameterSentinel{{"-1", "off"}}},
	{"runtime.memory_limit_mib", 0, -1, MaxRuntimeMemoryMiB, []ParameterSentinel{{"-1", "off"}, {"0", "automatic"}}},
}

func validRuntimeInteger(id runtimeIntegerParameterID, value int64) bool {
	s := runtimeIntegerParameters[id]
	return value >= s.minimum && value <= s.maximum
}

type RuntimeIntegerParameterDefinition struct {
	Key             string              `json:"key"`
	Group           string              `json:"group"`
	Kind            string              `json:"kind"`
	Default         string              `json:"default"`
	Minimum         string              `json:"minimum"`
	Maximum         string              `json:"maximum"`
	Sentinels       []ParameterSentinel `json:"sentinels"`
	Sources         []string            `json:"sources"`
	RestartRequired bool                `json:"restart_required"`
}

func (d RuntimeIntegerParameterDefinition) parameterDescriptor()       {}
func (d RuntimeIntegerParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }
func runtimeIntegerDefinition(id runtimeIntegerParameterID) RuntimeIntegerParameterDefinition {
	s := runtimeIntegerParameters[id]
	return RuntimeIntegerParameterDefinition{Key: s.key, Group: "runtime", Kind: "runtime_integer", Default: strconv.FormatInt(s.fallback, 10), Minimum: strconv.FormatInt(s.minimum, 10), Maximum: strconv.FormatInt(s.maximum, 10), Sentinels: append([]ParameterSentinel(nil), s.sentinels...), Sources: []string{"default", "yaml"}, RestartRequired: true}
}

type fractionParameter struct{ fallback, minimum, maximum float64 }

var runtimeShareParameter = fractionParameter{DefaultMemoryLimitShare, 0, 1}

func validRuntimeShare(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value > runtimeShareParameter.minimum && value <= runtimeShareParameter.maximum
}

type FractionParameterDefinition struct {
	Key              string   `json:"key"`
	Group            string   `json:"group"`
	Kind             string   `json:"kind"`
	Default          string   `json:"default"`
	Minimum          string   `json:"minimum"`
	MinimumExclusive bool     `json:"minimum_exclusive"`
	Maximum          string   `json:"maximum"`
	Sources          []string `json:"sources"`
	RestartRequired  bool     `json:"restart_required"`
}

func (d FractionParameterDefinition) parameterDescriptor()       {}
func (d FractionParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }
func runtimeShareDefinition() FractionParameterDefinition {
	s := runtimeShareParameter
	return FractionParameterDefinition{Key: "runtime.memory_limit_share", Group: "runtime", Kind: "fraction", Default: strconv.FormatFloat(s.fallback, 'g', -1, 64), Minimum: strconv.FormatFloat(s.minimum, 'g', -1, 64), Maximum: strconv.FormatFloat(s.maximum, 'g', -1, 64), MinimumExclusive: true, Sources: []string{"default", "yaml"}, RestartRequired: true}
}
func runtimeParameterDefinitions() []ParameterDescriptor {
	return []ParameterDescriptor{runtimeIntegerDefinition(runtimeGCParameter), runtimeShareDefinition(), runtimeIntegerDefinition(runtimeMemoryParameter)}
}

// V5 appends only the nine already-consumed admission/runtime policies.
func ParameterDefinitionsV5() ParameterCatalogV2 {
	out := ParameterDefinitionsV4()
	out.Version = 5
	out.Parameters = append(out.Parameters, admissionDefinitions()...)
	out.Parameters = append(out.Parameters, runtimeParameterDefinitions()...)
	return out
}
