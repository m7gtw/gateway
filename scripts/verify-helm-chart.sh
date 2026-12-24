#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
chart=deploy/helm/gateway
command -v helm >/dev/null 2>&1 || { echo 'Helm is required to verify the chart' >&2; exit 1; }
cmp config/gateway.yaml "$chart/files/gateway.yaml"
cmp deploy/base/collector/collector.yaml "$chart/files/collector.yaml"
cmp deploy/observability/alert-rules.yml "$chart/files/alert-rules.yml"
cmp deploy/observability/slo-rules.yml "$chart/files/slo-rules.yml"
python3 -m json.tool "$chart/values.schema.json" >/dev/null
helm lint "$chart" >/dev/null
default_render=$(mktemp)
custom_render=$(mktemp)
digest_render=$(mktemp)
trap 'rm -f "$default_render" "$custom_render" "$digest_render"' EXIT HUP INT TERM
helm template gateway "$chart" --namespace m7gtw >"$default_render"
grep -Eq 'kind: Deployment' "$default_render"
# nameOverride replaces the chart name in every object name and selector
# label, the bundled database's included, and leaves no default-name label.
helm template gateway "$chart" --namespace m7gtw --set nameOverride=custom-name >"$custom_render"
for want in '  name: gateway-custom-name$' 'app.kubernetes.io/name: custom-name$' 'app.kubernetes.io/name: custom-name-postgresql$'; do
  grep -Eq "$want" "$custom_render" || { echo "nameOverride=custom-name does not reach: $want" >&2; exit 1; }
done
if grep -Eq 'app.kubernetes.io/name: gateway(-postgresql)?$' "$custom_render"; then echo 'nameOverride=custom-name left a default-name label' >&2; exit 1; fi
# The example Collector is off by default: the default
# release runs none. With collector.enabled it uses the same pinned image as
# the Kustomize component and the Compose profile.
collector_image=$(awk '/^[[:space:]]*image:/ {print $2; exit}' deploy/base/collector/otel-collector.yaml)
[ -n "$collector_image" ] || { echo 'Base Collector image missing' >&2; exit 1; }
if grep -Fq "image: \"$collector_image\"" "$default_render"; then echo 'the default release runs a Collector' >&2; exit 1; fi
helm template gateway "$chart" --namespace m7gtw --set collector.enabled=true | grep -Fq "image: \"$collector_image\"" || { echo 'collector.enabled=true renders no Collector' >&2; exit 1; }
grep -Eq 'startupProbe:' "$default_render"
# PostgreSQL is mandatory: the default release runs one, with the same
# pinned image as Compose and its password from the operator Secret.
db_image=$(awk '/^[[:space:]]*image: postgres:/ {print $2; exit}' deploy/docker/compose.yaml)
[ -n "$db_image" ] || { echo 'Compose PostgreSQL image missing' >&2; exit 1; }
grep -Fq "image: \"$db_image\"" "$default_render"
grep -Fq 'kind: StatefulSet' "$default_render"
grep -Fq 'secretKeyRef: {name: gateway-secrets, key: GATEWAY_DATABASE_PASSWORD}' "$default_render"
grep -Eq '^  name: gateway-postgres$' "$default_render"
# Its pod must never match a gateway selector (Deployment, Service, PDB, HPA,
# topology spread all select app.kubernetes.io/name: gateway + instance).
for profile in "" "-f $chart/values-ha.yaml"; do
  # shellcheck disable=SC2086
  helm template gateway "$chart" --namespace m7gtw $profile >"$custom_render"
  database=$(awk '/^kind: StatefulSet$/{p=1} /^---$/{p=0} p' "$custom_render")
  printf '%s\n' "$database" | grep -Eq 'app.kubernetes.io/name: gateway-postgresql$' || { echo 'PostgreSQL pod lacks its own name label' >&2; exit 1; }
  if printf '%s\n' "$database" | grep -Eq 'app.kubernetes.io/name: gateway$'; then
    echo 'PostgreSQL pod matches the gateway selectors' >&2
    exit 1
  fi
done
# Topology spread counts one revision, so a rollout cannot stack the new Pods.
helm template gateway "$chart" --namespace m7gtw -f "$chart/values-ha.yaml" >"$custom_render"
grep -Fq 'matchLabelKeys: [pod-template-hash]' "$custom_render" || { echo 'Topology spread counts old revisions' >&2; exit 1; }
# Scheduling is standard Pod spec, separately for the gateway and its database.
if grep -Eq '^ *(nodeSelector|tolerations|affinity):' "$default_render"; then
  echo 'Default chart pins Pod scheduling' >&2
  exit 1
fi
helm template gateway "$chart" --namespace m7gtw \
  --set nodeSelector.pool=gateway --set database.bundled.nodeSelector.pool=database \
  --set 'database.bundled.tolerations[0].key=dedicated' --set 'database.bundled.tolerations[0].operator=Exists' >"$custom_render"
gateway_pod=$(awk '/^kind: Deployment$/{p=1} /^---$/{p=0} p' "$custom_render" | grep -v 'name: gateway-gateway-otel')
printf '%s\n' "$gateway_pod" | grep -Fq 'pool: gateway' || { echo 'Gateway nodeSelector not rendered' >&2; exit 1; }
database=$(awk '/^kind: StatefulSet$/{p=1} /^---$/{p=0} p' "$custom_render")
printf '%s\n' "$database" | grep -Fq 'pool: database' || { echo 'PostgreSQL nodeSelector not rendered' >&2; exit 1; }
printf '%s\n' "$database" | grep -Fq 'key: dedicated' || { echo 'PostgreSQL tolerations not rendered' >&2; exit 1; }
if printf '%s\n' "$database" | grep -Fq 'pool: gateway'; then echo 'Gateway scheduling leaked into PostgreSQL' >&2; exit 1; fi
if helm template gateway "$chart" --namespace m7gtw --set nodeSelector.pool=1 --set-json 'tolerations="none"' >/dev/null 2>&1; then
  echo 'Invalid scheduling values were accepted' >&2
  exit 1
fi
helm template gateway "$chart" --namespace m7gtw --set database.bundled.enabled=false >"$custom_render"
if grep -Fq 'gateway-postgres' "$custom_render" || grep -Fq 'kind: StatefulSet' "$custom_render"; then
  echo 'External database still rendered the chart PostgreSQL' >&2
  exit 1
fi
if helm template gateway "$chart" --namespace m7gtw --set database.bundled.storage=lots >/dev/null 2>&1; then
  echo 'Invalid PostgreSQL storage size was accepted' >&2
  exit 1
fi
if grep -Fq 'name: GATEWAY_HTTP_READ_TIMEOUT' "$default_render"; then
 echo 'Default chart pins the optional HTTP ENV override' >&2
 exit 1
fi
# No Collector by default, so no endpoint is pointed at one; with
# collector.enabled the chart points the gateway at its own Collector.
if grep -Fq 'name: OTEL_EXPORTER_OTLP_LOGS_ENDPOINT' "$default_render"; then echo 'the default release points OTLP at a Collector it does not run' >&2; exit 1; fi
helm template gateway "$chart" --namespace m7gtw --set collector.enabled=true | grep -Eq 'name: OTEL_EXPORTER_OTLP_LOGS_ENDPOINT, value: "http://gateway-gateway-otel:4318/v1/logs"' || { echo 'collector.enabled=true does not point OTLP at the chart Collector' >&2; exit 1; }
helm template gateway "$chart" --namespace m7gtw \
  --set collector.enabled=false \
  --set gateway.existingConfigMap=operator-config \
  --set gateway.otlpLogsEndpoint=https://otel.example.test/v1/logs >"$custom_render"
grep -Eq 'name: operator-config' "$custom_render"
grep -Eq 'https://otel.example.test/v1/logs' "$custom_render"
if grep -Eq 'name: gateway-gateway-(otel|config)' "$custom_render"; then
  echo 'Disabled or external chart components were rendered' >&2
  exit 1
fi
helm template gateway "$chart" --namespace m7gtw \
  --set image.repository=registry.example.test/gateway \
  --set image.digest=sha256:0000000000000000000000000000000000000000000000000000000000000000 >"$digest_render"
grep -Fq 'image: "registry.example.test/gateway@sha256:0000000000000000000000000000000000000000000000000000000000000000"' "$digest_render"
if helm template gateway "$chart" --namespace m7gtw \
  --set gateway.existingConfigMap=operator-config --set gateway.config=unexpected >/dev/null 2>&1; then
  echo 'Conflicting config sources were accepted' >&2
  exit 1
fi
if helm template gateway "$chart" --namespace m7gtw --set image.digest=invalid >/dev/null 2>&1; then
  echo 'Invalid image digest was accepted' >&2
  exit 1
fi
if helm template gateway "$chart" --namespace m7gtw --set replicaCount=0 >/dev/null 2>&1; then
  echo 'Invalid replica count was accepted' >&2
  exit 1
fi
if helm template gateway "$chart" --namespace m7gtw --set gateway.configg=typo >/dev/null 2>&1; then
  echo 'Unknown chart value was accepted' >&2
  exit 1
fi
if helm template gateway "$chart" --set gateway.httpReadTimeoutSeconds=0 >/dev/null 2>&1; then
 echo 'Unbounded HTTP read timeout accepted' >&2
 exit 1
fi
if helm template gateway "$chart" --set gateway.httpReadTimeoutSeconds=301 >/dev/null 2>&1; then
 echo 'Oversized HTTP read timeout accepted' >&2
 exit 1
fi
helm template gateway "$chart" --set gateway.httpReadTimeoutSeconds=null >"$custom_render"
if grep -Fq 'name: GATEWAY_HTTP_READ_TIMEOUT' "$custom_render"; then
 echo 'Explicit null still pins HTTP ENV override' >&2
 exit 1
fi
helm template gateway "$chart" --set gateway.httpReadTimeoutSeconds=300 >"$custom_render"
grep -Fq 'name: GATEWAY_HTTP_READ_TIMEOUT, value: "300s"' "$custom_render"
helm template gateway "$chart" --set keda.enabled=true --set keda.prometheus.serverAddress=http://prometheus.monitoring:9090 >"$custom_render"
grep -Fq 'kind: ScaledObject' "$custom_render"
grep -Fq 'serverAddress: "http://prometheus.monitoring:9090"' "$custom_render"
if awk '/^---/{d=0;n=0} /^kind: Deployment/{d=1} d&&/^  name: gateway-gateway$/{n=1} n&&/^  replicas:/{found=1} END{exit !found}' "$custom_render"; then
  echo 'KEDA-owned Deployment still pins replicas' >&2
  exit 1
fi
if helm template gateway "$chart" --set keda.enabled=true --set autoscaling.enabled=true --set keda.prometheus.serverAddress=http://p:9090 >/dev/null 2>&1; then
  echo 'KEDA and HPA were both accepted' >&2
  exit 1
fi
if helm template gateway "$chart" --set keda.enabled=true >/dev/null 2>&1; then
  echo 'KEDA without Prometheus address accepted' >&2
  exit 1
fi
if grep -Fq 'kind: ScaledObject' "$default_render"; then
  echo 'KEDA rendered by default' >&2
  exit 1
fi
helm template gateway "$chart" --set gateway.existingTrustSecret=operator-trust >"$custom_render"
grep -Eq 'secretName: "operator-trust"' "$custom_render"
grep -Eq 'mountPath: /var/run/gateway/trust, readOnly: true' "$custom_render"
if helm template gateway "$chart" --set gateway.existingTrustSecret=bad/name >/dev/null 2>&1; then
  echo 'Invalid infrastructure Secret name accepted' >&2
  exit 1
fi

# Each option renders only when asked for, and each refusal names its cause.
# fails <expected message> <helm arguments...>: the render must fail with that message.
fails() {
  expected=$1
  shift
  if output=$(helm template gateway "$chart" --namespace m7gtw "$@" 2>&1); then
    echo "Accepted: $*" >&2
    exit 1
  fi
  printf '%s\n' "$output" | grep -Fq "$expected" || { echo "Wrong refusal for $*: $output" >&2; exit 1; }
}
# The retired names are refused with the new one, never aliased; another
# engine is refused by the schema.
retired_values=$(mktemp)
printf 'postgresql:\n  enabled: false\n' >"$retired_values"
fails 'postgresql was renamed to database.bundled' -f "$retired_values"
rm -f "$retired_values"
fails 'extraEnv GATEWAY_POSTGRES_AUTO_MIGRATE was renamed to GATEWAY_DATABASE_AUTO_MIGRATE' \
  --set 'extraEnv[0].name=GATEWAY_POSTGRES_AUTO_MIGRATE' --set-string 'extraEnv[0].value=false'
if helm template gateway "$chart" --namespace m7gtw --set database.engine=mysql >/dev/null 2>&1; then
  echo 'An unsupported database engine was accepted' >&2
  exit 1
fi
printf 'clickhouse:\n  enabled: true\n' >"$retired_values"
fails 'clickhouse was renamed to analyticsStore.bundled' -f "$retired_values"
rm -f "$retired_values"
if helm template gateway "$chart" --namespace m7gtw --set analyticsStore.engine=duckdb >/dev/null 2>&1; then
  echo 'An unsupported analytics store engine was accepted' >&2
  exit 1
fi
# A gateway YAML with a retired name fails the render with the new name, before any Pod
# rolls out; so does a chart engine that differs from the YAML's.
retired_config=$(mktemp)
sed 's/^  database: # the main database/  postgres: # the main database/' config/gateway.yaml >"$retired_config"
fails 'storage.postgres was renamed to storage.database' --set-file gateway.config="$retired_config"
sed 's/^analytics_store:$/clickhouse:/' config/gateway.yaml >"$retired_config"
fails 'clickhouse was renamed to analytics_store' --set-file gateway.config="$retired_config"
for flag in clickhouse_analytics:analytics_store_usage clickhouse_request_logs:analytics_store_request_logs prometheus_metrics:metrics_endpoint; do
  sed "s/^  ${flag#*:}: /  ${flag%%:*}: /" config/gateway.yaml >"$retired_config"
  fails "feature ${flag%%:*} was renamed to ${flag#*:}" --set-file gateway.config="$retired_config"
done
sed 's/^    engine: postgres /    engine: mysql /' config/gateway.yaml >"$retired_config"
fails 'database.engine postgres does not match storage.database.engine mysql' --set-file gateway.config="$retired_config"
sed 's/^  engine: clickhouse /  engine: duckdb /' config/gateway.yaml >"$retired_config"
fails 'analyticsStore.engine clickhouse does not match analytics_store.engine duckdb' --set-file gateway.config="$retired_config"
sed 's/^  username_env: "" # environment variable (or <NAME>_FILE) with the user$/  username_env: GATEWAY_CLICKHOUSE_USER/' config/gateway.yaml >"$retired_config"
grep -Fq 'username_env: GATEWAY_CLICKHOUSE_USER' "$retired_config" || { echo 'analytics_store username_env fixture did not apply' >&2; exit 1; }
fails 'analytics_store.username_env GATEWAY_CLICKHOUSE_USER was renamed to GATEWAY_ANALYTICS_STORE_USER' \
  --set-file gateway.config="$retired_config" --set analyticsStore.bundled.enabled=true --set gateway.existingSecret=gateway-secrets
rm -f "$retired_config"
# The bundled analytics store keeps its resource names and reads the new
# Secret key; the gateway gets the new user variable.
helm template gateway "$chart" --namespace m7gtw --set analyticsStore.bundled.enabled=true --set gateway.existingSecret=gateway-secrets >"$custom_render"
grep -Eq '^  name: gateway-clickhouse$' "$custom_render" || { echo 'Bundled analytics store Service renamed' >&2; exit 1; }
grep -Fq 'secretKeyRef: {name: gateway-secrets, key: GATEWAY_ANALYTICS_STORE_PASSWORD}' "$custom_render" || { echo 'Bundled analytics store lacks the new password key' >&2; exit 1; }
grep -Fq '{name: GATEWAY_ANALYTICS_STORE_USER, value: gateway}' "$custom_render" || { echo 'Gateway lacks the analytics store user' >&2; exit 1; }
if grep -Fq 'GATEWAY_CLICKHOUSE_' "$custom_render"; then echo 'Old analytics store variable rendered' >&2; exit 1; fi
for kind in Ingress HorizontalPodAutoscaler PodDisruptionBudget; do
  if grep -Fq "kind: $kind" "$default_render"; then echo "$kind rendered by default" >&2; exit 1; fi
done
if grep -Eq 'name: PG(USER|PASSWORD)' "$default_render"; then echo 'Default chart reads database credentials from the environment' >&2; exit 1; fi

# Ingress: every rule points at the gateway Service port; TLS and annotations pass through.
helm template gateway "$chart" --namespace m7gtw --set ingress.enabled=true --set ingress.className=edge \
  --set 'ingress.annotations.example\.test/buffering=off' \
  --set 'ingress.hosts[0].host=gateway.example.test' --set 'ingress.hosts[0].paths[0].path=/' \
  --set 'ingress.hosts[1].paths[0].path=/v1' --set 'ingress.hosts[1].paths[0].pathType=Exact' \
  --set 'ingress.tls[0].secretName=gateway-tls' --set 'ingress.tls[0].hosts[0]=gateway.example.test' \
  --set service.port=9090 --show-only templates/ingress.yaml >"$custom_render"
grep -Fq 'kind: Ingress' "$custom_render"
grep -Fq 'ingressClassName: "edge"' "$custom_render"
grep -Fq 'example.test/buffering: "off"' "$custom_render"
grep -Fq -- '- host: "gateway.example.test"' "$custom_render"
grep -Fq 'secretName: "gateway-tls"' "$custom_render"
[ "$(grep -c 'name: gateway-gateway$' "$custom_render")" -eq 3 ] || { echo 'Ingress backends do not all name the gateway Service' >&2; exit 1; }
[ "$(grep -c 'number: 9090$' "$custom_render")" -eq 2 ] || { echo 'Ingress backends do not use service.port' >&2; exit 1; }
grep -Fq 'pathType: Prefix' "$custom_render" || { echo 'Ingress path lost its default pathType' >&2; exit 1; }
grep -Fq 'pathType: Exact' "$custom_render"
# A host-less rule matches any host and must not render an empty host.
if grep -Eq 'host: ""' "$custom_render"; then echo 'Ingress rendered an empty host' >&2; exit 1; fi
fails 'ingress.enabled requires at least one entry in ingress.hosts' --set ingress.enabled=true
if helm template gateway "$chart" --set ingress.enabled=true --set 'ingress.hosts[0].host=gateway.example.test' >/dev/null 2>&1; then
  echo 'Ingress host without paths accepted' >&2
  exit 1
fi
if helm template gateway "$chart" --set ingress.enabled=true --set 'ingress.hosts[0].paths[0].path=/' --set 'ingress.hosts[0].paths[0].pathType=Regex' >/dev/null 2>&1; then
  echo 'Invalid Ingress pathType accepted' >&2
  exit 1
fi
# Service.annotations reach the gateway Service unchanged (a cloud load
# balancer reads its settings there) and add to metrics.serviceAnnotations;
# a prometheus.io key set in both places is refused, as is a non-string value.
service_doc() {
  awk 'function flush() { if (k && n) printf "%s", doc; doc = ""; k = 0; n = 0 }
    /^---$/ { flush(); next } { doc = doc $0 "\n" }
    $0 == "kind: Service" { k = 1 } $0 == "  name: gateway-gateway" { n = 1 }
    END { flush() }' "$1"
}
if service_doc "$default_render" | grep -Fq 'annotations:'; then echo 'Gateway Service annotated by default' >&2; exit 1; fi
helm template gateway "$chart" --namespace m7gtw --show-only templates/gateway.yaml \
  --set-json 'service.annotations={"cloud.google.com/neg": "{\"ingress\": true}", "cloud.google.com/backend-config": "{\"default\": \"gateway\"}"}' >"$custom_render"
service_doc "$custom_render" | grep -Fq "cloud.google.com/neg: '{\"ingress\": true}'" || { echo 'service.annotations not rendered' >&2; exit 1; }
service_doc "$custom_render" | grep -Fq "cloud.google.com/backend-config: '{\"default\": \"gateway\"}'" || { echo 'service.annotations lost an entry' >&2; exit 1; }
if service_doc "$custom_render" | grep -Fq 'prometheus.io/'; then echo 'prometheus.io annotations without metrics.serviceAnnotations' >&2; exit 1; fi
helm template gateway "$chart" --namespace m7gtw --show-only templates/gateway.yaml --set metrics.serviceAnnotations=true \
  --set service.port=9090 --set-json 'service.annotations={"cloud.google.com/neg": "{\"ingress\": true}"}' >"$custom_render"
for want in 'prometheus.io/scrape: "true"' 'prometheus.io/path: /metrics' 'prometheus.io/port: "9090"' 'cloud.google.com/neg:'; do
  service_doc "$custom_render" | grep -Fq -- "$want" || { echo "Combined Service annotations lack $want" >&2; exit 1; }
done
helm template gateway "$chart" --namespace m7gtw --show-only templates/gateway.yaml -f "$chart/values-ha.yaml" >"$custom_render"
service_doc "$custom_render" | grep -Fq 'prometheus.io/port: "8080"' || { echo 'metrics.serviceAnnotations alone no longer renders the port' >&2; exit 1; }
fails 'service.annotations prometheus.io/port is also set by metrics.serviceAnnotations' --set metrics.serviceAnnotations=true \
  --set-string 'service.annotations.prometheus\.io/port=9999'
if helm template gateway "$chart" --set 'service.annotations.example\.test/n=1' >/dev/null 2>&1; then
  echo 'Non-string Service annotation accepted' >&2
  exit 1
fi

# HPA: memory is a second metric beside CPU, or the only one; at least one stays.
helm template gateway "$chart" --set autoscaling.enabled=true --set autoscaling.targetMemoryUtilizationPercentage=80 --show-only templates/availability.yaml >"$custom_render"
grep -Fq 'name: cpu' "$custom_render" || { echo 'Memory target dropped the CPU metric' >&2; exit 1; }
grep -Fq 'name: memory' "$custom_render"
grep -Fq 'averageUtilization: 80' "$custom_render"
helm template gateway "$chart" --set autoscaling.enabled=true --set autoscaling.targetMemoryUtilizationPercentage=80 --set autoscaling.targetCPUUtilizationPercentage=null --show-only templates/availability.yaml >"$custom_render"
if grep -Fq 'name: cpu' "$custom_render"; then echo 'Null CPU target still rendered' >&2; exit 1; fi
grep -Fq 'name: memory' "$custom_render"
helm template gateway "$chart" --set autoscaling.enabled=true --show-only templates/availability.yaml >"$custom_render"
if grep -Fq 'name: memory' "$custom_render"; then echo 'Memory metric rendered without a target' >&2; exit 1; fi
fails 'autoscaling needs targetCPUUtilizationPercentage, targetMemoryUtilizationPercentage or both' \
  --set autoscaling.enabled=true --set autoscaling.targetCPUUtilizationPercentage=null
fails 'autoscaling.targetMemoryUtilizationPercentage requires resources.requests.memory' \
  --set autoscaling.enabled=true --set autoscaling.targetMemoryUtilizationPercentage=80 --set resources.requests.memory=null

# PDB: maxUnavailable 1 stays the default; minAvailable is the alternative, never both.
helm template gateway "$chart" --set podDisruptionBudget.enabled=true --set replicaCount=2 --show-only templates/availability.yaml >"$custom_render"
grep -Fq 'maxUnavailable: 1' "$custom_render" || { echo 'PDB default changed' >&2; exit 1; }
helm template gateway "$chart" --set podDisruptionBudget.enabled=true --set replicaCount=3 \
  --set podDisruptionBudget.maxUnavailable=null --set podDisruptionBudget.minAvailable=2 --show-only templates/availability.yaml >"$custom_render"
grep -Fq 'minAvailable: 2' "$custom_render"
if grep -Fq 'maxUnavailable' "$custom_render"; then echo 'PDB rendered both fields' >&2; exit 1; fi
# KEDA's floor counts: with it at one replica, minAvailable 1 would block drains.
fails 'PDB requires at least two replicas' \
  --set keda.enabled=true --set keda.minReplicas=1 --set keda.prometheus.serverAddress=http://prometheus:9090 --set replicaCount=2 \
  --set podDisruptionBudget.enabled=true --set podDisruptionBudget.maxUnavailable=null --set podDisruptionBudget.minAvailable=1
fails 'podDisruptionBudget.minAvailable and podDisruptionBudget.maxUnavailable are mutually exclusive' \
  --set podDisruptionBudget.enabled=true --set replicaCount=2 --set podDisruptionBudget.minAvailable=1
fails 'podDisruptionBudget needs maxUnavailable or minAvailable' \
  --set podDisruptionBudget.enabled=true --set replicaCount=2 --set podDisruptionBudget.maxUnavailable=null
fails 'podDisruptionBudget.minAvailable must be below the minimum replicas' \
  --set podDisruptionBudget.enabled=true --set replicaCount=2 --set podDisruptionBudget.maxUnavailable=null --set podDisruptionBudget.minAvailable=2

# External database: URL without credentials, username and password only by reference.
external_db='--set database.bundled.enabled=false --set database.external.enabled=true --set database.external.host=db.example.test --set database.external.existingSecret=db-login'
# shellcheck disable=SC2086
helm template gateway "$chart" --namespace m7gtw $external_db --set database.external.port=6432 \
  --set database.external.name=gw_db --set database.external.sslmode=verify-full \
  --set database.external.usernameKey=user --set database.external.passwordKey=pass >"$custom_render"
grep -Fq 'name: GATEWAY_DATABASE_URL, value: "postgres://db.example.test:6432/gw_db?sslmode=verify-full"}' "$custom_render"
printf '%s\n' "$(grep -A2 'name: PGUSER$' "$custom_render")" | grep -Fq 'secretKeyRef: {name: "db-login", key: "user"}'
printf '%s\n' "$(grep -A2 'name: PGPASSWORD$' "$custom_render")" | grep -Fq 'secretKeyRef: {name: "db-login", key: "pass"}'
if grep -Fq 'gateway-postgres' "$custom_render"; then echo 'External database still rendered the chart PostgreSQL' >&2; exit 1; fi
# The render never holds a credential: no userinfo in a URL, no literal PGPASSWORD value.
if grep -Eq 'postgres(ql)?://[^/" ]*@' "$custom_render" || grep -Eq 'name: PGPASSWORD, value' "$custom_render"; then
  echo 'Rendered manifest carries a database credential' >&2
  exit 1
fi
# The URL variable follows storage.database_url_env in the chart's YAML.
sed 's/database_url_env: GATEWAY_DATABASE_URL/database_url_env: DATABASE_URL/' "$chart/files/gateway.yaml" >"$digest_render"
# shellcheck disable=SC2086
helm template gateway "$chart" $external_db --set-file gateway.config="$digest_render" >"$custom_render"
grep -Fq 'name: DATABASE_URL, value: "postgres://db.example.test:5432/gateway?sslmode=require"}' "$custom_render"
fails 'database.external.enabled requires database.bundled.enabled=false' \
  --set database.external.enabled=true --set database.external.host=db.example.test --set database.external.existingSecret=db-login
fails 'database.external.enabled requires database.external.host' \
  --set database.bundled.enabled=false --set database.external.enabled=true --set database.external.existingSecret=db-login
fails 'database.external.enabled requires database.external.existingSecret' \
  --set database.bundled.enabled=false --set database.external.enabled=true --set database.external.host=db.example.test
for bad in 'database.external.sslmode=off' 'database.external.host=db/evil' 'database.external.name=a?b' 'database.external.port=0'; do
  # shellcheck disable=SC2086
  if helm template gateway "$chart" $external_db --set "$bad" >/dev/null 2>&1; then
    echo "Invalid external database value accepted: $bad" >&2
    exit 1
  fi
done

# The migration Job is off by default; on, it is a pre-install/pre-upgrade
# hook running `gateway migrate` with the gateway's image, Secret and database
# settings, and the Deployment stops migrating at boot.
for kind in 'kind: Job' 'helm.sh/hook'; do
  if grep -Fq "$kind" "$default_render"; then echo "Migration hook rendered by default ($kind)" >&2; exit 1; fi
done
if grep -Fq 'name: GATEWAY_DATABASE_AUTO_MIGRATE' "$default_render"; then echo 'Default chart turns boot migrations off' >&2; exit 1; fi
fails 'migrations.job.enabled requires database.bundled.enabled=false' --set migrations.job.enabled=true
# shellcheck disable=SC2086
helm template gateway "$chart" --namespace m7gtw $external_db --set migrations.job.enabled=true \
  --set migrations.job.backoffLimit=2 --set migrations.job.activeDeadlineSeconds=300 --set migrations.job.ttlSecondsAfterFinished=600 \
  --set image.repository=registry.example.test/gateway \
  --set image.digest=sha256:0000000000000000000000000000000000000000000000000000000000000000 >"$custom_render"
job=$(awk '/^kind: Job$/{p=1} /^---$/{p=0} p' "$custom_render")
printf '%s\n' "$job" | grep -Fq 'helm.sh/hook: pre-install,pre-upgrade' || { echo 'Migration Job is not a pre-install/pre-upgrade hook' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'helm.sh/hook-delete-policy: before-hook-creation' || { echo 'Migration Job lacks its delete policy' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'args: [migrate]' || { echo 'Migration Job does not run gateway migrate' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'backoffLimit: 2' || { echo 'Migration backoffLimit not rendered' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'activeDeadlineSeconds: 300' || { echo 'Migration activeDeadlineSeconds not rendered' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'ttlSecondsAfterFinished: 600' || { echo 'Migration ttlSecondsAfterFinished not rendered' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'image: "registry.example.test/gateway@sha256:0000000000000000000000000000000000000000000000000000000000000000"' || { echo 'Migration Job image differs from the gateway' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'secretRef: {name: gateway-secrets}' || { echo 'Migration Job lacks the gateway Secret' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'name: GATEWAY_DATABASE_URL, value: "postgres://db.example.test:5432/gateway?sslmode=require"}' || { echo 'Migration Job lacks the external database URL' >&2; exit 1; }
printf '%s\n' "$(printf '%s\n' "$job" | grep -A2 'name: PGPASSWORD$')" | grep -Fq 'secretKeyRef: {name: "db-login", key: "password"}' || { echo 'Migration Job lacks the database password reference' >&2; exit 1; }
printf '%s\n' "$job" | grep -Fq 'name: gateway-gateway-migrate-config' || { echo 'Migration Job does not mount its own hook ConfigMap' >&2; exit 1; }
if printf '%s\n' "$job" | grep -Fq 'name: GATEWAY_DATABASE_AUTO_MIGRATE'; then echo 'Migration Job turns its own migrations off' >&2; exit 1; fi
# The hook copy of the YAML is this revision's, created before the Job and dropped after success.
hook_config=$(awk '/^kind: ConfigMap$/{p=1} /^---$/{p=0} p' "$custom_render" | awk '/name: gateway-gateway-migrate-config/{f=1} f')
printf '%s\n' "$hook_config" | grep -Fq 'helm.sh/hook-weight: "-10"' || { echo 'Hook ConfigMap is not created before the Job' >&2; exit 1; }
printf '%s\n' "$hook_config" | grep -Fq 'hook-delete-policy: before-hook-creation,hook-succeeded' || { echo 'Hook ConfigMap is never cleaned up' >&2; exit 1; }
printf '%s\n' "$hook_config" | grep -Fq 'auto_migrate: true' || { echo 'Hook ConfigMap lacks the gateway YAML' >&2; exit 1; }
deployment=$(awk '/^kind: Deployment$/{p=1} /^---$/{p=0} p' "$custom_render" | grep -v 'name: gateway-gateway-otel')
printf '%s\n' "$deployment" | grep -Fq '{name: GATEWAY_DATABASE_AUTO_MIGRATE, value: "false"}' || { echo 'Deployment still migrates at boot with the Job on' >&2; exit 1; }
# An operator ConfigMap is mounted as is: no hook copy is rendered.
# shellcheck disable=SC2086
helm template gateway "$chart" --namespace m7gtw $external_db --set migrations.job.enabled=true \
  --set gateway.existingConfigMap=operator-config --show-only templates/migrations.yaml >"$custom_render"
if grep -Fq 'kind: ConfigMap' "$custom_render"; then echo 'Hook ConfigMap rendered beside an existing ConfigMap' >&2; exit 1; fi
grep -Fq 'name: operator-config' "$custom_render" || { echo 'Migration Job does not mount the existing ConfigMap' >&2; exit 1; }
# No gateway selector (Service, Deployment, topology spread, PDB, Collector) may
# reach the Job's Pod: a finished Job Pod under the PDB's selector fails it
# ("jobs.batch does not implement the scale subresource") and blocks every drain.
# shellcheck disable=SC2086
helm template gateway "$chart" --namespace m7gtw $external_db --set migrations.job.enabled=true \
  --set replicaCount=2 --set podDisruptionBudget.enabled=true --set autoscaling.enabled=true \
  --set topologySpread.enabled=true --set collector.enabled=true >"$custom_render"
python3 - "$custom_render" <<'PY'
import re
import sys

docs = open(sys.argv[1]).read().split("\n---")
scalar = re.compile(r"^(\s*)([A-Za-z0-9./_-]+):\s*(.*?)\s*$")


def flow(text):
    return dict(part.split(":", 1) for part in text.strip("{} ").split(",") if ":" in part)


def block(lines, start, indent):
    out = {}
    for line in lines[start + 1:]:
        m = scalar.match(line)
        if not line.strip():
            continue
        if not m or len(m.group(1)) <= indent:
            break
        out[m.group(2)] = m.group(3).strip('"')
    return out


selectors, pod = [], None
for doc in docs:
    lines = doc.splitlines()
    kind = next((l.split(":", 1)[1].strip() for l in lines if l.startswith("kind:")), "")
    for i, line in enumerate(lines):
        m = scalar.match(line)
        if not m:
            continue
        indent, key, value = len(m.group(1)), m.group(2), m.group(3)
        if kind == "Job" and key == "labels" and indent == 6:
            pod = block(lines, i, indent)
        if key in ("selector", "matchLabels") and kind != "Job":
            labels = flow(value) if value.startswith("{") else block(lines, i, indent)
            labels = {k.strip(): v.strip().strip('"') for k, v in labels.items() if k.strip() != "matchLabels"}
            if labels:
                selectors.append((kind, labels))
if not pod or pod.get("app.kubernetes.io/component") != "migrations":
    sys.exit("Migration Job Pod labels not found")
kinds = {k for k, _ in selectors}
if not {"Deployment", "Service", "PodDisruptionBudget"} <= kinds:
    sys.exit("Gateway selectors not found: %s" % sorted(kinds))
for kind, labels in selectors:
    if all(pod.get(k) == v for k, v in labels.items()):
        sys.exit("%s selector %s matches the migration Job Pod" % (kind, labels))
PY
for bad in 'migrations.job.backoffLimit=-1' 'migrations.job.activeDeadlineSeconds=5' 'migrations.job.enabled=yes' 'migrations.job.typo=1'; do
  # shellcheck disable=SC2086
  if helm template gateway "$chart" $external_db --set migrations.job.enabled=true --set "$bad" >/dev/null 2>&1; then
    echo "Invalid migration Job value accepted: $bad" >&2
    exit 1
  fi
done

# Identity, registry, Pod metadata, extra container settings,
# ServiceMonitor and NetworkPolicy. None renders by default.
for kind in 'kind: ServiceAccount' 'kind: ServiceMonitor' 'kind: PrometheusRule' 'kind: NetworkPolicy' 'serviceAccountName:' 'automountServiceAccountToken:' 'imagePullSecrets:'; do
  if grep -Fq "$kind" "$default_render"; then echo "Rendered by default: $kind" >&2; exit 1; fi
done
extras=$(mktemp)
trap 'rm -f "$default_render" "$custom_render" "$digest_render" "$extras"' EXIT HUP INT TERM
cat >"$extras" <<'YAML'
serviceAccount:
  create: true
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::000000000000:role/gateway"}
  automountServiceAccountToken: false
imagePullSecrets: [{name: registry-login}]
podAnnotations: {example.test/owner: platform}
podLabels: {azure.workload.identity/use: "true"}
extraEnv:
  - {name: EXTRA_FLAG, value: "1"}
extraEnvFrom:
  - configMapRef: {name: extra-env}
extraVolumes:
  - {name: scratch, emptyDir: {}}
extraVolumeMounts:
  - {name: scratch, mountPath: /var/scratch}
serviceMonitor:
  enabled: true
  labels: {release: prometheus}
networkPolicy:
  enabled: true
  ingressFrom:
    - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: edge}}
YAML
helm template gateway "$chart" --namespace m7gtw -f "$extras" --set collector.enabled=true >"$custom_render"
# section <kind> [name]: the rendered documents of that kind (and metadata.name).
section() {
  awk -v kind="kind: $1" -v name="  name: ${2:-}" '
    function flush() { if (keep) printf "%s", doc; doc = ""; keep = 0; k = 0; n = (name == "  name: ") }
    BEGIN { flush() }
    /^---$/ { flush(); next }
    { doc = doc $0 "\n" }
    $0 == kind { k = 1 }
    k && $0 == name { n = 1 }
    k && n { keep = 1 }
    END { flush() }' "$custom_render"
}
deployment=$(section Deployment gateway-gateway)
printf '%s\n' "$(section ServiceAccount)" | grep -Fq 'eks.amazonaws.com/role-arn: arn:aws:iam::000000000000:role/gateway' || { echo 'ServiceAccount lacks its annotations' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq 'serviceAccountName: "gateway-gateway"' || { echo 'Deployment does not run as the chart ServiceAccount' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq 'automountServiceAccountToken: false' || { echo 'automountServiceAccountToken not rendered' >&2; exit 1; }
# Every Pod the chart runs pulls with the registry Secret: gateway, PostgreSQL, Collector.
[ "$(grep -c -- '- name: registry-login' "$custom_render")" -eq 3 ] || { echo 'imagePullSecrets missing on a chart Pod' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq 'example.test/owner: platform' || { echo 'podAnnotations not rendered' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq 'checksum/config:' || { echo 'podAnnotations dropped the config checksum' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq 'azure.workload.identity/use: "true"' || { echo 'podLabels not rendered' >&2; exit 1; }
# Labels never enter a selector: Deployment, Service, ServiceMonitor, NetworkPolicy.
selectors=$(awk '/^  (selector|podSelector):$/ {p=1; next} /^  [a-zA-Z]/ {p=0} p' "$custom_render")
if printf '%s\n' "$selectors" | grep -Fq 'azure.workload.identity'; then echo 'podLabels entered a selector' >&2; exit 1; fi
printf '%s\n' "$deployment" | grep -Fq -- '- name: EXTRA_FLAG' || { echo 'extraEnv not rendered' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq -- '- configMapRef:' || { echo 'extraEnvFrom not rendered' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq -- '- mountPath: /var/scratch' || { echo 'extraVolumeMounts not rendered' >&2; exit 1; }
printf '%s\n' "$deployment" | grep -Fq -- '- emptyDir: {}' || { echo 'extraVolumes not rendered' >&2; exit 1; }
monitor=$(section ServiceMonitor)
for want in 'release: prometheus' '- port: http' 'path: /metrics' 'interval: 30s' 'scrapeTimeout: 10s'; do
  printf '%s\n' "$monitor" | grep -Fq -- "$want" || { echo "ServiceMonitor lacks $want" >&2; exit 1; }
done
for want in '      scheme: http'; do
  printf '%s\n' "$monitor" | grep -Fxq -- "$want" || { echo "ServiceMonitor lacks $want" >&2; exit 1; }
done
# Without TLS values the monitor scrapes plain HTTP and renders no
# tlsConfig; with them it scrapes https with exactly the given tlsConfig.
if printf '%s\n' "$monitor" | grep -Fq 'tlsConfig:'; then echo 'ServiceMonitor rendered tlsConfig without TLS values' >&2; exit 1; fi
tls_monitor=$(helm template gateway "$chart" --namespace m7gtw --set serviceMonitor.enabled=true --set serviceMonitor.scheme=https \
  --set serviceMonitor.tlsConfig.serverName=gateway.example.test --set serviceMonitor.tlsConfig.ca.secret.name=gateway-ca --set serviceMonitor.tlsConfig.ca.secret.key=ca.crt)
for want in '      scheme: https' '      tlsConfig:' '        serverName: gateway.example.test' '            name: gateway-ca' '            key: ca.crt'; do
  printf '%s\n' "$tls_monitor" | grep -Fxq -- "$want" || { echo "TLS ServiceMonitor lacks $want" >&2; exit 1; }
done
# No Secret named, no authorization; with one, Prometheus reads the
# metrics:read key from it, and the value never enters the manifest.
if printf '%s\n' "$monitor" | grep -Fq 'authorization:'; then echo 'ServiceMonitor rendered authorization without a Secret' >&2; exit 1; fi
auth_monitor=$(helm template gateway "$chart" --namespace m7gtw --set serviceMonitor.enabled=true --set serviceMonitor.authorization.secretName=prometheus-scrape --set serviceMonitor.authorization.key=metrics-key)
for want in '      authorization:' '        type: Bearer' '          name: "prometheus-scrape"' '          key: "metrics-key"'; do
  printf '%s\n' "$auth_monitor" | grep -Fxq -- "$want" || { echo "authorized ServiceMonitor lacks $want" >&2; exit 1; }
done
# The install notes warn when an Ingress routes /metrics and the gateway
# YAML leaves metrics_auth off, and stay quiet when it is on or not routed.
# The shipped configuration turns features.metrics_auth on: an Ingress over
# / is then no warning. An external ConfigMap is never read, so it warns.
metrics_default=$(helm install gateway "$chart" --dry-run=client --namespace m7gtw --set ingress.enabled=true --set 'ingress.hosts[0].host=gw.example.test' --set 'ingress.hosts[0].paths[0].path=/')
if printf '%s\n' "$metrics_default" | grep -Fq 'WARNING: the Ingress routes /metrics'; then echo 'notes warn about /metrics although the shipped configuration authenticates it' >&2; exit 1; fi
metrics_open=$(helm install gateway "$chart" --dry-run=client --namespace m7gtw --set ingress.enabled=true --set 'ingress.hosts[0].host=gw.example.test' --set 'ingress.hosts[0].paths[0].path=/' --set gateway.existingConfigMap=gateway-config)
printf '%s\n' "$metrics_open" | grep -Fq 'WARNING: the Ingress routes /metrics' || { echo 'notes do not warn about an unauthenticated /metrics on the Ingress' >&2; exit 1; }
metrics_auth_config=$(mktemp)
sed 's/^  metrics_auth: false/  metrics_auth: true/' "$chart/files/gateway.yaml" >"$metrics_auth_config"
grep -q '^  metrics_auth: true' "$metrics_auth_config" || { echo 'metrics_auth not found in the bundled gateway YAML' >&2; exit 1; }
for quiet in "--set-file gateway.config=$metrics_auth_config --set ingress.hosts[0].paths[0].path=/" "--set ingress.hosts[0].paths[0].path=/v1"; do
  # shellcheck disable=SC2086 # the words are separate flags
  if helm install gateway "$chart" --dry-run=client --namespace m7gtw --set ingress.enabled=true --set 'ingress.hosts[0].host=gw.example.test' $quiet | grep -Fq 'WARNING: the Ingress routes /metrics'; then echo "notes warn about /metrics with $quiet" >&2; exit 1; fi
done
rm -f "$metrics_auth_config"
# The ServiceMonitor alone renders no rules; alertRules adds them as a
# PrometheusRule with the monitor labels and the rule text unchanged (label
# templates included), and alertRules without the monitor renders nothing.
if grep -Fq 'kind: PrometheusRule' "$custom_render"; then echo 'PrometheusRule rendered without serviceMonitor.alertRules' >&2; exit 1; fi
rules_render=$(helm template gateway "$chart" --namespace m7gtw -f "$extras" --set serviceMonitor.alertRules=true)
rules=$(printf '%s\n' "$rules_render" | awk '/^---$/ {p=0} /^kind: PrometheusRule$/ {p=1} p')
for want in 'release: prometheus' 'alert: GatewayDatabaseDown' 'alert: GatewayCircuitOpen' 'expr: gateway_database_up == 0' 'summary: "Circuit open for {{ $labels.provider }} {{ $labels.model }}"'; do
  printf '%s\n' "$rules" | grep -Fq -- "$want" || { echo "PrometheusRule lacks $want" >&2; exit 1; }
done
[ "$(printf '%s\n' "$rules" | grep -c -- '- alert: ')" -eq "$(grep -c -- '- alert: ' deploy/observability/alert-rules.yml)" ] || { echo 'PrometheusRule lost alert rules' >&2; exit 1; }
if helm template gateway "$chart" --namespace m7gtw --set serviceMonitor.alertRules=true | grep -Fq 'kind: PrometheusRule'; then echo 'PrometheusRule rendered without the ServiceMonitor' >&2; exit 1; fi
# SloRules adds a second PrometheusRule with the SLO rules unchanged;
# off, or without the monitor, it renders nothing.
if printf '%s\n' "$rules_render" | grep -Fq 'record: gateway:inference_error_ratio:rate5m'; then echo 'SLO rules rendered without serviceMonitor.sloRules' >&2; exit 1; fi
slo_render=$(helm template gateway "$chart" --namespace m7gtw -f "$extras" --set serviceMonitor.sloRules=true)
for want in 'release: prometheus' 'record: gateway:inference_error_ratio:rate5m' 'alert: GatewayInferenceErrorBudgetFastBurn' 'alert: GatewayInferenceErrorBudgetSlowBurn'; do
  printf '%s\n' "$slo_render" | grep -Fq -- "$want" || { echo "SLO PrometheusRule lacks $want" >&2; exit 1; }
done
if printf '%s\n' "$slo_render" | grep -Fq 'alert: GatewayDatabaseDown'; then echo 'sloRules rendered the alert rules too' >&2; exit 1; fi
if helm template gateway "$chart" --namespace m7gtw --set serviceMonitor.sloRules=true | grep -Fq 'kind: PrometheusRule'; then echo 'SLO PrometheusRule rendered without the ServiceMonitor' >&2; exit 1; fi
policies=$(section NetworkPolicy)
printf '%s\n' "$policies" | grep -Fq '{port: http, protocol: TCP}' || { echo 'NetworkPolicy does not open the http port' >&2; exit 1; }
printf '%s\n' "$policies" | grep -Fq 'kubernetes.io/metadata.name: edge' || { echo 'NetworkPolicy ingressFrom not rendered' >&2; exit 1; }
printf '%s\n' "$policies" | grep -Fq 'name: gateway-gateway-postgresql' || { echo 'Chart PostgreSQL has no NetworkPolicy' >&2; exit 1; }
if printf '%s\n' "$policies" | grep -Eq -- '- Egress|egress:'; then echo 'Egress restricted without networkPolicy.egress.enabled' >&2; exit 1; fi
helm template gateway "$chart" --namespace m7gtw --set networkPolicy.enabled=true --set networkPolicy.egress.enabled=true --set collector.enabled=true \
  --set-json 'networkPolicy.egress.extraRules=[{"to":[{"ipBlock":{"cidr":"0.0.0.0/0"}}],"ports":[{"port":443,"protocol":"TCP"}]}]' \
  --show-only templates/networkpolicy.yaml >"$custom_render"
for want in '{port: 53, protocol: UDP}' 'app.kubernetes.io/name: gateway-postgresql' '{port: 5432, protocol: TCP}' '{port: 4318, protocol: TCP}' 'cidr: 0.0.0.0/0'; do
  grep -Fq -- "$want" "$custom_render" || { echo "Egress policy lacks $want" >&2; exit 1; }
done
# shellcheck disable=SC2086
helm template gateway "$chart" --namespace m7gtw $external_db --set networkPolicy.enabled=true --set networkPolicy.egress.enabled=true \
  --set collector.enabled=false --show-only templates/networkpolicy.yaml >"$custom_render"
if grep -Eq 'postgresql|4318' "$custom_render"; then echo 'NetworkPolicy names a component the release does not run' >&2; exit 1; fi
# The migration Job runs with the same identity, registry, metadata and extras;
# a chart-created ServiceAccount is copied as a hook, since hooks run before it exists.
# shellcheck disable=SC2086
helm template gateway "$chart" --namespace m7gtw -f "$extras" $external_db --set migrations.job.enabled=true \
  --show-only templates/migrations.yaml >"$custom_render"
hook_account=$(section ServiceAccount)
printf '%s\n' "$hook_account" | grep -Fq 'name: gateway-gateway-migrate' || { echo 'Migration Job has no hook ServiceAccount' >&2; exit 1; }
printf '%s\n' "$hook_account" | grep -Fq 'helm.sh/hook: pre-install,pre-upgrade' || { echo 'Migration ServiceAccount is not a hook' >&2; exit 1; }
printf '%s\n' "$hook_account" | grep -Fq 'eks.amazonaws.com/role-arn' || { echo 'Migration ServiceAccount lost the identity annotation' >&2; exit 1; }
job=$(section Job)
for want in 'serviceAccountName: "gateway-gateway-migrate"' 'automountServiceAccountToken: false' '- name: registry-login' \
  'azure.workload.identity/use: "true"' 'example.test/owner: platform' '- name: EXTRA_FLAG' '- configMapRef:' '- mountPath: /var/scratch' '- emptyDir: {}'; do
  printf '%s\n' "$job" | grep -Fq -- "$want" || { echo "Migration Job lacks $want" >&2; exit 1; }
done
# shellcheck disable=SC2086
helm template gateway "$chart" --namespace m7gtw $external_db --set migrations.job.enabled=true \
  --set serviceAccount.name=workload-identity >"$custom_render"
if grep -Fq 'kind: ServiceAccount' "$custom_render"; then echo 'An existing ServiceAccount was rendered' >&2; exit 1; fi
[ "$(grep -c 'serviceAccountName: "workload-identity"' "$custom_render")" -eq 2 ] || { echo 'Existing ServiceAccount not used by both the Deployment and the Job' >&2; exit 1; }
# Each refusal names its cause; schema refusals only need to fail.
fails 'extraEnv GATEWAY_CONFIG is already set by the chart' --set 'extraEnv[0].name=GATEWAY_CONFIG' --set 'extraEnv[0].value=x'
fails 'extraEnv PGPASSWORD is already set by the chart' $external_db --set 'extraEnv[0].name=PGPASSWORD' --set 'extraEnv[0].value=x'
fails 'extraEnv OTEL_EXPORTER_OTLP_LOGS_ENDPOINT is already set by the chart' --set collector.enabled=true --set 'extraEnv[0].name=OTEL_EXPORTER_OTLP_LOGS_ENDPOINT' --set 'extraEnv[0].value=x'
fails 'extraEnv A is listed twice' --set 'extraEnv[0].name=A' --set 'extraEnv[1].name=A'
fails 'extraVolumes config is a volume name the chart uses' --set 'extraVolumes[0].name=config' --set-json 'extraVolumes[0].emptyDir={}'
fails 'extraVolumeMounts data names no volume in extraVolumes' --set 'extraVolumeMounts[0].name=data' --set 'extraVolumeMounts[0].mountPath=/data'
fails 'extraVolumeMounts mountPath /etc/gateway/extra is inside /etc/gateway' --set 'extraVolumes[0].name=data' --set-json 'extraVolumes[0].emptyDir={}' \
  --set 'extraVolumeMounts[0].name=data' --set 'extraVolumeMounts[0].mountPath=/etc/gateway/extra'
fails 'extraVolumeMounts mountPath /etc would hide /etc/gateway' --set 'extraVolumes[0].name=data' --set-json 'extraVolumes[0].emptyDir={}' \
  --set 'extraVolumeMounts[0].name=data' --set 'extraVolumeMounts[0].mountPath=/etc'
fails 'extraVolumeMounts mountPath /data is listed twice' --set 'extraVolumes[0].name=data' --set-json 'extraVolumes[0].emptyDir={}' \
  --set 'extraVolumeMounts[0].name=data' --set 'extraVolumeMounts[0].mountPath=/data' --set 'extraVolumeMounts[1].name=data' --set 'extraVolumeMounts[1].mountPath=/data'
fails 'serviceMonitor.scrapeTimeout must not exceed serviceMonitor.interval' --set serviceMonitor.enabled=true --set serviceMonitor.interval=10s --set serviceMonitor.scrapeTimeout=1m
fails 'serviceMonitor.tlsConfig needs serviceMonitor.scheme: https' --set serviceMonitor.enabled=true --set serviceMonitor.tlsConfig.serverName=gateway.example.test
for bad in 'podLabels.app\.kubernetes\.io/name=other' 'podLabels.pod-template-hash=x' 'podAnnotations.checksum/config=x' 'serviceMonitor.labels.app\.kubernetes\.io/instance=x' \
  'serviceAccount.name=Bad_Name' 'serviceAccount.automountServiceAccountToken=maybe' 'imagePullSecrets[0].name=Bad_Name' 'serviceMonitor.interval=30x' 'serviceMonitor.scrapeTimeout=500ms' 'serviceMonitor.scheme=ftp' \
  'networkPolicy.typo=1' 'networkPolicy.egress.enabled=yes'; do
  if helm template gateway "$chart" --set "$bad" >/dev/null 2>&1; then
    echo "Invalid value accepted: $bad" >&2
    exit 1
  fi
done
if helm template gateway "$chart" --set-json 'extraVolumeMounts=[{"name":"a","mountPath":"relative"}]' >/dev/null 2>&1; then
  echo 'Relative extraVolumeMounts mountPath accepted' >&2
  exit 1
fi
# Shutdown grace: the default must cover drain + shutdown + the cleanup
# allowance, which cmd/gateway's TestCleanupWindowsFitChartAllowance ties to
# the binary's cleanup windows; the guard must refuse one second less. The
# drain is the omitted default inside a Pod, 10s (config.KubernetesDrainDelay).
allowance=$(sed -n 's/.*define "gateway.lifecycleCleanupAllowance" -}}\([0-9][0-9]*\){{- end.*/\1/p' "$chart/templates/_helpers.tpl")
[ -n "$allowance" ] || { echo 'Chart cleanup allowance missing' >&2; exit 1; }
minimum=$((10 + 130 + allowance))
grace=$(awk '/terminationGracePeriodSeconds:/ {print $2; exit}' "$default_render")
[ "$grace" -ge "$minimum" ] || { echo "Default grace ${grace}s is below ${minimum}s" >&2; exit 1; }
base_grace=$(awk '/terminationGracePeriodSeconds:/ {print $2; exit}' deploy/base/gateway.yaml)
[ "$base_grace" = "$grace" ] || { echo "Base grace ${base_grace}s differs from the chart's ${grace}s" >&2; exit 1; }
grep -Fq "GATEWAY_STOP_GRACE_PERIOD:-${grace}s" deploy/docker/compose.yaml || { echo 'Compose stop grace differs from the chart' >&2; exit 1; }
helm template gateway "$chart" --set "gateway.lifecycle.terminationGracePeriodSeconds=$minimum" >/dev/null || { echo 'Minimum grace refused' >&2; exit 1; }
if helm template gateway "$chart" --set "gateway.lifecycle.terminationGracePeriodSeconds=$((minimum - 1))" >/dev/null 2>&1; then
  echo 'Grace below the cleanup allowance accepted' >&2
  exit 1
fi
# Startup probe: nothing listens until the boot's database work is done, up to
# 2 x startup_timeout + migration_timeout of the gateway YAML (cmd/gateway/main.go).
# The probe must outlast that plus the chart's allowance, follow the YAML when
# it changes, keep the values' floor, and leave an operator ConfigMap's at the
# value set. probe_budget <render>: periodSeconds x failureThreshold.
probe_budget() { awk '/startupProbe:/{p=1} p&&/periodSeconds:/{period=$2} p&&/failureThreshold:/{print period*$2; exit}' "$1"; }
probe_allowance=$(sed -n 's/.*define "gateway.startupProbeAllowance" -}}\([0-9][0-9]*\){{- end.*/\1/p' "$chart/templates/_helpers.tpl")
[ -n "$probe_allowance" ] || { echo 'Chart startup probe allowance missing' >&2; exit 1; }
probe_config=$(mktemp)
probe_case() { # probe_case <label> <startup seconds> <migration seconds> <helm arguments...>
  label=$1 want=$((2 * $2 + $3 + probe_allowance))
  shift 3
  helm template gateway "$chart" --namespace m7gtw "$@" >"$custom_render"
  got=$(probe_budget "$custom_render")
  [ "${got:-0}" -ge "$want" ] && [ "$got" -lt "$((want + 2))" ] || { rm -f "$probe_config"; echo "startupProbe allows ${got}s, the boot needs ${want}s ($label)" >&2; exit 1; }
}
grep -Fq '    startup_timeout: 60s ' "$chart/files/gateway.yaml" && grep -Fq '    migration_timeout: 1m' "$chart/files/gateway.yaml" || { echo 'The bundled YAML changed its boot budget: update this test' >&2; exit 1; }
probe_case 'bundled YAML' 60 60
# The Kustomize base mounts the same YAML: its fixed probe matches the chart's.
base_probe=$(probe_budget deploy/base/gateway.yaml)
[ "$base_probe" = "$(probe_budget "$custom_render")" ] || { rm -f "$probe_config"; echo "Base startupProbe allows ${base_probe}s, the chart's $(probe_budget "$custom_render")s" >&2; exit 1; }
sed -e 's/^    startup_timeout: 60s /    startup_timeout: 5m /' -e 's/^    migration_timeout: 1m /    migration_timeout: 10m /' "$chart/files/gateway.yaml" >"$probe_config"
probe_case 'raised timeouts' 300 600 --set-file gateway.config="$probe_config"
sed -e 's/^    startup_timeout: 60s /    startup_timeout: 1m30s /' -e 's/^    migration_timeout: 1m /    migration_timeout: 1500ms /' "$chart/files/gateway.yaml" >"$probe_config"
probe_case 'compound and fractional durations' 90 2 --set-file gateway.config="$probe_config"
sed -e '/^    startup_timeout: /d' -e '/^    migration_timeout: /d' "$chart/files/gateway.yaml" >"$probe_config"
probe_case 'binary defaults' 10 60 --set-file gateway.config="$probe_config"
helm template gateway "$chart" --namespace m7gtw --set gateway.startupProbe.failureThreshold=300 >"$custom_render"
[ "$(probe_budget "$custom_render")" = 600 ] || { rm -f "$probe_config"; echo 'A failureThreshold above the derived one was lowered' >&2; exit 1; }
helm template gateway "$chart" --namespace m7gtw --set gateway.existingConfigMap=operator-config >"$custom_render"
[ "$(probe_budget "$custom_render")" = 60 ] || { rm -f "$probe_config"; echo 'An operator ConfigMap changed the startupProbe the values set' >&2; exit 1; }
sed 's/^    startup_timeout: 60s /    startup_timeout: soon /' "$chart/files/gateway.yaml" >"$probe_config"
fails 'storage.database.startup_timeout must be a duration' --set-file gateway.config="$probe_config"
rm -f "$probe_config"
# The security gate scans the chart with every optional template on, through
# the two profiles of deploy/helm/security-scan (the chart refuses some
# combinations in one file). Both must keep rendering, and together they must
# render every template: a new optional template needs its switch there.
# The image verification policy is opt-in, pinned to the release
# workflow on main, and only for a registry image. NOTES.txt prints
# the verification commands for a published image with that identity.
fails 'imageVerification.policy kyverno verifies a published release image' --set imageVerification.policy=kyverno
fails 'imageVerification' --set imageVerification.policy=sigstore
fails 'imageVerification' --set imageVerification.failureAction=Warn
fails 'imageVerification' --set imageVerification.releaseWorkflow=https://github.com/m7gtw/gateway
published='--set image.repository=ghcr.io/m7gtw/gateway --set image.digest=sha256:0000000000000000000000000000000000000000000000000000000000000001'
# shellcheck disable=SC2086 # $published is several flags
helm template gateway "$chart" --namespace m7gtw $published --set imageVerification.policy=kyverno >"$custom_render"
for want in 'kind: ClusterPolicy' 'name: m7gtw-gateway-gateway-verify-image' 'namespaces: ["m7gtw"]' \
  '- "ghcr.io/m7gtw/gateway:*"' '- "ghcr.io/m7gtw/gateway@*"' 'type: SigstoreBundle' 'failureAction: Enforce' \
  'mutateDigest: true' '- type: https://slsa.dev/provenance/v1' \
  "subjectRegExp: '^https://github\.com/m7gtw/gateway/\.github/workflows/deliver\.yml@refs/heads/main\$'"; do
  grep -Fq -- "$want" "$custom_render" || { echo "Kyverno image policy lacks $want" >&2; exit 1; }
done
if helm template gateway "$chart" --namespace m7gtw $published | grep -Fq 'kind: ClusterPolicy'; then
  echo 'The image policy renders without imageVerification.policy' >&2; exit 1
fi
notes() { helm install gateway "$chart" --namespace m7gtw --dry-run=client "$@" | sed -n '/^NOTES:/,$p'; }
notes >"$custom_render"
grep -Fq 'This image is not a published release image' "$custom_render" || { echo 'NOTES.txt: no local-image note' >&2; exit 1; }
if grep -Fq 'cosign verify' "$custom_render"; then echo 'NOTES.txt prints cosign for a local image' >&2; exit 1; fi
notes --set image.repository=ghcr.io/m7gtw/gateway --set image.tag=v0.1.10 >"$custom_render"
for want in 'WARNING: the image is deployed by tag' \
  "--certificate-identity 'https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main'" \
  '--certificate-oidc-issuer https://token.actions.githubusercontent.com' '-a org.opencontainers.image.version=0.1.10' \
  'ghcr.io/m7gtw/gateway:v0.1.10' 'cosign verify-attestation --type cyclonedx' '--repo m7gtw/gateway' \
  "--signer-workflow 'm7gtw/gateway/.github/workflows/deliver.yml'" '--source-ref refs/heads/main' \
  '--deny-self-hosted-runners'; do
  grep -Fq -- "$want" "$custom_render" || { echo "NOTES.txt lacks $want" >&2; exit 1; }
done
# shellcheck disable=SC2086
notes $published --set imageVerification.policy=kyverno >"$custom_render"
if grep -Fq 'WARNING' "$custom_render"; then echo 'NOTES.txt warns about a digest deployment' >&2; exit 1; fi
for want in "refs/heads/main'" 'ghcr.io/m7gtw/gateway@sha256:' 'The Kyverno ClusterPolicy' \
  "is the chart's appVersion" 'the migration Job of a first install'; do
  grep -Fq -- "$want" "$custom_render" || { echo "NOTES.txt (by digest) lacks $want" >&2; exit 1; }
done

profiles_render=$(mktemp -d)
for profile in bundled external; do
  helm template gateway "$chart" --namespace m7gtw -f "deploy/helm/security-scan/$profile.yaml" \
    --output-dir "$profiles_render/$profile" >/dev/null || { rm -rf "$profiles_render"; echo "Security-scan profile $profile does not render" >&2; exit 1; }
done
for template in "$chart"/templates/*.yaml; do
  name=$(basename "$template")
  case "$name" in _*) continue ;; esac
  if [ ! -f "$profiles_render/bundled/gateway/templates/$name" ] && [ ! -f "$profiles_render/external/gateway/templates/$name" ]; then
    rm -rf "$profiles_render"
    echo "No security-scan profile renders templates/$name: turn it on in deploy/helm/security-scan" >&2
    exit 1
  fi
done
rm -rf "$profiles_render"
echo 'Helm chart verified'
