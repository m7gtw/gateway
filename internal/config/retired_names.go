package config

import (
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// retiredConfigKeys maps a YAML key renamed before 1.0 to its new
// name. It is not an alias: the strict decoder still refuses the old key, and
// this table only turns its generic refusal into one that names the
// replacement, so a configuration with an old name fails with the fix in the message.
var retiredConfigKeys = []struct{ old, new, fix string }{
	{"quotas.organizations", "organizations", "use tenant organization IDs in quota policies"},
	{"quotas.projects", "projects", "declare each project with team_id and remove parent_id"},
	{"storage.postgres", "storage.database", "the keys inside keep their names"},
	{"clickhouse", "analytics_store", "add engine: clickhouse to it; the keys inside keep their names"},
}

// retiredConfigKeyError reports the first retired key present in doc, or nil.
// It is consulted only after the strict decoder has rejected the document.
func retiredConfigKeyError(doc *yaml.Node) error {
	for _, k := range retiredConfigKeys {
		if yamlPathPresent(doc, strings.Split(k.old, ".")) {
			return fmt.Errorf("configuration key %s was renamed to %s; rename it in the YAML (%s)", k.old, k.new, k.fix)
		}
	}
	return nil
}

func yamlPathPresent(n *yaml.Node, path []string) bool {
	for n != nil && (n.Kind == yaml.DocumentNode || n.Kind == yaml.AliasNode) {
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		} else if len(n.Content) == 1 {
			n = n.Content[0]
		} else {
			return false
		}
	}
	if len(path) == 0 {
		return true
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == path[0] && yamlPathPresent(n.Content[i+1], path[1:]) {
			return true
		}
	}
	return false
}

// retiredAnalyticsStoreVariables are the variable names the shipped
// deployments gave the bundled analytics store's credentials before the
// rename. Nothing sets them any more, so a YAML that still names one in
// analytics_store.username_env or password_env would read an unset variable
// and fail later on authentication; it is refused at load with the new name.
var retiredAnalyticsStoreVariables = map[string]string{
	"GATEWAY_CLICKHOUSE_USER":     "GATEWAY_ANALYTICS_STORE_USER",
	"GATEWAY_CLICKHOUSE_PASSWORD": "GATEWAY_ANALYTICS_STORE_PASSWORD",
}

// retiredFeatureIDs maps a feature flag renamed before 1.0 to its new
// id. Like retiredConfigKeys it is not an alias: the old id stays unknown,
// and the table only names the replacement in the refusal. Overrides saved
// under the old ids are renamed by database migration 195; historic audit
// rows keep the id they were written with.
var retiredFeatureIDs = map[string]string{
	"clickhouse_analytics":    "analytics_store_usage",
	"clickhouse_request_logs": "analytics_store_request_logs",
	"prometheus_metrics":      "metrics_endpoint",
	// The evaluator model has no version name; a deployment that
	// ran holds overrides and plan grants under evaluators_v2.
	"evaluators_v2": "evaluators",
}

// RetiredFeatureIDs returns a copy of the old id → new id table, for the
// boot-time rename of stored overrides and grants (store).
func RetiredFeatureIDs() map[string]string {
	out := make(map[string]string, len(retiredFeatureIDs))
	for old, renamed := range retiredFeatureIDs {
		out[old] = renamed
	}
	return out
}

// RetiredFeatureID returns the id a retired feature flag was renamed to.
func RetiredFeatureID(id string) (string, bool) {
	renamed, ok := retiredFeatureIDs[id]
	return renamed, ok
}

// unknownFeatureError refuses an unknown feature id, naming the new id when
// it is a retired one.
func unknownFeatureError(id string) error {
	if renamed, ok := RetiredFeatureID(id); ok {
		return fmt.Errorf("feature %s was renamed to %s; rename it in the features block", id, renamed)
	}
	return fmt.Errorf("unknown feature %q", id)
}
