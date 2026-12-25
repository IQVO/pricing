#!/usr/bin/env bash
# Chart render assertions for pricing: Postgres and Kafka are the only runtime,
# so the mandatory configuration has no silent default, no *_MODE is ever
# rendered, the consumer group id is a stable chart value, the pod is hardened
# and has room to shut down, and the env cmd/api reads is the env the chart
# renders.
# Run: bash charts/pricing/tests/render_test.sh   (needs helm)
set -euo pipefail

chart_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_dir="$(cd "$chart_dir/../.." && pwd)"
release=pricing
# Dummy values, no password: the chart refuses to render without a database
# source, Kafka brokers and the offer-availability consumer group. None is
# ever dialled.
groups=(offerAvailabilityConsumerGroup:pricing-offer-availability)
base=(--set database.url=postgres://u@example.invalid:5432/db
  --set kafka.brokers=kafka.example.invalid:9092)
for g in "${groups[@]}"; do base+=(--set "config.${g%%:*}=${g#*:}"); done
# Every optional value set, so every env var cmd/api can read is rendered.
everything=(--set config.currency=USD --set config.policyInterval=2s
  --set config.outboxRelayInterval=2s --set config.shutdownDrainDelay=5s
  --set database.migrationsUrl=postgres://u@example.invalid:5432/direct
  --set autoscaling.api.enabled=true --set ingress.enabled=true --set gatewayApi.enabled=true)

fail() { echo "FAIL: $*" >&2; exit 1; }
command -v helm >/dev/null || fail "helm is not installed"

configmap="$(helm template "$release" "$chart_dir" "${base[@]}" --show-only templates/configmap.yaml)"
api_deployment="$(helm template "$release" "$chart_dir" "${base[@]}" --show-only templates/deployment.yaml)"
configmap_name="$(awk '/^  name:/ {print $2; exit}' <<<"$configmap")"
[[ -n "$configmap_name" ]] || fail "could not read the ConfigMap name"

# Every non-secret config value is rendered into the chart ConfigMap, and the api
# Deployment -- the only workload -- must mount it with envFrom, or a value that
# is only in the ConfigMap silently does nothing.
grep -A3 'envFrom:' <<<"$api_deployment" | grep -q 'configMapRef:' \
  || fail "api Deployment does not mount the ConfigMap via envFrom"
grep -A3 'envFrom:' <<<"$api_deployment" | grep -q "name: $configmap_name" \
  || fail "api Deployment envFrom does not reference ConfigMap $configmap_name"
grep -q 'checksum/config:' <<<"$api_deployment" || fail "the pods must roll when the ConfigMap changes (checksum/config)"

# A tuned config.* value reaches the ConfigMap the api mounts and the container env.
tuned="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.outboxRelayInterval=7s --set config.outboxMaxAttempts=5 \
  --set config.currency=EUR --set config.policyInterval=3s --show-only templates/configmap.yaml)"
grep -q 'OUTBOX_RELAY_INTERVAL: "7s"' <<<"$tuned" || fail "config.outboxRelayInterval is not rendered into the ConfigMap"
grep -q 'OUTBOX_MAX_ATTEMPTS: "5"' <<<"$tuned" || fail "config.outboxMaxAttempts is not rendered into the ConfigMap"
grep -q 'PRICING_CURRENCY: "EUR"' <<<"$tuned" || fail "config.currency is not rendered into the ConfigMap"
grep -q 'POLICY_INTERVAL: "3s"' <<<"$tuned" || fail "config.policyInterval is not rendered into the ConfigMap"

# The relay attempt cap defaults to 20 and 0 (unlimited) is rendered as is.
grep -q 'OUTBOX_MAX_ATTEMPTS: "20"' <<<"$configmap" || fail "OUTBOX_MAX_ATTEMPTS must default to 20"
grep -A1 'name: OUTBOX_MAX_ATTEMPTS' <<<"$api_deployment" | grep -q 'value: "20"' \
  || fail "api Deployment does not set OUTBOX_MAX_ATTEMPTS"
unlimited="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.outboxMaxAttempts=0 --show-only templates/configmap.yaml)"
grep -q 'OUTBOX_MAX_ATTEMPTS: "0"' <<<"$unlimited" || fail "config.outboxMaxAttempts=0 is not rendered"
zero_drain="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.shutdownDrainDelay=0 --show-only templates/configmap.yaml)"
grep -q 'SHUTDOWN_DRAIN_DELAY: "0"' <<<"$zero_drain" || fail "config.shutdownDrainDelay=0 is not rendered"

# Chart vs binary: every env var cmd/api reads must be rendered into the
# Deployment when every optional value is set. The names come from the binary's
# own os.Getenv / getenv("...") / env("...") literals and from the consumer
# spec table's *_CONSUMER_GROUP literals (read through a variable), so a new
# variable in cmd/api fails this test until the chart renders it.
binary_env() {
  {
    grep -ohE '(Getenv|getenv|env)\("[A-Z][A-Z0-9_]*"' "$repo_dir"/cmd/api/*.go --exclude='*_test.go' | sed -E 's/.*\("//; s/"$//'
    grep -ohE '"[A-Z][A-Z0-9_]*_CONSUMER_GROUP"' "$repo_dir"/cmd/api/*.go --exclude='*_test.go' | tr -d '"'
  } | sort -u
}
# Word splitting is safe: the names are [A-Z0-9_] only (bash 3.2 has no mapfile).
# shellcheck disable=SC2207
api_vars=($(binary_env))
(( ${#api_vars[@]} >= 10 )) || fail "found only ${#api_vars[@]} env names in cmd/api; the scan is looking in the wrong place"
full_deployment="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --show-only templates/deployment.yaml)"
for var in "${api_vars[@]}" DATABASE_URL MIGRATIONS_DATABASE_URL KAFKA_BROKERS OFFER_AVAILABILITY_CONSUMER_GROUP \
  HTTP_ADDR LOG_LEVEL PRICING_CURRENCY POLICY_INTERVAL OUTBOX_RELAY_INTERVAL OUTBOX_MAX_ATTEMPTS SHUTDOWN_DRAIN_DELAY; do
  grep -q "name: $var\$" <<<"$full_deployment" || fail "the api Deployment does not render $var, which cmd/api reads"
done

# Every key the ConfigMap renders is a variable cmd/api reads (no dead keys), and
# the ConfigMap never carries a DSN.
full_configmap="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --show-only templates/configmap.yaml)"
api_known=" ${api_vars[*]} "
while read -r key; do
  [[ "$api_known" == *" $key "* ]] || fail "ConfigMap key $key is read by no binary"
done < <(awk '/^data:/ {d=1; next} d && /^  [A-Z]/ {sub(/:.*/, ""); sub(/^  /, ""); print}' <<<"$full_configmap")
if grep -qE '^  (MIGRATIONS_)?DATABASE_URL:' <<<"$full_configmap"; then fail "a DSN must never land in the ConfigMap"; fi

# The mandatory configuration is rendered from values.
env_value() { # env_value <rendered> <NAME>
  grep -A1 "name: $2\$" <<<"$1" | grep -m1 'value:' | sed -E 's/.*value: "?//; s/"$//'
}
[[ "$(env_value "$api_deployment" KAFKA_BROKERS)" == "kafka.example.invalid:9092" ]] || fail "KAFKA_BROKERS is not rendered from kafka.brokers"
grep -q '^  KAFKA_BROKERS: "kafka.example.invalid:9092"' <<<"$configmap" || fail "the ConfigMap does not carry KAFKA_BROKERS"
for kv in 'OFFER_AVAILABILITY_CONSUMER_GROUP=pricing-offer-availability'; do
  [[ "$(env_value "$api_deployment" "${kv%%=*}")" == "${kv#*=}" ]] || fail "the api Deployment does not render $kv"
  grep -q "^  ${kv%%=*}: \"${kv#*=}\"" <<<"$configmap" || fail "the ConfigMap does not carry $kv"
done
# The group id is stable: it does not change with the release name and is never
# derived from the pod name or the release.
other="$(helm template another-release "$chart_dir" "${base[@]}" --show-only templates/deployment.yaml)"
for kv in 'OFFER_AVAILABILITY_CONSUMER_GROUP=pricing-offer-availability'; do
  [[ "$(env_value "$other" "${kv%%=*}")" == "${kv#*=}" ]] || fail "${kv%%=*} must not depend on the release name"
done
if grep -E 'name: [A-Z_]*CONSUMER_GROUP$' -A3 <<<"$api_deployment" | grep -qE 'fieldRef|metadata.name|HOSTNAME'; then
  fail "a consumer group id must never come from the pod name"
fi

# DATABASE_URL comes from a Secret; MIGRATIONS_DATABASE_URL is optional.
grep -A4 'name: DATABASE_URL$' <<<"$api_deployment" | grep -q 'secretKeyRef:' || fail "DATABASE_URL must come from a Secret (secretKeyRef)"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$api_deployment" | grep -q 'secretKeyRef:' || fail "MIGRATIONS_DATABASE_URL must come from a Secret (secretKeyRef)"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$api_deployment" | grep -q 'optional: true' || fail "MIGRATIONS_DATABASE_URL must be optional: true"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$api_deployment" | grep -q 'key: MIGRATIONS_DATABASE_URL' \
  || fail "MIGRATIONS_DATABASE_URL must read database.migrationsExistingSecretKey"
existing="$(helm template "$release" "$chart_dir" --set database.existingSecret=my-db "${base[@]:2}" --show-only templates/deployment.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$existing" | grep -q 'name: my-db' || fail "database.existingSecret must be the DATABASE_URL Secret"
no_secret="$(helm template "$release" "$chart_dir" --set database.existingSecret=my-db "${base[@]:2}")"
if grep -q 'kind: Secret' <<<"$no_secret"; then fail "no Secret may be created when database.existingSecret is set"; fi
helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" | grep -q 'kind: Secret' || fail "database.url must create the Secret"

# Pod hardening, probes, the image tag and shutdown room.
for want in 'runAsNonRoot: true' 'readOnlyRootFilesystem: true' 'allowPrivilegeEscalation: false' 'type: RuntimeDefault' 'path: /healthz' 'path: /readyz'; do
  grep -q -- "$want" <<<"$api_deployment" || fail "the api Deployment lacks '$want'"
done
grep -A2 'drop:' <<<"$api_deployment" | grep -q 'ALL' || fail "the api container must drop ALL capabilities"
grep -B1 -A3 'livenessProbe:' <<<"$api_deployment" | grep -q 'livenessProbe' && grep -A3 'livenessProbe:' <<<"$api_deployment" | grep -q '/healthz' \
  || fail "livenessProbe must be /healthz"
grep -A3 'readinessProbe:' <<<"$api_deployment" | grep -q '/readyz' || fail "readinessProbe must be /readyz"
grep -q 'image: "warehouse/pricing:v0.1.0"' <<<"$api_deployment" \
  || fail "an empty image.tag must resolve to v<appVersion>, the tag the release job publishes"
grace="$(awk '/terminationGracePeriodSeconds:/ {print $2; exit}' <<<"$api_deployment")"
# SHUTDOWN_DRAIN_DELAY 5s + HTTP 10s + consumer 10s + policy loop 10s + relay 10s = 45s.
(( grace > 45 )) || fail "terminationGracePeriodSeconds is $grace; it must exceed the binary's shutdown bounds (45s)"

# No *_MODE or in-memory/permissive wording anywhere in the render.
render_all="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}")"
if grep -qE '(^|[^A-Z_])[A-Z]+_MODE\b' <<<"$render_all"; then fail "the render carries a *_MODE variable, which this service does not have"; fi
if grep -qiE 'in-memory|silently runs|permissive' <<<"$render_all"$'\n'"$(cat "$chart_dir/templates/NOTES.txt")"; then
  fail "the render or NOTES.txt mentions an in-memory / permissive mode"
fi

# By default only the api component exists: one Deployment, one Service, no MCP,
# frontend or A2A (a2a.enabled is off until warehouse-infra turns it on).
for stray in mcp frontend projector reports analytics a2a; do
  if grep -qE "app.kubernetes.io/component: .*$stray" <<<"$render_all"; then fail "the chart must not render a $stray component"; fi
done
[[ "$(grep -c '^kind: Deployment' <<<"$render_all")" == 1 ]] || fail "exactly one Deployment (the api) must render"
[[ "$(grep -c '^kind: Service$' <<<"$render_all")" == 1 ]] || fail "exactly one Service (the api) must render"
for off in HorizontalPodAutoscaler Ingress HTTPRoute; do
  if grep -q "^kind: $off" <<<"$(helm template "$release" "$chart_dir" "${base[@]}")"; then fail "$off must be off by default"; fi
  grep -q "^kind: $off" <<<"$render_all" || fail "$off must render when enabled"
done

# --- observability (ADR 0005, fleet standard item 7) ---------------------------------
# The api renders the fleet pipeline's env: the Collector endpoint, the service name,
# the version (image tag, appVersion when empty) and the environment.
otel_endpoint="otel-collector.observability.svc.cluster.local:4317"
[[ "$(env_value "$api_deployment" OTEL_EXPORTER_OTLP_ENDPOINT)" == "$otel_endpoint" ]] \
  || fail "the api Deployment does not render OTEL_EXPORTER_OTLP_ENDPOINT from otel.endpoint"
[[ "$(env_value "$api_deployment" OTEL_SERVICE_NAME)" == "pricing" ]] \
  || fail "the api Deployment does not render OTEL_SERVICE_NAME=pricing from otel.serviceName"
[[ "$(env_value "$api_deployment" SERVICE_VERSION)" == "0.1.0" ]] || fail "SERVICE_VERSION must default to the chart appVersion"
[[ "$(env_value "$api_deployment" ENVIRONMENT)" == "production" ]] || fail "ENVIRONMENT must come from environment"
tagged="$(helm template "$release" "$chart_dir" "${base[@]}" --set image.tag=v9.9.9 --set otel.serviceName=prices \
  --set otel.endpoint=http://collector:4317 --set environment=staging --show-only templates/deployment.yaml)"
[[ "$(env_value "$tagged" SERVICE_VERSION)" == "v9.9.9" ]] || fail "SERVICE_VERSION must follow image.tag"
[[ "$(env_value "$tagged" OTEL_SERVICE_NAME)" == "prices" ]] || fail "OTEL_SERVICE_NAME must follow otel.serviceName"
[[ "$(env_value "$tagged" OTEL_EXPORTER_OTLP_ENDPOINT)" == "http://collector:4317" ]] || fail "OTEL_EXPORTER_OTLP_ENDPOINT must follow otel.endpoint"
[[ "$(env_value "$tagged" ENVIRONMENT)" == "staging" ]] || fail "ENVIRONMENT must follow environment"
# otel.enabled=false renders no OTEL_* env (SERVICE_VERSION stays: it also labels the logs' build).
otel_off="$(helm template "$release" "$chart_dir" "${base[@]}" --set otel.enabled=false)"
if grep -q 'name: OTEL_' <<<"$otel_off"; then fail "otel.enabled=false must render no OTEL_* env"; fi
grep -q 'name: SERVICE_VERSION$' <<<"$otel_off" || fail "SERVICE_VERSION must still render with otel.enabled=false"
# The values are chart-owned: extraEnv may not set them a second time.
for owned in OTEL_SERVICE_NAME OTEL_EXPORTER_OTLP_ENDPOINT SERVICE_VERSION ENVIRONMENT; do
  err="$(helm template "$release" "$chart_dir" "${base[@]}" --set "extraEnv[0].name=$owned" --set 'extraEnv[0].value=x' 2>&1)" \
    && fail "extraEnv must not be able to set $owned"
  grep -qF "extraEnv sets $owned" <<<"$err" || fail "the refusal for extraEnv $owned does not name it: $err"
done

# --- refusals: the mandatory values name themselves ---------------------------------
expect_refusal() { # expect_refusal <why> <needle> <helm args...>
  local why="$1" needle="$2" err; shift 2
  if err="$(helm template "$release" "$chart_dir" "$@" 2>&1)"; then
    fail "the chart must refuse to render: $why"
  fi
  grep -qF -- "$needle" <<<"$err" || fail "the refusal for '$why' does not name '$needle':
$err"
}
# args that satisfy everything except the one value a case removes.
mandatory_except() { # mandatory_except <database|kafka|<group key>>
  local skip="$1" out=()
  [[ "$skip" == database ]] || out+=(--set database.url=postgres://u@h/db)
  [[ "$skip" == kafka ]] || out+=(--set kafka.brokers=k:9092)
  for g in "${groups[@]}"; do
    [[ "${g%%:*}" == "$skip" ]] || out+=(--set "config.${g%%:*}=${g#*:}")
  done
  printf '%s\n' "${out[@]}"
}
refusal_without() { # refusal_without <value to leave out> <needle>
  local args=()
  while IFS= read -r line; do args+=("$line"); done < <(mandatory_except "$1")
  expect_refusal "no $1" "$2" "${args[@]}"
}
refusal_without database "database.url or database.existingSecret"
refusal_without kafka "kafka.brokers"
for g in "${groups[@]}"; do refusal_without "${g%%:*}" "config.${g%%:*}"; done
expect_refusal "a *_MODE through extraEnv" "_MODE" "${base[@]}" --set 'extraEnv[0].name=CACHE_MODE' --set 'extraEnv[0].value=permissive'
expect_refusal "a *_MODE through extraEnv (off)" "_MODE" "${base[@]}" --set 'extraEnv[0].name=DEMAND_MODE' --set 'extraEnv[0].value=off'
expect_refusal "a consumer group through extraEnv" "OFFER_AVAILABILITY_CONSUMER_GROUP" "${base[@]}" --set 'extraEnv[0].name=OFFER_AVAILABILITY_CONSUMER_GROUP' --set 'extraEnv[0].value=x'
expect_refusal "a chart-owned variable through extraEnv" "DATABASE_URL" "${base[@]}" --set 'extraEnv[0].name=DATABASE_URL' --set 'extraEnv[0].value=x'
expect_refusal "a grace period under the shutdown bounds" "terminationGracePeriodSeconds" "${base[@]}" --set terminationGracePeriodSeconds=40
expect_refusal "a grace period equal to the shutdown bounds" "must exceed 45" "${base[@]}" --set terminationGracePeriodSeconds=45
expect_refusal "no grace period" "terminationGracePeriodSeconds" "${base[@]}" --set terminationGracePeriodSeconds=0
helm template "$release" "$chart_dir" "${base[@]}" --set terminationGracePeriodSeconds=46 >/dev/null \
  || fail "a 46s grace period (just above the 45s bounds) must still render"
# A longer drain delay raises the bar by the same amount.
expect_refusal "a 30s drain delay with the default grace period" "must exceed 70" "${base[@]}" --set config.shutdownDrainDelay=30s
helm template "$release" "$chart_dir" "${base[@]}" --set config.shutdownDrainDelay=30s --set terminationGracePeriodSeconds=71 >/dev/null \
  || fail "a 30s drain delay with a 71s grace period must render"
expect_refusal "a drain delay the chart cannot size" "config.shutdownDrainDelay" "${base[@]}" --set config.shutdownDrainDelay=soon
expect_refusal "an http address off the container port" "config.httpAddr" "${base[@]}" --set config.httpAddr=:9090

# --- A2A agent (ADR 0007): a READ-ONLY second component, off by default ----------
a2a_dep="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --show-only templates/a2a-deployment.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$a2a_dep" | grep -q 'secretKeyRef:' || fail "the a2a DATABASE_URL must come from a Secret"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$a2a_dep" | grep -q 'optional: true' || fail "the a2a MIGRATIONS_DATABASE_URL must be optional: true"
[[ "$(env_value "$a2a_dep" A2A_ADDR)" == ":8093" ]] || fail "the a2a agent must listen on :8093 (8080 is the api)"
grep -q 'command: \["/app/a2a"\]' <<<"$a2a_dep" || fail "the a2a Deployment must run /app/a2a"
grep -q 'app.kubernetes.io/component: a2a$' <<<"$a2a_dep" || fail "the a2a Deployment must carry component=a2a"
if grep -q 'configMapRef:' <<<"$a2a_dep"; then fail "the a2a Deployment must not mount the api ConfigMap"; fi
[[ "$(env_value "$a2a_dep" OTEL_SERVICE_NAME)" == "pricing-a2a" ]] || fail "the a2a OTEL_SERVICE_NAME must be <otel.serviceName>-a2a, not the api's"
# READ-ONLY: the agent neither produces nor consumes, so none of the api's Kafka,
# outbox, consumer or policy variables may reach it (it must not even boot with them).
for absent in KAFKA_BROKERS EVENT_PUBLISHER OUTBOX_RELAY_INTERVAL OUTBOX_MAX_ATTEMPTS OFFER_AVAILABILITY_CONSUMER_GROUP POLICY_INTERVAL PRICING_CURRENCY HTTP_ADDR SHUTDOWN_DRAIN_DELAY; do
  if grep -q "name: $absent\$" <<<"$a2a_dep"; then fail "the read-only a2a Deployment renders $absent"; fi
done
if grep -qE 'name: [A-Z_]*(KAFKA|OUTBOX|CONSUMER_GROUP)' <<<"$a2a_dep"; then fail "the read-only a2a Deployment renders a Kafka/outbox/consumer variable"; fi
# The Agent Card must advertise a dialable absolute URL: it defaults to the
# release's in-cluster Service DNS (namespace-derived, so pattern-match) and
# stays overridable.
a2a_url="$(env_value "$a2a_dep" A2A_AGENT_URL || true)" # a missing var must reach the fail message below, not abort under set -e
[[ "$a2a_url" =~ ^http://[a-z0-9.-]+-a2a\.[a-z0-9-]+\.svc\.cluster\.local:8093/$ ]] || fail "A2A_AGENT_URL default is not the in-cluster Service DNS: $a2a_url"
a2a_override="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --set a2a.agentUrl=http://gw.example/api/a2a/pricing/ --show-only templates/a2a-deployment.yaml)"
[[ "$(env_value "$a2a_override" A2A_AGENT_URL)" == "http://gw.example/api/a2a/pricing/" ]] || fail "a2a.agentUrl does not override A2A_AGENT_URL"
# Chart vs binary: every variable cmd/a2a names as REQUIRED is rendered, derived
# from the Go source so a new mandatory variable fails until the chart has it.
a2a_required="$(grep -ho '[A-Z][A-Z0-9_]\{2,\} is required' "$repo_dir"/cmd/a2a/*.go --exclude='*_test.go' | sed -E 's/ is required//' | sort -u || true)"
[[ -n "$a2a_required" ]] || fail "found no mandatory variables for cmd/a2a; the scan is looking in the wrong place"
for var in $a2a_required; do
  grep -q "name: $var\$" <<<"$a2a_dep" || fail "the a2a Deployment does not render $var, which cmd/a2a requires"
done
# ...and every variable cmd/a2a reads is rendered (ENVIRONMENT is read by the
# telemetry package, not by cmd/a2a), and the Deployment renders nothing the
# binary does not read (no dead keys).
a2a_full="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --set a2a.enabled=true --show-only templates/a2a-deployment.yaml)"
a2a_read="$(grep -ohE '(Getenv|getenv|env)\("[A-Z][A-Z0-9_]*"' "$repo_dir"/cmd/a2a/*.go --exclude='*_test.go' | sed -E 's/.*\("//; s/"$//' | sort -u | tr '\n' ' ' || true)"
(( $(wc -w <<<"$a2a_read") >= 6 )) || fail "found only $(wc -w <<<"$a2a_read") env names in cmd/a2a; the scan is looking in the wrong place"
for var in $a2a_read; do
  grep -q "name: $var\$" <<<"$a2a_full" || fail "the a2a Deployment does not render $var, which cmd/a2a reads"
done
while read -r var; do
  [[ " $a2a_read ENVIRONMENT " == *" $var "* ]] || fail "the a2a Deployment renders $var, which cmd/a2a does not read"
done < <(grep -E '^            - name: [A-Z]' <<<"$a2a_full" | sed -E 's/.*name: //' | sort -u)
# The listen address and the Service target must agree.
expect_refusal "an a2a address off the a2a container port" "a2a.httpAddr" "${base[@]}" --set a2a.enabled=true --set a2a.httpAddr=:9090
# Service and route: a2a pods only, prefix rewritten to the JSON-RPC root.
a2a_svc="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --show-only templates/a2a-service.yaml)"
grep -q 'app.kubernetes.io/component: a2a$' <<<"$a2a_svc" || fail "the a2a Service must select component=a2a"
grep -q 'port: 8093$' <<<"$a2a_svc" || fail "the a2a Service must expose 8093"
a2a_route="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --set a2a.route.enabled=true --set a2a.route.parentRefs[0].name=warehouse-gateway --set a2a.route.parentRefs[0].namespace=kong --show-only templates/a2a-route.yaml)"
grep -q 'value: /api/a2a/pricing$' <<<"$a2a_route" || fail "the a2a route path must default to /api/a2a/pricing"
grep -q 'replacePrefixMatch: /$' <<<"$a2a_route" || fail "the a2a route must rewrite its prefix to /"
grep -q 'name: pricing-a2a$' <<<"$a2a_route" || fail "the a2a route must target the a2a Service"
if grep -qiE 'plugin|auth' <<<"$a2a_route"; then fail "the a2a route must carry no auth plugin: unauthenticated by fleet decision"; fi
# Off by default: no a2a resource renders unless asked for, and the route needs both flags.
default_render="$(helm template "$release" "$chart_dir" "${base[@]}")"
if grep -q 'component: a2a' <<<"$default_render"; then fail "an a2a resource rendered with default values"; fi
if grep -q 'component: a2a' <<<"$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.route.enabled=true)"; then fail "the a2a route rendered without a2a.enabled"; fi
if grep -q 'kind: HTTPRoute' <<<"$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true)"; then fail "the a2a route must be off unless a2a.route.enabled"; fi

# --- MCP server (ADR 0009): a READ-ONLY third component, off by default -------------
mcp_dep="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --show-only templates/mcp-deployment.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$mcp_dep" | grep -q 'secretKeyRef:' || fail "the mcp DATABASE_URL must come from a Secret"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$mcp_dep" | grep -q 'optional: true' || fail "the mcp MIGRATIONS_DATABASE_URL must be optional: true"
[[ "$(env_value "$mcp_dep" MCP_ADDR)" == ":8090" ]] || fail "the mcp server must listen on :8090 (8080 is the api, 8093 the a2a agent)"
grep -q 'command: \["/app/mcp"\]' <<<"$mcp_dep" || fail "the mcp Deployment must run /app/mcp"
grep -q 'app.kubernetes.io/component: mcp$' <<<"$mcp_dep" || fail "the mcp Deployment must carry component=mcp"
if grep -q 'configMapRef:' <<<"$mcp_dep"; then fail "the mcp Deployment must not mount the api ConfigMap"; fi
[[ "$(env_value "$mcp_dep" OTEL_SERVICE_NAME)" == "pricing-mcp" ]] || fail "the mcp OTEL_SERVICE_NAME must be <otel.serviceName>-mcp, not the api's"
# READ-ONLY: the server neither produces nor consumes, so none of the api's Kafka,
# outbox, consumer or policy variables (nor the a2a agent's) may reach it.
for absent in KAFKA_BROKERS EVENT_PUBLISHER OUTBOX_RELAY_INTERVAL OUTBOX_MAX_ATTEMPTS OFFER_AVAILABILITY_CONSUMER_GROUP POLICY_INTERVAL PRICING_CURRENCY HTTP_ADDR SHUTDOWN_DRAIN_DELAY A2A_ADDR A2A_AGENT_URL; do
  if grep -q "name: $absent\$" <<<"$mcp_dep"; then fail "the read-only mcp Deployment renders $absent"; fi
done
if grep -qE 'name: [A-Z_]*(KAFKA|OUTBOX|CONSUMER_GROUP)' <<<"$mcp_dep"; then fail "the read-only mcp Deployment renders a Kafka/outbox/consumer variable"; fi
# Chart vs binary: every variable cmd/mcp names as REQUIRED is rendered, derived
# from the Go source so a new mandatory variable fails until the chart has it.
mcp_required="$(grep -ho '[A-Z][A-Z0-9_]\{2,\} is required' "$repo_dir"/cmd/mcp/*.go --exclude='*_test.go' | sed -E 's/ is required//' | sort -u || true)"
[[ -n "$mcp_required" ]] || fail "found no mandatory variables for cmd/mcp; the scan is looking in the wrong place"
for var in $mcp_required; do
  grep -q "name: $var\$" <<<"$mcp_dep" || fail "the mcp Deployment does not render $var, which cmd/mcp requires"
done
# ...and every variable cmd/mcp reads is rendered (ENVIRONMENT is read by the
# telemetry package, not by cmd/mcp), and the Deployment renders nothing the
# binary does not read (no dead keys).
mcp_full="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --set mcp.enabled=true --show-only templates/mcp-deployment.yaml)"
mcp_read="$(grep -ohE '(Getenv|getenv|env)\("[A-Z][A-Z0-9_]*"' "$repo_dir"/cmd/mcp/*.go --exclude='*_test.go' | sed -E 's/.*\("//; s/"$//' | sort -u | tr '\n' ' ' || true)"
(( $(wc -w <<<"$mcp_read") >= 6 )) || fail "found only $(wc -w <<<"$mcp_read") env names in cmd/mcp; the scan is looking in the wrong place"
for var in $mcp_read; do
  grep -q "name: $var\$" <<<"$mcp_full" || fail "the mcp Deployment does not render $var, which cmd/mcp reads"
done
while read -r var; do
  [[ " $mcp_read ENVIRONMENT " == *" $var "* ]] || fail "the mcp Deployment renders $var, which cmd/mcp does not read"
done < <(grep -E '^            - name: [A-Z]' <<<"$mcp_full" | sed -E 's/.*name: //' | sort -u)
# The listen address and the Service target must agree.
expect_refusal "an mcp address off the mcp container port" "mcp.httpAddr" "${base[@]}" --set mcp.enabled=true --set mcp.httpAddr=:9090
# extraEnv is the api's: it never reaches the mcp container.
mcp_extra="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --set 'extraEnv[0].name=SOME_API_ONLY' --set 'extraEnv[0].value=x' --show-only templates/mcp-deployment.yaml)"
if grep -q 'SOME_API_ONLY' <<<"$mcp_extra"; then fail "the api extraEnv leaked into the mcp Deployment"; fi
# Service and route: mcp pods only, prefix rewritten to /mcp (the SDK's endpoint).
mcp_svc="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --show-only templates/mcp-service.yaml)"
grep -q 'app.kubernetes.io/component: mcp$' <<<"$mcp_svc" || fail "the mcp Service must select component=mcp"
grep -q 'port: 8090$' <<<"$mcp_svc" || fail "the mcp Service must expose 8090"
mcp_route="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --set mcp.route.enabled=true --set mcp.route.parentRefs[0].name=warehouse-gateway --set mcp.route.parentRefs[0].namespace=kong --show-only templates/mcp-route.yaml)"
grep -q 'value: /api/mcp/pricing$' <<<"$mcp_route" || fail "the mcp route path must default to /api/mcp/pricing"
grep -q 'replacePrefixMatch: /mcp$' <<<"$mcp_route" || fail "the mcp route must rewrite its prefix to /mcp"
grep -q 'name: pricing-mcp$' <<<"$mcp_route" || fail "the mcp route must target the mcp Service"
if grep -qiE 'plugin|auth' <<<"$mcp_route"; then fail "the mcp route must carry no auth plugin: unauthenticated by fleet decision"; fi
# Off by default: no mcp resource renders unless asked for, and the route needs both flags.
if grep -q 'component: mcp' <<<"$default_render"; then fail "an mcp resource rendered with default values"; fi
if grep -q 'component: mcp' <<<"$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.route.enabled=true)"; then fail "the mcp route rendered without mcp.enabled"; fi
if grep -q 'kind: HTTPRoute' <<<"$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true)"; then fail "the mcp route must be off unless mcp.route.enabled"; fi

# Observability standard v2 (ADR 0013): EVERY component renders the whole telemetry env.
for comp in mcp a2a; do
  comp_dep="$(helm template "$release" "$chart_dir" "${base[@]}" --set "$comp.enabled=true" --show-only "templates/$comp-deployment.yaml")"
  [[ "$(env_value "$comp_dep" OTEL_EXPORTER_OTLP_ENDPOINT)" == "$otel_endpoint" ]] || fail "the $comp Deployment does not render OTEL_EXPORTER_OTLP_ENDPOINT"
  [[ "$(env_value "$comp_dep" SERVICE_VERSION)" == "0.1.0" ]] || fail "the $comp Deployment does not render SERVICE_VERSION"
  [[ "$(env_value "$comp_dep" ENVIRONMENT)" == "production" ]] || fail "the $comp Deployment does not render ENVIRONMENT"
done

# The full render (ct lint's all-components values file) carries every optional
# template together: the api, the a2a agent AND the mcp server, one Deployment and
# one Service each.
together="$(helm template "$release" "$chart_dir" -f "$chart_dir/ci/all-components-values.yaml")"
grep -q 'app.kubernetes.io/component: api$' <<<"$together" || fail "the full render lacks the api component"
grep -q 'app.kubernetes.io/component: a2a$' <<<"$together" || fail "the full render lacks the a2a component"
grep -q 'app.kubernetes.io/component: mcp$' <<<"$together" || fail "the full render lacks the mcp component"
[[ "$(grep -c '^kind: Deployment' <<<"$together")" == 3 ]] || fail "the full render must carry exactly the api, a2a and mcp Deployments"
[[ "$(grep -c '^kind: Service$' <<<"$together")" == 3 ]] || fail "the full render must carry exactly the api, a2a and mcp Services"
[[ "$(grep -c '^kind: HTTPRoute' <<<"$together")" == 3 ]] || fail "the full render must carry exactly the api, a2a and mcp HTTPRoutes"

echo "PASS: pricing chart render assertions"
