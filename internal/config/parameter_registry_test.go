package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDurationRegistryPreservesIndependentContractBounds(t *testing.T) {
	// These literal oracles are deliberately independent of registry generation.
	cases := []struct {
		id                 durationParameterID
		key, group         string
		fallback, min, max time.Duration
		env                bool
	}{
		{serverReadParameter, "server.read_timeout", "server", 30 * time.Second, 5 * time.Second, 300 * time.Second, true},
		{serverHeaderParameter, "server.read_header_timeout", "server", 5 * time.Second, time.Second, 60 * time.Second, false},
		{serverIdleParameter, "server.idle_timeout", "server", 60 * time.Second, time.Second, 1800 * time.Second, false},
		{lifecycleDrainParameter, "lifecycle.drain_delay", "lifecycle", 2 * time.Second, 0, 30 * time.Second, true},
		{lifecycleShutdownParameter, "lifecycle.shutdown_timeout", "lifecycle", 130 * time.Second, time.Second, 300 * time.Second, true},
	}
	seen := map[string]bool{}
	for i, tc := range cases {
		spec := durationParameters[tc.id]
		if spec.key != tc.key || spec.group != tc.group || spec.fallback != tc.fallback || spec.minimum != tc.min || spec.maximum != tc.max || (spec.environment != "") != tc.env || seen[spec.key] {
			t.Fatalf("registry contract changed: row%d", i)
		}
		seen[spec.key] = true
		for _, valid := range []time.Duration{tc.min, tc.fallback, tc.max} {
			got, err := parseParameterDuration(tc.id, valid.String())
			if err != nil || got != valid {
				t.Fatalf("valid boundary %s %s", tc.key, valid)
			}
		}
		for _, invalid := range []string{(tc.min - time.Nanosecond).String(), (tc.max + time.Nanosecond).String(), "private-canary://host/token"} {
			_, err := parseParameterDuration(tc.id, invalid)
			if err == nil || strings.Contains(err.Error(), "private-canary") {
				t.Fatalf("invalid boundary accepted or disclosed: %s", tc.key)
			}
		}
	}
	if _, err := parseParameterDuration(255, "1s"); err == nil {
		t.Fatal("unknown ID accepted")
	}
}
func TestParameterDefinitionsAreSafeAndIndependentlyOwned(t *testing.T) {
	a, b := ParameterDefinitions(), ParameterDefinitions()
	if a.Version != 1 || len(a.Parameters) != 5 {
		t.Fatal("wrong registry scope")
	}
	a.Parameters[0].Key = "private-canary"
	a.Parameters[0].Sources[0] = "changed"
	a.Parameters = append(a.Parameters, ParameterDefinition{})
	got, _ := json.Marshal(ParameterDefinitions())
	want, _ := json.Marshal(b)
	if !bytes.Equal(got, want) {
		t.Fatal("public mutation changed registry")
	}
	for _, forbidden := range []string{"GATEWAY_", "environment\" :", "private-canary", "://", "selector"} {
		if bytes.Contains(got, []byte(forbidden)) {
			t.Fatal("private registry data disclosed")
		}
	}
	raw, _ := ParameterDefinitionsJSON()
	again, _ := ParameterDefinitionsJSON()
	if !bytes.Equal(raw, again) {
		t.Fatal("unstable metadata encoding")
	}
}

func TestNetworkRegistryIndependentBoundsAndZeroNormalization(t *testing.T) {
	cases := []struct {
		id                 durationParameterID
		fallback, min, max time.Duration
	}{
		{networkRequestParameter, 120 * time.Second, 100 * time.Millisecond, 1800 * time.Second},
		{networkHeaderParameter, 30 * time.Second, 10 * time.Millisecond, 300 * time.Second},
		{networkConnectParameter, 10 * time.Second, 10 * time.Millisecond, 60 * time.Second},
		{networkTLSParameter, 10 * time.Second, 10 * time.Millisecond, 60 * time.Second},
		{networkIdleParameter, 90 * time.Second, time.Second, 1800 * time.Second},
		{networkWaitParameter, 2 * time.Second, 0, 30 * time.Second},
	}
	for _, c := range cases {
		d := durationParameters[c.id]
		if d.fallback != c.fallback || d.minimum != c.min || d.maximum != c.max || d.environment != "" {
			t.Fatal("network duration contract drift")
		}
		for _, value := range []time.Duration{c.fallback, c.min, c.max} {
			got, err := parseParameterDuration(c.id, value.String())
			if err != nil || got != value || !validDurationApplied(c.id, value) {
				t.Fatal("valid duration rejected")
			}
		}
		for _, value := range []time.Duration{c.min - time.Nanosecond, c.max + time.Nanosecond} {
			if validDurationApplied(c.id, value) {
				t.Fatal("outside duration accepted")
			}
			if _, err := parseParameterDuration(c.id, value.String()); err == nil {
				t.Fatal("outside parsed duration accepted")
			}
		}
	}
	for _, c := range []struct {
		id       integerParameterID
		fallback int
	}{{networkIdleTotalParameter, 1024}, {networkIdleHostParameter, 256}} {
		if normalizedInteger(c.id, 0) != c.fallback || normalizedInteger(c.id, 17) != 17 {
			t.Fatal("raw zero normalization changed")
		}
		for _, v := range []int{1, c.fallback, 10000} {
			if !validIntegerApplied(c.id, v) {
				t.Fatal("valid normalized count rejected")
			}
		}
		for _, v := range []int{-1, 0, 10001} {
			if validIntegerApplied(c.id, v) {
				t.Fatal("invalid normalized count accepted")
			}
		}
	}
	if networkIPv4Default || (Network{}).ForceIPv4 {
		t.Fatal("default boolean changed")
	}
	// These public getter oracles test the actual default consumers, not metadata.
	n := Network{}
	if n.TotalTimeout() != 120*time.Second || n.HeaderTimeout() != 30*time.Second || n.DialTimeout() != 10*time.Second || n.HandshakeTimeout() != 10*time.Second || n.IdleTimeout() != 90*time.Second || n.AdmissionWait() != 2*time.Second || n.IdleConnections() != 1024 || n.IdlePerHost() != 256 {
		t.Fatal("consumed defaults drifted")
	}
}
func TestParameterV2TypedMetadataOwnershipAndLegacyV1(t *testing.T) {
	a, b := ParameterDefinitionsV2(), ParameterDefinitionsV2()
	if a.Version != 2 || len(a.Parameters) != 14 || ParameterDefinitions().Version != 1 || len(ParameterDefinitions().Parameters) != 5 {
		t.Fatal("versioned family contract")
	}
	a.Parameters[0].(ParameterDefinition).Sources[0] = "changed"
	a.Parameters[10].(IntegerParameterDefinition).Sources[0] = "changed"
	a.Parameters[12].(BooleanParameterDefinition).Sources[0] = "changed"
	got, _ := json.Marshal(ParameterDefinitionsV2())
	want, _ := json.Marshal(b)
	if !bytes.Equal(got, want) {
		t.Fatal("V2 definitions alias")
	}
	raw, _ := ParameterDefinitionsJSON()
	var wire struct {
		Version    int
		Parameters []map[string]any
	}
	if json.Unmarshal(raw, &wire) != nil || wire.Version != 27 || len(wire.Parameters) != 118 {
		t.Fatal("producer notV27")
	}
	if last := wire.Parameters[117]; last["key"] != "models[].attempt_timeout" || last["kind"] != "managed_duration" || last["default"] != nil || last["minimum"] != "100ms" || last["maximum"] != "30m" || last["presence"] != "optional" {
		t.Fatal("producer V27 suffix", last)
	}
	if last := wire.Parameters[116]; last["key"] != "storage.database.admission_timeout" || last["kind"] != "duration" || last["default"] != "2s" || last["minimum"] != "250ms" || last["maximum"] != "30s" {
		t.Fatal("producer V26 suffix", last)
	}
	if last := wire.Parameters[115]; last["key"] != "server.listen_backlog" || last["kind"] != "integer" || last["default"] != "4096" || last["minimum"] != "200" || last["maximum"] != "65535" || last["zero_is_default"] != true {
		t.Fatal("producer V25 suffix", last)
	}
	for _, i := range []int{10, 11} {
		d := wire.Parameters[i]
		if d["kind"] != "integer" || d["minimum"] != "1" || d["maximum"] != "10000" || d["zero_is_default"] != true {
			t.Fatal("integer normalization metadata ambiguous")
		}
		if _, ok := d["default"].(string); !ok {
			t.Fatal("integer must remain exact decimal text")
		}
	}
	boolean := wire.Parameters[12]
	if boolean["kind"] != "boolean" || boolean["default"] != false || boolean["minimum"] != nil || boolean["maximum"] != nil || len(boolean) != 8 {
		t.Fatal("boolean metadata ambiguous")
	}
	if !bootstrapPrivacyProjection(raw) {
		t.Fatal("private metadata disclosed or compiled scopes differ")
	}

}

func TestPoolRegistryIndependentZeroContractsAndFrozenCatalogs(t *testing.T) {
	// These hashes were captured from the released pre-pool V1/V2 encodings.
	// Renamed storage.postgres.* and the postgres group to
	// storage.database.* and database in place in every version (owner
	// decision, no new version); from V3 on they hash the renamed bytes.
	for _, tc := range []struct {
		catalog any
		hash    string
	}{
		{ParameterDefinitions(), "3b6dbf9c9200324e95e40ce64c74a848554dc20afb66378eff2393a6d86b8fde"},
		{ParameterDefinitionsV2(), "327a3f088c6688097cf87cc8f19d1063516a7423444a80c3eb5d0788e9e72c99"},
		{ParameterDefinitionsV3(), "92d13a746f2b3cba7777288765427296e7e8350c866a4421c9e08ddc8eeb4b4d"},
		{ParameterDefinitionsV4(), "edba13f9ed35214413b796e2c20ee47011b17af37fc0b65196bc87619d3ebe7f"},
	} {
		raw, err := json.Marshal(tc.catalog)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != tc.hash {
			t.Fatal("released catalog bytes changed")
		}
	}
	cases := []struct {
		id                 integerParameterID
		key, group         string
		fallback, min, max int
		zeroDefault        bool
	}{
		{networkMaxConnectionsParameter, "network.max_connections_per_host", "network", 0, 0, 10000, false},
		{postgresMaxConnectionsParameter, "storage.database.max_connections", "database", 10, 1, 1000, true},
		{postgresMinConnectionsParameter, "storage.database.min_connections", "database", 1, 0, 1000, false},
	}
	for _, tc := range cases {
		d := integerDefinition(tc.id)
		if d.Key != tc.key || d.Group != tc.group || d.Default != strconv.Itoa(tc.fallback) || d.Minimum != strconv.Itoa(tc.min) || d.Maximum != strconv.Itoa(tc.max) || d.ZeroIsDefault != tc.zeroDefault {
			t.Fatal("pool contract drift")
		}
		for _, n := range []int{tc.min, tc.fallback, tc.max} {
			if !validIntegerApplied(tc.id, n) {
				t.Fatal("valid applied count refused")
			}
		}
		for _, n := range []int{tc.min - 1, tc.max + 1} {
			if validIntegerApplied(tc.id, n) {
				t.Fatal("outside applied count accepted")
			}
		}
		wantZero := 0
		if tc.zeroDefault {
			wantZero = tc.fallback
		}
		if normalizedInteger(tc.id, 0) != wantZero {
			t.Fatal("different zero contracts conflated")
		}
	}
	a, b := ParameterDefinitionsV3(), ParameterDefinitionsV3()
	if a.Version != 3 || len(a.Parameters) != 17 {
		t.Fatal("V3 scope drift")
	}
	for _, i := range []int{14, 15, 16} {
		a.Parameters[i].(IntegerParameterDefinition).Sources[0] = "changed"
	}
	got, _ := json.Marshal(ParameterDefinitionsV3())
	want, _ := json.Marshal(b)
	if !bytes.Equal(got, want) {
		t.Fatal("pool definitions alias callers")
	}
}

func TestPostgresDurationRegistryFixedBoundsDefaultsAndSpecialZero(t *testing.T) {
	cases := []struct {
		id            durationParameterID
		key, fallback string
		parsed        time.Duration
		unlimited     bool
	}{
		{postgresLifetimeParameter, "max_connection_lifetime", "30m", 30 * time.Minute, false},
		{postgresIdleParameter, "max_connection_idle_time", "5m", 5 * time.Minute, false},
		{postgresHealthParameter, "health_check_period", "1m", time.Minute, false},
		{postgresConnectParameter, "connect_timeout", "5s", 5 * time.Second, false},
		{postgresAcquireParameter, "acquire_timeout", "2s", 2 * time.Second, false},
		{postgresStartupParameter, "startup_timeout", "10s", 10 * time.Second, false},
		{postgresMigrationParameter, "migration_timeout", "1m", time.Minute, false},
		{postgresStatementParameter, "statement_timeout", "60s", time.Minute, true},
		{postgresIdleTransactionParameter, "idle_in_transaction_timeout", "60s", time.Minute, true},
	}
	defs := postgresParameterDefinitions()
	if len(defs) != 9 {
		t.Fatal("duration family cardinality")
	}
	for i, tc := range cases {
		d := durationDefinition(tc.id)
		spec := durationParameters[tc.id]
		if d.Key != "storage.database."+tc.key || d.Group != "database" || d.Default != tc.fallback || d.Minimum != "1ms" || d.Maximum != "24h0m" || spec.fallback != tc.parsed || spec.zeroIsUnlimited != tc.unlimited || spec.environment != "" {
			t.Fatal("literal PostgreSQL duration contract drift")
		}
		got, err := parseParameterDuration(tc.id, "")
		if err != nil || got != tc.parsed {
			t.Fatal("consumed default differs")
		}
		for _, value := range []time.Duration{time.Millisecond, 1500 * time.Microsecond, 24 * time.Hour} {
			got, err := parseParameterDuration(tc.id, value.String())
			if err != nil || got != value || !validDurationApplied(tc.id, value) {
				t.Fatal("valid positive duration refused")
			}
		}
		for _, value := range []time.Duration{-time.Nanosecond, time.Nanosecond, time.Millisecond - time.Nanosecond, 24*time.Hour + time.Nanosecond} {
			if validDurationApplied(tc.id, value) {
				t.Fatal("invalid duration accepted")
			}
			if _, err := parseParameterDuration(tc.id, value.String()); err == nil {
				t.Fatal("invalid parsed duration accepted")
			}
		}
		_, err = parseParameterDuration(tc.id, "0")
		if (err == nil) != tc.unlimited || validDurationApplied(tc.id, 0) != tc.unlimited {
			t.Fatal("zero exception changed positive lower bound")
		}
		raw, _ := json.Marshal(defs[i])
		var wire map[string]any
		_ = json.Unmarshal(raw, &wire)
		if tc.unlimited {
			if len(wire) != 9 || wire["zero_is_unlimited"] != true {
				t.Fatal("missing explicit unlimited marker")
			}
		} else if len(wire) != 8 {
			t.Fatal("regular duration acquired unlimited field")
		}
	}
	a, b := ParameterDefinitionsV4(), ParameterDefinitionsV4()
	if a.Version != 4 || len(a.Parameters) != 26 {
		t.Fatal("V4 scope drift")
	}
	a.Parameters[17].(ParameterDefinition).Sources[0] = "changed"
	a.Parameters[24].(UnlimitedDurationParameterDefinition).Sources[0] = "changed"
	got, _ := json.Marshal(ParameterDefinitionsV4())
	want, _ := json.Marshal(b)
	if !bytes.Equal(got, want) {
		t.Fatal("duration descriptors alias")
	}
}

func TestAdmissionRuntimeRegistryFixedPolicyOraclesAndOwnership(t *testing.T) {
	cases := []struct {
		id                 admissionParameterID
		key                string
		min, max, fallback int
		zero               string
	}{
		{admissionInflightParameter, "max_inflight_requests", 1, 100000, 512, "default"},
		{admissionBodyParameter, "max_buffered_request_mib", 8, 65536, 256, "automatic_when_stream_admission"},
		{admissionRelayCountParameter, "max_relay_streams", 1, 100000, 2048, "automatic"},
		{admissionRelayBufferParameter, "max_relay_buffer_mib", 16, 65536, 256, "automatic"},
		{admissionPercentParameter, "admission_memory_percent", 1, 100, 50, "default"},
		{admissionReserveParameter, "stream_reservation_kib", 80, 65536, 80, "default"},
	}
	defs := admissionDefinitions()
	for i, tc := range cases {
		d := defs[i].(AdmissionIntegerParameterDefinition)
		if d.Key != "network."+tc.key || d.Kind != "admission_integer" || d.Default != "0" || d.MinimumPositive != strconv.Itoa(tc.min) || d.Maximum != strconv.Itoa(tc.max) || d.Fallback != strconv.Itoa(tc.fallback) || d.ZeroBehavior != tc.zero {
			t.Fatal("admission policy metadata drift")
		}
		for _, n := range []int{0, tc.min, tc.max} {
			if !validAdmissionPolicy(tc.id, n) {
				t.Fatal("valid raw policy refused")
			}
		}
		invalid := []int{-1, tc.max + 1}
		if tc.min > 1 {
			invalid = append(invalid, tc.min-1)
		}
		for _, n := range invalid {
			if validAdmissionPolicy(tc.id, n) {
				t.Fatal("policy range gap accepted")
			}
		}
		if admissionFallback(tc.id, 0) != tc.fallback || admissionFallback(tc.id, tc.min) != tc.min {
			t.Fatal("consumed fallback drift")
		}
	}
	if validRuntimeInteger(runtimeGCParameter, -2) || validRuntimeInteger(runtimeGCParameter, 2147483648) || !validRuntimeInteger(runtimeGCParameter, 0) || !validRuntimeInteger(runtimeGCParameter, -1) || !validRuntimeInteger(runtimeMemoryParameter, 8796093022207) || validRuntimeInteger(runtimeMemoryParameter, 8796093022208) {
		t.Fatal("runtime integer contract drift")
	}
	for _, v := range []float64{math.SmallestNonzeroFloat64, 0.9, 1} {
		if !validRuntimeShare(v) {
			t.Fatal("valid finite fraction refused")
		}
	}
	for _, v := range []float64{0, -0.1, 1.0000001, math.Inf(1), math.Inf(-1), math.NaN()} {
		if validRuntimeShare(v) {
			t.Fatal("invalid fraction accepted")
		}
	}
	a, b := ParameterDefinitionsV5(), ParameterDefinitionsV5()
	if a.Version != 5 || len(a.Parameters) != 35 {
		t.Fatal("V5 scope drift")
	}
	gc := a.Parameters[32].(RuntimeIntegerParameterDefinition)
	gc.Sentinels[0].Value = "tampered"
	gc.Sources[0] = "tampered"
	memory := a.Parameters[34].(RuntimeIntegerParameterDefinition)
	memory.Sentinels[1].Behavior = "tampered"
	got, _ := json.Marshal(ParameterDefinitionsV5())
	want, _ := json.Marshal(b)
	if !bytes.Equal(got, want) {
		t.Fatal("nested descriptors alias registry")
	}
}

// Only these two exact compiled schema paths may contain public OAuth scopes.
// The generic URI/private-marker guard still applies everywhere else.
func bootstrapPrivacyProjection(raw []byte) bool {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	parameters, ok := doc["parameters"].([]any)
	if !ok {
		return false
	}
	found := false
	for _, item := range parameters {
		d, ok := item.(map[string]any)
		if !ok {
			return false
		}
		if d["key"] != "providers[].auth.type" {
			continue
		}
		if found {
			return false
		}
		found = true
		contexts, ok := d["contexts"].([]any)
		if !ok || len(contexts) != 10 {
			return false
		}
		for _, pair := range []struct {
			index     int
			typ, want string
		}{{3, "azure_entra", `["","https://cognitiveservices.azure.com/.default","https://ai.azure.com/.default"]`}, {4, "gcp_adc", `["","https://www.googleapis.com/auth/cloud-platform"]`}} {
			c, ok := contexts[pair.index].(map[string]any)
			if !ok || c["type"] != pair.typ {
				return false
			}
			b, _ := json.Marshal(c["scopes"])
			if string(b) != pair.want {
				return false
			}
			c["scopes"] = []string{}
		}
	}
	if !found {
		return false
	}
	projection, _ := json.Marshal(doc)
	for _, bad := range []string{"GATEWAY_", "://", "selector", "changed"} {
		if bytes.Contains(projection, []byte(bad)) {
			return false
		}
	}
	return true
}
func TestBootstrapPublicScopesCannotExcusePrivateURIsElsewhere(t *testing.T) {
	raw, _ := ParameterDefinitionsJSON()
	if !bootstrapPrivacyProjection(raw) {
		t.Fatal("fixed scopes rejected")
	}
	for _, misplaced := range []bool{true, false} {
		var doc map[string]any
		json.Unmarshal(raw, &doc)
		parameters := doc["parameters"].([]any)
		if misplaced {
			parameters[0].(map[string]any)["private"] = "https://www.googleapis.com/auth/cloud-platform"
		} else {
			parameters[84].(map[string]any)["contexts"].([]any)[4].(map[string]any)["scopes"] = []string{"", "https://unknown.invalid/private"}
		}
		bad, _ := json.Marshal(doc)
		if bootstrapPrivacyProjection(bad) {
			t.Fatal("scope exception escaped exact path/value")
		}
	}
}
