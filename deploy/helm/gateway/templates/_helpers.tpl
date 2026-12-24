{{- define "gateway.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "gateway.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name (include "gateway.name" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{/* The bundled PostgreSQL has its own name label: the gateway's selectors (Deployment, Service, PDB,
HPA, topology spread) match name+instance, and must never pick this pod. */}}
{{- define "gateway.postgresName" -}}
{{- printf "%s-postgresql" (include "gateway.name" . | trunc 52 | trimSuffix "-") -}}
{{- end -}}

{{- define "gateway.clickhouseName" -}}
{{- printf "%s-clickhouse" (include "gateway.name" . | trunc 52 | trimSuffix "-") -}}
{{- end -}}

{{- define "gateway.clickhouseLabels" -}}
app.kubernetes.io/name: {{ include "gateway.clickhouseName" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: clickhouse
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "gateway.postgresLabels" -}}
app.kubernetes.io/name: {{ include "gateway.postgresName" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: postgresql
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/* The migration Job has its own name label too: a finished Job Pod
that the gateway's selectors matched would make the PDB fail ("jobs.batch does
not implement the scale subresource") and block every node drain, and the
Service would count it. */}}
{{- define "gateway.migrationsName" -}}
{{- printf "%s-migrations" (include "gateway.name" . | trunc 52 | trimSuffix "-") -}}
{{- end -}}

{{- define "gateway.migrationsLabels" -}}
app.kubernetes.io/name: {{ include "gateway.migrationsName" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: migrations
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "gateway.labels" -}}
app.kubernetes.io/name: {{ include "gateway.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/* The gateway image the chart deploys: by digest when image.digest is set,
otherwise by tag (image.tag, or the chart's appVersion). The Deployment, the
migration Job, NOTES.txt and admission policy share it. */}}
{{- define "gateway.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end -}}
{{- end -}}

{{/* The version a release image was signed with (its
org.opencontainers.image.version annotation): image.tag when it names one,
otherwise the chart's appVersion, which a release sets to its version. */}}
{{- define "gateway.imageVersion" -}}
{{- $tag := .Values.image.tag | default "" -}}
{{- if regexMatch "^v[0-9]+[.][0-9]+[.][0-9]+(-rc[.][1-9][0-9]*)?$" $tag -}}
{{- trimPrefix "v" $tag -}}
{{- else if and $tag (ne $tag "local") -}}
{{- $tag -}}
{{- else -}}
{{- .Chart.AppVersion -}}
{{- end -}}
{{- end -}}

{{/* The signer workflow path for gh attestation verify --signer-workflow. */}}
{{- define "gateway.releaseSignerWorkflow" -}}
{{- trimPrefix "https://github.com/" .Values.imageVerification.releaseWorkflow -}}
{{- end -}}

{{/* The source ref shared by cosign, GitHub provenance and Kyverno. */}}
{{- define "gateway.releaseSourceRef" -}}
refs/heads/main
{{- end -}}

{{- define "gateway.releaseIdentity" -}}
{{- printf "%s@%s" .Values.imageVerification.releaseWorkflow (include "gateway.releaseSourceRef" .) -}}
{{- end -}}

{{/* OWNER/REPO of the signer workflow, for gh attestation verify --repo. */}}
{{- define "gateway.releaseRepository" -}}
{{- $parts := include "gateway.releaseSignerWorkflow" . | splitList "/" -}}
{{- printf "%s/%s" (index $parts 0) (index $parts 1) -}}
{{- end -}}

{{/* The ClusterPolicy is cluster-scoped, so its name carries the
namespace: two releases in different namespaces never collide. */}}
{{- define "gateway.verifyPolicyName" -}}
{{- printf "%s-%s-verify-image" .Release.Namespace (include "gateway.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* The ServiceAccount the gateway Pods run as. Empty keeps the
namespace's default account, as before the option existed. */}}
{{- define "gateway.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- .Values.serviceAccount.name | default (include "gateway.fullname" .) -}}
{{- else -}}
{{- .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{/* Pod identity and registry fields of a Pod spec, without a leading or
trailing newline; empty when nothing is set. .root is the chart context and
.account the ServiceAccount name (empty: the namespace default). */}}
{{- define "gateway.podIdentity" -}}
{{- $lines := list -}}
{{- if .account -}}{{- $lines = append $lines (printf "serviceAccountName: %s" (.account | quote)) -}}{{- end -}}
{{- if ne .root.Values.serviceAccount.automountServiceAccountToken nil -}}
{{- $lines = append $lines (printf "automountServiceAccountToken: %t" .root.Values.serviceAccount.automountServiceAccountToken) -}}
{{- end -}}
{{- with .root.Values.imagePullSecrets -}}
{{- $lines = append $lines (printf "imagePullSecrets:\n%s" (toYaml . | indent 2)) -}}
{{- end -}}
{{- join "\n" $lines -}}
{{- end -}}

{{/* Only imagePullSecrets, for the chart's PostgreSQL and Collector: they
need the registry, not the gateway's cloud identity. */}}
{{- define "gateway.imagePullSecrets" -}}
{{- with .Values.imagePullSecrets -}}
imagePullSecrets:
{{ toYaml . | indent 2 }}
{{- end -}}
{{- end -}}

{{/* The extra container settings are appended after the chart's own,
so a duplicate would silently depend on Kubernetes' last-one-wins rule (env)
or fail only at apply time (volumes, mounts). Refuse each case at render, with
the name, for every value the chart renders on the gateway container. */}}
{{- define "gateway.validateExtras" -}}
{{- $reserved := list "GATEWAY_CONFIG" -}}
{{- if .Values.database.external.enabled -}}
{{- $reserved = concat $reserved (list (include "gateway.databaseURLEnv" .) "PGUSER" "PGPASSWORD") -}}
{{- end -}}
{{- if .Values.migrations.job.enabled -}}{{- $reserved = append $reserved "GATEWAY_DATABASE_AUTO_MIGRATE" -}}{{- end -}}
{{- if ne .Values.gateway.httpReadTimeoutSeconds nil -}}{{- $reserved = append $reserved "GATEWAY_HTTP_READ_TIMEOUT" -}}{{- end -}}
{{- if ne .Values.gateway.lifecycle.drainDelaySeconds nil -}}{{- $reserved = append $reserved "GATEWAY_DRAIN_DELAY" -}}{{- end -}}
{{- if ne .Values.gateway.lifecycle.shutdownTimeoutSeconds nil -}}{{- $reserved = append $reserved "GATEWAY_SHUTDOWN_TIMEOUT" -}}{{- end -}}
{{- if or .Values.gateway.otlpLogsEndpoint .Values.collector.enabled -}}{{- $reserved = append $reserved "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT" -}}{{- end -}}
{{- if or .Values.gateway.otlpTracesEndpoint .Values.collector.enabled -}}{{- $reserved = append $reserved "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT" -}}{{- end -}}
{{- if or .Values.gateway.otlpMetricsEndpoint .Values.collector.enabled -}}{{- $reserved = append $reserved "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT" -}}{{- end -}}
{{- $seen := list -}}
{{- range .Values.extraEnv -}}
{{- if eq .name "GATEWAY_POSTGRES_AUTO_MIGRATE" -}}{{- fail "extraEnv GATEWAY_POSTGRES_AUTO_MIGRATE was renamed to GATEWAY_DATABASE_AUTO_MIGRATE: the gateway refuses to start with the old name" -}}{{- end -}}
{{- if has .name $reserved -}}{{- fail (printf "extraEnv %s is already set by the chart: use the chart value for it" .name) -}}{{- end -}}
{{- if has .name $seen -}}{{- fail (printf "extraEnv %s is listed twice" .name) -}}{{- end -}}
{{- $seen = append $seen .name -}}
{{- end -}}
{{- $volumes := list -}}
{{- range .Values.extraVolumes -}}
{{- if has .name (list "config" "infrastructure-trust") -}}{{- fail (printf "extraVolumes %s is a volume name the chart uses" .name) -}}{{- end -}}
{{- if has .name $volumes -}}{{- fail (printf "extraVolumes %s is listed twice" .name) -}}{{- end -}}
{{- $volumes = append $volumes .name -}}
{{- end -}}
{{- /* Inside a chart mount (read-only) a nested mount point cannot be
created, and a mount above one (/etc, /var/run) would hide the image's own
files there, the CA bundle in /etc/ssl included, and break provider TLS.
Nested extra mounts among themselves are fine, exact repeats are not. The
schema refuses a trailing slash, so paths compare as written. */ -}}
{{- $chartPaths := list "/etc/gateway" "/var/run/gateway/trust" -}}
{{- $paths := list -}}
{{- range .Values.extraVolumeMounts -}}
{{- if not (has .name $volumes) -}}{{- fail (printf "extraVolumeMounts %s names no volume in extraVolumes" .name) -}}{{- end -}}
{{- $path := .mountPath -}}
{{- range $taken := $chartPaths -}}
{{- if or (eq $path $taken) (hasPrefix (printf "%s/" $taken) $path) -}}{{- fail (printf "extraVolumeMounts mountPath %s is inside %s, which the chart mounts" $path $taken) -}}{{- end -}}
{{- if hasPrefix (printf "%s/" $path) $taken -}}{{- fail (printf "extraVolumeMounts mountPath %s would hide %s, which the chart mounts, and the image files around it" $path $taken) -}}{{- end -}}
{{- end -}}
{{- if has $path $paths -}}{{- fail (printf "extraVolumeMounts mountPath %s is listed twice" $path) -}}{{- end -}}
{{- $paths = append $paths $path -}}
{{- end -}}
{{- end -}}

{{/*
Validate a Go duration without exposing ParseDuration errors. dateModify uses
Go's parser but returns its input time on error. A 1ns prefix distinguishes
invalid input from valid zero/sub-nanosecond durations; remove it before bounds.
The anchor is fixed UTC, so rendering never depends on the clock or timezone.
*/}}
{{- define "gateway.lifecycleDuration" -}}
{{- $error := printf "%s must be a duration between %ds and %ds" .key (int .min) (int .max) -}}
{{- if not (kindIs "string" .value) -}}{{- fail $error -}}{{- end -}}
{{- $raw := .value -}}
{{- $unsigned := $raw -}}
{{- $negative := false -}}
{{- if hasPrefix "+" $unsigned -}}
  {{- $unsigned = trimPrefix "+" $unsigned -}}
{{- else if hasPrefix "-" $unsigned -}}
  {{- $negative = true -}}
  {{- $unsigned = trimPrefix "-" $unsigned -}}
{{- end -}}
{{- if eq $unsigned "" -}}{{- fail $error -}}{{- end -}}
{{- if eq $unsigned "0" -}}{{- $unsigned = "0s" -}}{{- end -}}
{{- $epoch := mustToDate "2006-01-02T15:04:05Z07:00" "1970-01-01T00:00:00Z" -}}
{{- $shifted := dateModify (printf "1ns%s" $unsigned) $epoch -}}
{{- $stamp := "2006-01-02T15:04:05.000000000Z07:00" -}}
{{- $zero := dateInZone $stamp $epoch "UTC" -}}
{{- if eq (dateInZone $stamp $shifted "UTC") $zero -}}{{- fail $error -}}{{- end -}}
{{- $absolute := dateModify "-1ns" $shifted -}}
{{- $seconds := int64 (unixEpoch $absolute) -}}
{{- $fraction := dateInZone ".000000000" $absolute "UTC" -}}
{{- if or (and $negative (ne (dateInZone $stamp $absolute "UTC") $zero)) (lt $seconds (int64 .min)) (gt $seconds (int64 .max)) (and (eq $seconds (int64 .max)) (ne $fraction ".000000000")) -}}
  {{- fail $error -}}
{{- end -}}
{{- $raw -}}
{{- end -}}

{{/* Seconds the binary can spend in bounded cleanup after drain_delay plus
shutdown_timeout: 33s of known sequential windows (cmd/gateway/shutdown_cleanup.go,
whose test reads this value) plus 7s for scheduling and process exit. */}}
{{- define "gateway.lifecycleCleanupAllowance" -}}40{{- end -}}

{{/* Resolve only available inputs; an external ConfigMap is never guessed. */}}
{{- define "gateway.lifecycleGraceMinimum" -}}
{{- $external := ne .Values.gateway.existingConfigMap "" -}}
{{- $drain := "0s" -}}
{{- $shutdown := "1s" -}}
{{- if not $external -}}
  {{- $behavior := fromYaml (.Values.gateway.config | default (.Files.Get "files/gateway.yaml")) -}}
  {{- if hasKey $behavior "Error" -}}{{- fail "gateway.config must be valid YAML" -}}{{- end -}}
  {{- $lifecycle := dict -}}
  {{- if and (hasKey $behavior "lifecycle") (ne $behavior.lifecycle nil) -}}
    {{- if not (kindIs "map" $behavior.lifecycle) -}}{{- fail "lifecycle must be a mapping" -}}{{- end -}}
    {{- $lifecycle = $behavior.lifecycle -}}
  {{- end -}}
  {{/* An omitted drain_delay is 10s in a Pod (config.KubernetesDrainDelay), not the 2s outside one. */}}
  {{- $drain = "10s" -}}
  {{- $shutdown = "130s" -}}
  {{- if and (hasKey $lifecycle "drain_delay") (ne $lifecycle.drain_delay nil) (ne (toString $lifecycle.drain_delay) "") -}}{{- $drain = $lifecycle.drain_delay -}}{{- end -}}
  {{- if and (hasKey $lifecycle "shutdown_timeout") (ne $lifecycle.shutdown_timeout nil) (ne (toString $lifecycle.shutdown_timeout) "") -}}{{- $shutdown = $lifecycle.shutdown_timeout -}}{{- end -}}
  {{/* Validate latent YAML even when an explicit environment override wins. */}}
  {{- $_ := include "gateway.lifecycleDuration" (dict "key" "lifecycle.drain_delay" "value" $drain "min" 0 "max" 30) -}}
  {{- $_ := include "gateway.lifecycleDuration" (dict "key" "lifecycle.shutdown_timeout" "value" $shutdown "min" 1 "max" 300) -}}
{{- end -}}
{{- if ne .Values.gateway.lifecycle.drainDelaySeconds nil -}}{{- $drain = printf "%ds" (int .Values.gateway.lifecycle.drainDelaySeconds) -}}{{- end -}}
{{- if ne .Values.gateway.lifecycle.shutdownTimeoutSeconds nil -}}{{- $shutdown = printf "%ds" (int .Values.gateway.lifecycle.shutdownTimeoutSeconds) -}}{{- end -}}
{{- $epoch := mustToDate "2006-01-02T15:04:05Z07:00" "1970-01-01T00:00:00Z" -}}
{{- $end := dateModify $shutdown (dateModify $drain $epoch) -}}
{{- $seconds := int64 (unixEpoch $end) -}}
{{- if ne (dateInZone ".000000000" $end "UTC") ".000000000" -}}{{- $seconds = add $seconds 1 -}}{{- end -}}
{{- add $seconds (int (include "gateway.lifecycleCleanupAllowance" .)) -}}
{{- end -}}

{{/* Seconds a Pod may take, beyond its database budget, before anything
listens: the process's own start (configuration decode and checks, the
console bundle's validation) and the first probes. */}}
{{- define "gateway.startupProbeAllowance" -}}30{{- end -}}

{{/* The startupProbe's failureThreshold. Nothing listens until the boot's
database work is done (cmd/gateway/main.go): opening the database and the
schema step share startup_timeout + migration_timeout, and the steps after it
(declared-configuration sync, the first configuration read) share another
startup_timeout, retrying a slow or lost database meanwhile. A probe shorter
than 2 x startup_timeout + migration_timeout restarts a replica the boot would
still have brought up. The threshold covers that plus the allowance, rounded
up to whole periods; gateway.startupProbe.failureThreshold is the floor. An
operator ConfigMap is never read: its threshold is the value as set. Omitted
keys are the binary's defaults (10s, 1m). */}}
{{- define "gateway.startupProbeFailureThreshold" -}}
{{- $probe := .Values.gateway.startupProbe -}}
{{- $threshold := int64 $probe.failureThreshold -}}
{{- if not .Values.gateway.existingConfigMap -}}
  {{- $behavior := fromYaml (.Values.gateway.config | default (.Files.Get "files/gateway.yaml")) -}}
  {{- if hasKey $behavior "Error" -}}{{- fail "gateway.config must be valid YAML" -}}{{- end -}}
  {{- $database := dict -}}
  {{- if and (kindIs "map" $behavior.storage) (kindIs "map" $behavior.storage.database) -}}{{- $database = $behavior.storage.database -}}{{- end -}}
  {{- $startup := "10s" -}}
  {{- $migration := "1m" -}}
  {{- if and (hasKey $database "startup_timeout") (ne (toString $database.startup_timeout) "") (ne $database.startup_timeout nil) -}}{{- $startup = $database.startup_timeout -}}{{- end -}}
  {{- if and (hasKey $database "migration_timeout") (ne (toString $database.migration_timeout) "") (ne $database.migration_timeout nil) -}}{{- $migration = $database.migration_timeout -}}{{- end -}}
  {{- $_ := include "gateway.lifecycleDuration" (dict "key" "storage.database.startup_timeout" "value" $startup "min" 0 "max" 86400) -}}
  {{- $_ := include "gateway.lifecycleDuration" (dict "key" "storage.database.migration_timeout" "value" $migration "min" 0 "max" 86400) -}}
  {{- $epoch := mustToDate "2006-01-02T15:04:05Z07:00" "1970-01-01T00:00:00Z" -}}
  {{- $end := dateModify $startup (dateModify $migration (dateModify $startup $epoch)) -}}
  {{- $seconds := int64 (unixEpoch $end) -}}
  {{- if ne (dateInZone ".000000000" $end "UTC") ".000000000" -}}{{- $seconds = add $seconds 1 -}}{{- end -}}
  {{- $seconds = add $seconds (int (include "gateway.startupProbeAllowance" .)) -}}
  {{- $period := int64 $probe.periodSeconds -}}
  {{- $derived := div (add $seconds (sub $period 1)) $period -}}
  {{- if gt $derived $threshold -}}{{- $threshold = $derived -}}{{- end -}}
{{- end -}}
{{- $threshold -}}
{{- end -}}

{{/* The variable the gateway reads its database URL from (storage.database_url_env).
An external ConfigMap is never read, so it keeps the documented default name. */}}
{{- define "gateway.databaseURLEnv" -}}
{{- $env := "GATEWAY_DATABASE_URL" -}}
{{- if not .Values.gateway.existingConfigMap -}}
  {{- $behavior := fromYaml (.Values.gateway.config | default (.Files.Get "files/gateway.yaml")) -}}
  {{- if and (kindIs "map" $behavior.storage) $behavior.storage.database_url_env -}}{{- $env = $behavior.storage.database_url_env -}}{{- end -}}
{{- end -}}
{{- $env -}}
{{- end -}}

{{/* The external-database variables (database.external), shared by the
Deployment and the migration Job so both reach the same database the same way.
The URL carries no credentials. The PostgreSQL driver reads PGUSER and
PGPASSWORD raw, so any character works without URL escaping and the password
stays out of the rendered manifest. An explicit env entry also takes
precedence over the same name in envFrom. Empty without database.external. */}}
{{- define "gateway.databaseEnv" -}}
{{- $database := .Values.database.external -}}
{{- if $database.enabled -}}
- {name: {{ include "gateway.databaseURLEnv" . }}, value: {{ printf "postgres://%s:%d/%s?sslmode=%s" $database.host (int $database.port) $database.name $database.sslmode | quote }}}
- name: PGUSER
  valueFrom:
    secretKeyRef: {name: {{ $database.existingSecret | quote }}, key: {{ $database.usernameKey | quote }}}
- name: PGPASSWORD
  valueFrom:
    secretKeyRef: {name: {{ $database.existingSecret | quote }}, key: {{ $database.passwordKey | quote }}}
{{- end -}}
{{- end -}}

{{/* gateway.adminToken.generate: the Secret the chart writes the console
administrator's token into, and the variable that carries its SHA-256 to the
gateway: gateway.adminToken.sha256Env, else admin.token_sha256_env of the
chart's YAML. An external ConfigMap is never read, so with one the variable
must be named: guessing the default would hand the gateway a hash it does not
read, and NOTES.txt a token that never signs in. */}}
{{- define "gateway.adminTokenSecret" -}}
{{- printf "%s-admin-token" (include "gateway.fullname" . | trunc 51 | trimSuffix "-") -}}
{{- end -}}

{{- define "gateway.adminTokenSHA256Env" -}}
{{- $env := .Values.gateway.adminToken.sha256Env -}}
{{- if not $env -}}
  {{- if .Values.gateway.existingConfigMap -}}
    {{- fail "gateway.adminToken.generate with gateway.existingConfigMap needs gateway.adminToken.sha256Env: the admin.token_sha256_env your ConfigMap names (GATEWAY_UI_ADMIN_SHA256 in the shipped YAML)" -}}
  {{- end -}}
  {{- $env = "GATEWAY_UI_ADMIN_SHA256" -}}
  {{- $behavior := fromYaml (.Values.gateway.config | default (.Files.Get "files/gateway.yaml")) -}}
  {{- if and (kindIs "map" $behavior.admin) $behavior.admin.token_sha256_env -}}{{- $env = $behavior.admin.token_sha256_env -}}{{- end -}}
{{- end -}}
{{- $env -}}
{{- end -}}

{{/* The token itself, made once per render: the Secret and the Deployment's
checksum must agree, and every template of a chart renders with the same
Values map, so the first caller keeps it there for the others. An upgrade
reads the Secret already in the cluster (lookup), so the token stays; with
no cluster to ask (helm template, a client-side dry run) it is new. 32 random
bytes (crypto/rand), as 64 hex digits like gateway keygen. */}}
{{- define "gateway.adminToken" -}}
{{- $holder := .Values.gateway.adminToken -}}
{{- if not (hasKey $holder "rendered") -}}
  {{- $existing := lookup "v1" "Secret" .Release.Namespace (include "gateway.adminTokenSecret" .) -}}
  {{- $token := printf "gw_admin_%s" (randBytes 32 | sha256sum) -}}
  {{- if and $existing (kindIs "map" $existing.data) (index $existing.data "token") -}}
    {{- $token = index $existing.data "token" | b64dec -}}
  {{- end -}}
  {{- $_ := set $holder "rendered" $token -}}
{{- end -}}
{{- get $holder "rendered" -}}
{{- end -}}

{{- define "gateway.adminTokenEnv" -}}
{{- if .Values.gateway.adminToken.generate -}}
# The generated administrator token's SHA-256. An env entry takes precedence
# over the same name in envFrom, so it wins over gateway.existingSecret.
- name: {{ include "gateway.adminTokenSHA256Env" . }}
  valueFrom:
    secretKeyRef: {name: {{ include "gateway.adminTokenSecret" . }}, key: sha256}
{{- end -}}
{{- end -}}

{{/* Values renamed before 1.0 are refused, not aliased, with the new
name in the message: a values file with an old name would otherwise lose its
database settings silently. The schema lets the old key through only so this
message, not a generic schema error, is what the operator reads. */}}
{{- define "gateway.refuseRetiredValues" -}}
{{- if hasKey .Values "postgresql" -}}
{{- fail "postgresql was renamed to database.bundled: move enabled, image, pullPolicy, serviceName, storage, storageClassName, resources, nodeSelector, tolerations and affinity under database.bundled; the StatefulSet, Service and PVC keep their names, so no data moves" -}}
{{- end -}}
{{- if hasKey .Values "clickhouse" -}}
{{- fail "clickhouse was renamed to analyticsStore.bundled: move enabled, image, pullPolicy, serviceName, storage, storageClassName, resources, nodeSelector, tolerations and affinity under analyticsStore.bundled; the StatefulSet, Service and PVC keep their names, so no data moves" -}}
{{- end -}}
{{- include "gateway.refuseRetiredConfig" . -}}
{{- end -}}

{{/* The gateway YAML the chart renders (gateway.config or the shipped file)
is checked at render time, so `helm upgrade` with a YAML holding a retired name
fails here naming the new key, instead of rolling out Pods that refuse to
start. Also: the chart's engine values must match the engines that YAML
selects, and with the bundled analytics store its credential variables must
be the ones the chart now provides. An external ConfigMap is never read. */}}
{{- define "gateway.refuseRetiredConfig" -}}
{{- if not .Values.gateway.existingConfigMap -}}
{{- $behavior := fromYaml (.Values.gateway.config | default (.Files.Get "files/gateway.yaml")) -}}
{{- if hasKey $behavior "Error" -}}{{- fail "gateway.config must be valid YAML" -}}{{- end -}}
{{- $storage := dict -}}
{{- if kindIs "map" $behavior.storage -}}{{- $storage = $behavior.storage -}}{{- end -}}
{{- if hasKey $storage "postgres" -}}
{{- fail "gateway.config: configuration key storage.postgres was renamed to storage.database; rename it in the YAML (the keys inside keep their names)" -}}
{{- end -}}
{{- if hasKey $behavior "clickhouse" -}}
{{- fail "gateway.config: configuration key clickhouse was renamed to analytics_store; rename it in the YAML and add engine: clickhouse to it (the keys inside keep their names)" -}}
{{- end -}}
{{- if kindIs "map" $behavior.features -}}
{{- range $old, $new := dict "clickhouse_analytics" "analytics_store_usage" "clickhouse_request_logs" "analytics_store_request_logs" "prometheus_metrics" "metrics_endpoint" -}}
{{- if hasKey $behavior.features $old -}}{{- fail (printf "gateway.config: feature %s was renamed to %s; rename it in the features block" $old $new) -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- $databaseEngine := "postgres" -}}
{{- if and (kindIs "map" $storage.database) $storage.database.engine -}}{{- $databaseEngine = toString $storage.database.engine -}}{{- end -}}
{{- if ne $databaseEngine .Values.database.engine -}}
{{- fail (printf "database.engine %s does not match storage.database.engine %s in gateway.config: set both to the same engine" .Values.database.engine $databaseEngine) -}}
{{- end -}}
{{- $analytics := dict -}}
{{- if kindIs "map" $behavior.analytics_store -}}{{- $analytics = $behavior.analytics_store -}}{{- end -}}
{{- if and $analytics.engine (ne (toString $analytics.engine) .Values.analyticsStore.engine) -}}
{{- fail (printf "analyticsStore.engine %s does not match analytics_store.engine %s in gateway.config: set both to the same engine" .Values.analyticsStore.engine (toString $analytics.engine)) -}}
{{- end -}}
{{- if .Values.analyticsStore.bundled.enabled -}}
{{- range $key, $new := dict "username_env" "GATEWAY_ANALYTICS_STORE_USER" "password_env" "GATEWAY_ANALYTICS_STORE_PASSWORD" -}}
{{- $old := replace "ANALYTICS_STORE" "CLICKHOUSE" $new -}}
{{- if eq (toString (index $analytics $key)) $old -}}{{- fail (printf "gateway.config: analytics_store.%s %s was renamed to %s; the bundled analytics store provides only the new name" $key $old $new) -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
