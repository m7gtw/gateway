package main

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// These settings describe what infrastructure does, even when engine values change.
var engines = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Fields(`
postgres postgresql pg pgsql mysql mariadb sqlite sqlite3 mssql sqlserver oracle cockroach cockroachdb
clickhouse duckdb snowflake bigquery redshift druid pinot timescale timescaledb influx influxdb
redis valkey memcached memcache keydb dragonfly
mongo mongodb cassandra scylla dynamodb couchbase elasticsearch opensearch etcd
kafka redpanda rabbitmq nats pulsar sqs
prometheus
`) {
		m[s] = true
	}
	return m
}()

type exception struct {
	source, name, file, reason string
	nameRE, fileRE             *regexp.Regexp
}

func newException(source, name, file, reason string) exception {
	return exception{source, name, file, reason, regexp.MustCompile("^(?:" + name + ")$"), regexp.MustCompile("^(?:" + file + ")$")}
}

var policy = []exception{
	newException("env", "GATEWAY_POSTGRES_AUTO_MIGRATE", "internal/config/storage\\.go", "retired name, refused naming GATEWAY_DATABASE_AUTO_MIGRATE"),
	newException("env", "GATEWAY_CLICKHOUSE_(USER|PASSWORD)", "internal/config/retired_names\\.go", "retired variable names, refused in analytics_store.*_env naming GATEWAY_ANALYTICS_STORE_*"),
	newException("go-key", "GATEWAY_CLICKHOUSE_(USER|PASSWORD)", "internal/config/retired_names\\.go", "the same retired names as keys of the table that refuses them"),
	newException("go-key", "clickhouse_analytics|clickhouse_request_logs|prometheus_metrics", "internal/config/retired_names\\.go", "retired feature ids, the table that refuses them naming the new ids"),
	newException("deploy", "GATEWAY_POSTGRES_PASSWORD|GATEWAY_CLICKHOUSE_PASSWORD", "deploy/docker/compose\\.yaml", "named in the Compose refusal messages so an older .env file is told what to rename"),
	newException("deploy", "GATEWAY_POSTGRES_AUTO_MIGRATE", "deploy/helm/gateway/templates/_helpers\\.tpl", "named in the chart's extraEnv refusal"),
	newException("helm", "postgresql", "deploy/helm/gateway/values\\.schema\\.json", "retired Helm value, accepted by the schema only so the chart refuses it naming database.bundled"),
	newException("helm", "clickhouse", "deploy/helm/gateway/values\\.schema\\.json", "retired Helm value, accepted by the schema only so the chart refuses it naming analyticsStore.bundled"),
	newException("helm", "keda\\.prometheus", "deploy/helm/gateway/values\\.schema\\.json", "KEDA's Prometheus scaler trigger: the address of the operator's Prometheus server, which the scaler queries"),
	newException("go-key", "snowflake_cortex", "internal/gateway/pricing_sources\\.go", "the Snowflake Cortex model provider of the price catalog sources"),
	newException("env", "GATEWAY_TEST_(CLICKHOUSE_(ADDRESS|USER|PASSWORD)|REDIS_URL|MEMCACHED_ADDRESS)", "internal/testhygiene/check\\.go", "the owned test fixture's variables, which the test hygiene check refuses a test to skip on"),
}

var camel = regexp.MustCompile("([a-z0-9])([A-Z])")

func engineWord(name string) string {
	tokens := strings.FieldsFunc(strings.ToLower(camel.ReplaceAllString(name, "$1 $2")), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
	found := map[string]bool{}
	for _, w := range tokens {
		if engines[w] {
			found[w] = true
		}
	}
	if len(found) == 0 {
		return ""
	}
	return slices.Sorted(maps.Keys(found))[0]
}
