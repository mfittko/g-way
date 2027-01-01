#!/usr/bin/env bash
set -euo pipefail

# Validate Helm chart
# This script runs helm lint and helm template to ensure the chart is valid

CHART_DIR="deploy/helm/llm-proxy"

echo "Validating Helm chart at ${CHART_DIR}..."
echo ""

# Check if helm is installed
if ! command -v helm &> /dev/null; then
    echo "ERROR: helm is not installed" >&2
    echo "Install helm from https://helm.sh/docs/intro/install/" >&2
    exit 1
fi

echo "Using helm version:"
helm version --short
echo ""

# Create a minimal mock postgresql subchart for testing if charts/ doesn't exist
# This allows validation to run without network access to download the real subchart
MOCK_CHART_DIR="${CHART_DIR}/charts/postgresql"
MOCK_CREATED=false

if [ ! -d "${CHART_DIR}/charts/postgresql" ]; then
    echo "Creating mock postgresql subchart for validation..."
    mkdir -p "${MOCK_CHART_DIR}/templates"
    
    cat > "${MOCK_CHART_DIR}/Chart.yaml" << 'EOF'
apiVersion: v2
name: postgresql
version: 15.5.38
description: Mock PostgreSQL chart for validation
type: application
EOF
    
    cat > "${MOCK_CHART_DIR}/values.yaml" << 'EOF'
auth:
  username: postgres
  database: postgres
  password: ""
  existingSecret: ""
  secretKeys:
    adminPasswordKey: postgres-password
    userPasswordKey: password
primary:
  service:
    ports:
      postgresql: 5432
  persistence:
    enabled: true
    size: 8Gi
  resources:
    limits:
      memory: 256Mi
      cpu: 500m
    requests:
      memory: 128Mi
      cpu: 100m
EOF
    
    cat > "${MOCK_CHART_DIR}/templates/_helpers.tpl" << 'EOF'
{{- define "postgresql.fullname" -}}
{{- printf "%s-postgresql" .Release.Name -}}
{{- end -}}
EOF
    
    MOCK_CREATED=true
    echo "✓ Mock postgresql subchart created"
fi
echo ""

# Run helm lint
echo "Running helm lint..."
if helm lint "${CHART_DIR}"; then
    echo "✓ helm lint passed"
else
    echo "✗ helm lint failed" >&2
    exit 1
fi
echo ""

# Run helm template with minimal overrides to validate rendering
echo "Running helm template with minimal overrides..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set env.LOG_LEVEL=debug 2>&1); then
    echo "✓ helm template rendered successfully"
else
    echo "✗ helm template failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Run helm template with minimal required values only (no env block)
echo "Running helm template with minimal required values..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag 2>&1); then
    echo "✓ helm template with minimal values rendered successfully"
else
    echo "✗ helm template with minimal values failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Run helm template with custom values to test more complex scenarios
echo "Running helm template with additional overrides..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set replicaCount=3 \
    --set image.repository=custom-repo \
    --set image.tag=v1.0.0 \
    --set service.type=NodePort \
    --set service.port=9090 \
    --set resources.limits.cpu=2000m \
    --set resources.limits.memory=1Gi \
    --set env.LOG_LEVEL=trace \
    --set env.ENABLE_METRICS=false \
    --set env.DB_DRIVER=postgres \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.databaseUrl.existingSecret.name=test-db-secret 2>&1); then
    echo "✓ helm template with custom values rendered successfully"
else
    echo "✗ helm template with custom values failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test validation: sqlite driver with replicaCount > 1 (should fail)
echo "Testing validation: sqlite driver with replicaCount > 1..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set replicaCount=2 \
    --set image.repository=test-repo \
    --set image.tag=test-tag 2>&1); then
    echo "✗ Validation should have failed for SQLite multi-pod configuration" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "SQLite is not supported for multi-pod deployments"; then
        echo "✓ Validation correctly rejected SQLite multi-pod configuration"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test external PostgreSQL configuration
echo "Running helm template with external PostgreSQL..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.databaseUrl.existingSecret.name=test-db-secret \
    --set env.DB_DRIVER=postgres 2>&1); then
    echo "✓ helm template with external PostgreSQL rendered successfully"
else
    echo "✗ helm template with external PostgreSQL failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test ENCRYPTION_KEY configuration
echo "Running helm template with ENCRYPTION_KEY..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.encryptionKey.existingSecret.name=test-encryption-secret 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'name: ENCRYPTION_KEY'; then
        echo "✗ ENCRYPTION_KEY environment variable should be present" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'name: test-encryption-secret'; then
        echo "✗ Secret reference should be included for ENCRYPTION_KEY" >&2
        exit 1
    fi
    echo "✓ helm template with ENCRYPTION_KEY rendered successfully"
else
    echo "✗ helm template with ENCRYPTION_KEY failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test ENCRYPTION_KEY with custom key name
echo "Running helm template with ENCRYPTION_KEY (custom key)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.encryptionKey.existingSecret.name=test-encryption-secret \
    --set secrets.encryptionKey.existingSecret.key=CUSTOM_KEY 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'key: CUSTOM_KEY'; then
        echo "✗ Custom key name should be present" >&2
        exit 1
    fi
    echo "✓ helm template with ENCRYPTION_KEY (custom key) rendered successfully"
else
    echo "✗ helm template with ENCRYPTION_KEY (custom key) failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test admin deployment with ENCRYPTION_KEY
echo "Running helm template with admin enabled and ENCRYPTION_KEY..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.encryptionKey.existingSecret.name=test-encryption-secret \
    --set admin.enabled=true 2>&1); then
    # Count occurrences of ENCRYPTION_KEY in admin deployment (should be at least 1)
    ADMIN_ENCRYPTION_COUNT=$(echo "$TEMPLATE_OUTPUT" | grep -c 'name: ENCRYPTION_KEY' || true)
    if [ "$ADMIN_ENCRYPTION_COUNT" -lt 1 ]; then
        echo "✗ Admin deployment should have ENCRYPTION_KEY environment variable" >&2
        exit 1
    fi
    echo "✓ helm template with admin enabled and ENCRYPTION_KEY rendered successfully"
else
    echo "✗ helm template with admin enabled and ENCRYPTION_KEY failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test in-cluster PostgreSQL configuration
echo "Running helm template with in-cluster PostgreSQL..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set env.DB_DRIVER=postgres \
    --set postgresql.enabled=true \
    --set-string postgresql.auth.password=test-password 2>&1); then
    echo "✓ helm template with in-cluster PostgreSQL rendered successfully"
else
    echo "✗ helm template with in-cluster PostgreSQL failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test validation: both in-cluster and external PostgreSQL (should fail)
echo "Testing validation: both in-cluster and external PostgreSQL..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.databaseUrl.existingSecret.name=test-db-secret \
    --set env.DB_DRIVER=postgres \
    --set postgresql.enabled=true \
    --set-string postgresql.auth.password=test-password 2>&1); then
    echo "✗ Validation should have failed for conflicting PostgreSQL configuration" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "Cannot use both in-cluster PostgreSQL"; then
        echo "✓ Validation correctly rejected conflicting PostgreSQL configuration"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test validation: postgres driver without database (should fail)
echo "Testing validation: postgres driver without database configuration..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set env.DB_DRIVER=postgres 2>&1); then
    echo "✗ Validation should have failed for missing database configuration" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "DB_DRIVER is set to 'postgres' but no database configuration found"; then
        echo "✓ Validation correctly rejected missing database configuration"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test validation: MySQL was removed after v0.6.0 (should fail, also if only one of the two old values is left)
echo "Testing validation: MySQL values..."
for VALUES in "env.DB_DRIVER=mysql" "env.DB_DRIVER=MySQL" "mysql.enabled=true"; do
    if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" --set "$VALUES" 2>&1); then
        echo "✗ Validation should have failed for ${VALUES}" >&2
        exit 1
    elif ! echo "$TEMPLATE_OUTPUT" | grep "v0.6.0 is the last version with MySQL" | grep -q "move the data to PostgreSQL"; then
        echo "✗ Unexpected error message for ${VALUES}" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
done
# Old values with the former defaults, for example with --reuse-values
if ! helm template test-release "${CHART_DIR}" --set mysql.enabled=false > /dev/null; then
    echo "✗ The chart must accept mysql.enabled=false" >&2
    exit 1
fi
echo "✓ Validation correctly rejected MySQL values"
echo ""

# Test dispatcher disabled (default)
echo "Running helm template with dispatcher disabled (default)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret 2>&1); then
    if echo "$TEMPLATE_OUTPUT" | grep -q 'name:.*llm-proxy-dispatcher'; then
        echo "✗ Dispatcher resources should not be created when disabled" >&2
        exit 1
    fi
    echo "✓ helm template with dispatcher disabled rendered successfully"
else
    echo "✗ helm template with dispatcher disabled failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test dispatcher enabled with file backend
echo "Running helm template with dispatcher enabled (file backend)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set dispatcher.enabled=true \
    --set redis.external.addr="redis.example.com:6379" \
    --set env.LLM_PROXY_EVENT_BUS="redis-streams" 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'name:.*llm-proxy-dispatcher'; then
        echo "✗ Dispatcher deployment should be created when enabled" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'kind: PersistentVolumeClaim'; then
        echo "✗ PVC should be created for file backend" >&2
        exit 1
    fi
    echo "✓ helm template with dispatcher (file backend) rendered successfully"
else
    echo "✗ helm template with dispatcher (file backend) failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test dispatcher with Lunary backend and existing secret
echo "Running helm template with dispatcher (Lunary + existing secret)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set dispatcher.enabled=true \
    --set dispatcher.service="lunary" \
    --set dispatcher.apiKey.existingSecret.name="dispatcher-secrets" \
    --set redis.external.addr="redis.example.com:6379" \
    --set env.LLM_PROXY_EVENT_BUS="redis-streams" 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q "llm-proxy-dispatcher"; then
        echo "✗ Dispatcher deployment should be created when enabled" >&2
        exit 1
    fi
    if echo "$TEMPLATE_OUTPUT" | grep -q 'kind: PersistentVolumeClaim'; then
        echo "✗ PVC should not be created for Lunary backend" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'name:.*dispatcher-secrets'; then
        echo "✗ Secret reference should be included for Lunary backend" >&2
        exit 1
    fi
    echo "✓ helm template with dispatcher (Lunary + secret) rendered successfully"
else
    echo "✗ helm template with dispatcher (Lunary + secret) failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test that the dispatcher gets the stream limit of the proxy, also 0 (unlimited), and none without a value
echo "Running helm template with dispatcher (stream limit)..."
for limit in 50000 0 ""; do
    # The proxy also holds the variable, so render only the dispatcher.
    if ! TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
        --show-only templates/dispatcher-deployment.yaml \
        --set secrets.managementToken.existingSecret.name=test-secret \
        --set dispatcher.enabled=true \
        --set redis.external.addr="redis.example.com:6379" \
        --set env.LLM_PROXY_EVENT_BUS="redis-streams" \
        ${limit:+--set env.REDIS_STREAM_MAX_LEN="$limit"} 2>&1); then
        echo "✗ helm template with dispatcher (stream limit '${limit}') failed" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
    ACTUAL=$(echo "$TEMPLATE_OUTPUT" | awk '/name: REDIS_STREAM_MAX_LEN$/ { getline; print $1, $2 }')
    if [ "$ACTUAL" != "${limit:+value: \"$limit\"}" ]; then
        echo "✗ Dispatcher has the wrong REDIS_STREAM_MAX_LEN for '${limit}': '${ACTUAL}'" >&2
        exit 1
    fi
done
echo "✓ helm template with dispatcher (stream limit) rendered successfully"
echo ""

# Test that the proxy and the dispatcher get the same Redis login and TLS, and none without a value
echo "Running helm template with a Redis login and TLS..."
for value in "" yes; do
    TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
        --show-only templates/deployment.yaml \
        --show-only templates/dispatcher-deployment.yaml \
        --set secrets.managementToken.existingSecret.name=test-secret \
        --set dispatcher.enabled=true \
        --set redis.external.addr="redis.example.com:6379" \
        --set redis.external.password.existingSecret.name=redis-password \
        --set env.LLM_PROXY_EVENT_BUS="redis-streams" \
        ${value:+--set env.REDIS_USERNAME=invented-user --set env.REDIS_TLS=true})
    ACTUAL=$(echo "$TEMPLATE_OUTPUT" | awk '/name: REDIS_(USERNAME|TLS|PASSWORD)$/ { name = $3; getline; print name, $1, $2 }' | sort | uniq -c | awk '{ $1 = $1; print }')
    EXPECTED="2 REDIS_PASSWORD valueFrom: ${value:+
2 REDIS_TLS value: \"true\"
2 REDIS_USERNAME value: \"invented-user\"}"
    if [ "$(echo "$ACTUAL" | sed 's/ *$//')" != "$(echo "$EXPECTED" | sed 's/ *$//')" ]; then
        echo "✗ Wrong Redis login or TLS:" >&2
        echo "$ACTUAL" >&2
        exit 1
    fi
done
echo "✓ The proxy and the dispatcher get the same Redis login and TLS"
echo ""

# Test validation: dispatcher with in-memory event bus (should fail)
echo "Testing validation: dispatcher with in-memory event bus..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set dispatcher.enabled=true \
    --set env.LLM_PROXY_EVENT_BUS="in-memory" 2>&1); then
    echo "✗ Validation should have failed for in-memory event bus with dispatcher" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "Dispatcher requires LLM_PROXY_EVENT_BUS to be 'redis-streams'"; then
        echo "✓ Validation correctly rejected in-memory event bus with dispatcher"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test validation: dispatcher without event bus configured (defaults to in-memory, should fail)
echo "Testing validation: dispatcher without event bus configured (defaults to in-memory)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set dispatcher.enabled=true 2>&1); then
    echo "✗ Validation should have failed for default in-memory event bus" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "Dispatcher requires LLM_PROXY_EVENT_BUS to be 'redis-streams'"; then
        echo "✓ Validation correctly rejected default in-memory event bus"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test validation: dispatcher with invalid event bus type (should fail)
echo "Testing validation: dispatcher with invalid event bus type..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set dispatcher.enabled=true \
    --set env.LLM_PROXY_EVENT_BUS="invalid-bus" 2>&1); then
    echo "✗ Validation should have failed for invalid event bus type" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "Dispatcher requires LLM_PROXY_EVENT_BUS to be 'redis-streams'"; then
        echo "✓ Validation correctly rejected invalid event bus type"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test validation: event bus that the server does not know, without the dispatcher (should fail)
echo "Testing validation: unknown event bus without the dispatcher..."
for BUS in redis Redis ""; do
    if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
        --set redis.external.addr="redis.example.com:6379" \
        --set env.LLM_PROXY_EVENT_BUS="$BUS" 2>&1); then
        echo "✗ Validation should have failed for the event bus '${BUS}'" >&2
        exit 1
    elif ! echo "$TEMPLATE_OUTPUT" | grep -q "set it to 'redis-streams'"; then
        echo "✗ Unexpected error message for the event bus '${BUS}'" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
done
echo "✓ Validation correctly rejected an unknown event bus without the dispatcher"
echo ""

# Test validation: removed, empty or boolean event bus with the dispatcher (should fail)
echo "Testing validation: removed, empty or boolean event bus with the dispatcher..."
for BUS in redis "" true; do
    if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
        --set dispatcher.enabled=true \
        --set redis.external.addr="redis.example.com:6379" \
        --set env.LLM_PROXY_EVENT_BUS="$BUS" 2>&1); then
        echo "✗ Validation should have failed for the event bus '${BUS}' with the dispatcher" >&2
        exit 1
    elif ! echo "$TEMPLATE_OUTPUT" | grep -q "to be 'redis-streams', but it is set to '${BUS}'"; then
        echo "✗ Unexpected error message for the event bus '${BUS}' with the dispatcher" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
done
echo "✓ Validation correctly rejected a removed, empty or boolean event bus with the dispatcher"
echo ""

# Test unquoted large numbers. Only a values file shows the error: Helm reads its numbers as floats.
echo "Running helm template with large numbers in a values file..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" -f - 2>&1 << 'EOF'
env:
  LLM_PROXY_EVENT_BUS: redis-streams
  REDIS_STREAM_MAX_LEN: 1000000
redis:
  external:
    addr: redis.example.com:6379
admin:
  enabled: true
dispatcher:
  enabled: true
  config:
    bufferSize: 1000000
    batchSize: 1000000
EOF
); then
    # Proxy, admin workload, and three times in the dispatcher
    NUMBER_COUNT=$(echo "$TEMPLATE_OUTPUT" | grep -c '"1000000"' || true)
    if [ "$NUMBER_COUNT" -ne 5 ]; then
        echo "✗ Expected the number 1000000 five times without an exponent (found: $NUMBER_COUNT)" >&2
        exit 1
    fi
    echo "✓ helm template with large numbers rendered successfully"
else
    echo "✗ helm template with large numbers failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test validation: dispatcher without API key for non-file service (should fail)
echo "Testing validation: dispatcher without API key for non-file service..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set dispatcher.enabled=true \
    --set dispatcher.service="helicone" \
    --set redis.external.addr="redis.example.com:6379" \
    --set env.LLM_PROXY_EVENT_BUS="redis-streams" 2>&1); then
    echo "✗ Validation should have failed for missing API key" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "requires an API key via existingSecret"; then
        echo "✓ Validation correctly rejected missing API key"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test Ingress disabled (default)
echo "Running helm template with Ingress disabled (default)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag 2>&1); then
    if echo "$TEMPLATE_OUTPUT" | grep -q 'kind: Ingress'; then
        echo "✗ Ingress should not be created when disabled" >&2
        exit 1
    fi
    echo "✓ helm template with Ingress disabled rendered successfully"
else
    echo "✗ helm template with Ingress disabled failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test Ingress enabled with basic configuration
echo "Running helm template with Ingress enabled..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set ingress.enabled=true \
    --set ingress.className=nginx \
    --set ingress.hosts[0].host=example.com \
    --set ingress.hosts[0].paths[0].path=/ \
    --set ingress.hosts[0].paths[0].pathType=Prefix 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'kind: Ingress'; then
        echo "✗ Ingress should be created when enabled" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'ingressClassName: nginx'; then
        echo "✗ Ingress should have correct className" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'host: "example.com"'; then
        echo "✗ Ingress should have correct host" >&2
        exit 1
    fi
    echo "✓ helm template with Ingress enabled rendered successfully"
else
    echo "✗ helm template with Ingress enabled failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test Ingress with TLS configuration
echo "Running helm template with Ingress TLS..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set ingress.enabled=true \
    --set ingress.hosts[0].host=example.com \
    --set ingress.hosts[0].paths[0].path=/ \
    --set ingress.tls[0].secretName=example-tls \
    --set ingress.tls[0].hosts[0]=example.com 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'secretName: example-tls'; then
        echo "✗ Ingress should have TLS configuration" >&2
        exit 1
    fi
    echo "✓ helm template with Ingress TLS rendered successfully"
else
    echo "✗ helm template with Ingress TLS failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test Ingress with annotations
echo "Running helm template with Ingress annotations..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set ingress.enabled=true \
    --set ingress.hosts[0].host=example.com \
    --set ingress.hosts[0].paths[0].path=/ \
    --set 'ingress.annotations.cert-manager\.io/cluster-issuer=letsencrypt-prod' 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'cert-manager.io/cluster-issuer: letsencrypt-prod'; then
        echo "✗ Ingress should have annotations" >&2
        exit 1
    fi
    echo "✓ helm template with Ingress annotations rendered successfully"
else
    echo "✗ helm template with Ingress annotations failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test HPA disabled (default)
echo "Running helm template with HPA disabled (default)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag 2>&1); then
    if echo "$TEMPLATE_OUTPUT" | grep -q 'kind: HorizontalPodAutoscaler'; then
        echo "✗ HPA should not be created when disabled" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'replicas: 1'; then
        echo "✗ Deployment should have replicas field when HPA is disabled" >&2
        exit 1
    fi
    echo "✓ helm template with HPA disabled rendered successfully"
else
    echo "✗ helm template with HPA disabled failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test HPA enabled with CPU target
echo "Running helm template with HPA enabled (CPU target)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set autoscaling.enabled=true \
    --set autoscaling.minReplicas=2 \
    --set autoscaling.maxReplicas=20 \
    --set autoscaling.targetCPUUtilizationPercentage=75 \
    --set env.DB_DRIVER=postgres \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.databaseUrl.existingSecret.name=test-db-secret 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'kind: HorizontalPodAutoscaler'; then
        echo "✗ HPA should be created when enabled" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'minReplicas: 2'; then
        echo "✗ HPA should have correct minReplicas" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'maxReplicas: 20'; then
        echo "✗ HPA should have correct maxReplicas" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'averageUtilization: 75'; then
        echo "✗ HPA should have correct CPU target" >&2
        exit 1
    fi
    # Check that Deployment spec doesn't have replicas field when HPA is enabled
    # Extract only the Deployment resource and check for replicas field right after spec:
    DEPLOYMENT_SPEC=$(echo "$TEMPLATE_OUTPUT" | awk '/^kind: Deployment$/,/^---$/ {print}' | awk '/^spec:$/,/^  selector:$/ {print}')
    if echo "$DEPLOYMENT_SPEC" | grep -q '^\s*replicas:'; then
        echo "✗ Deployment should not have replicas field when HPA is enabled" >&2
        exit 1
    fi
    echo "✓ helm template with HPA (CPU target) rendered successfully"
else
    echo "✗ helm template with HPA (CPU target) failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test HPA enabled with both CPU and memory targets
echo "Running helm template with HPA enabled (CPU + memory targets)..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set autoscaling.enabled=true \
    --set autoscaling.targetCPUUtilizationPercentage=80 \
    --set autoscaling.targetMemoryUtilizationPercentage=85 \
    --set env.DB_DRIVER=postgres \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.databaseUrl.existingSecret.name=test-db-secret 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'kind: HorizontalPodAutoscaler'; then
        echo "✗ HPA should be created when enabled" >&2
        exit 1
    fi
    # Count metrics - should be 2 (CPU and memory)
    METRICS_COUNT=$(echo "$TEMPLATE_OUTPUT" | grep -Ec 'name: (cpu|memory)' || true)
    if [ "$METRICS_COUNT" -ne 2 ]; then
        echo "✗ HPA should have both CPU and memory metrics (found: $METRICS_COUNT)" >&2
        exit 1
    fi
    echo "✓ helm template with HPA (CPU + memory) rendered successfully"
else
    echo "✗ helm template with HPA (CPU + memory) failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test Ingress and HPA enabled together
echo "Running helm template with both Ingress and HPA enabled..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set ingress.enabled=true \
    --set ingress.hosts[0].host=example.com \
    --set ingress.hosts[0].paths[0].path=/ \
    --set autoscaling.enabled=true \
    --set env.DB_DRIVER=postgres \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.databaseUrl.existingSecret.name=test-db-secret 2>&1); then
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'kind: Ingress'; then
        echo "✗ Ingress should be created when enabled" >&2
        exit 1
    fi
    if ! echo "$TEMPLATE_OUTPUT" | grep -q 'kind: HorizontalPodAutoscaler'; then
        echo "✗ HPA should be created when enabled" >&2
        exit 1
    fi
    echo "✓ helm template with Ingress + HPA rendered successfully"
else
    echo "✗ helm template with Ingress + HPA failed" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
echo ""

# Test validation: HPA enabled without any target metrics (should fail)
echo "Testing validation: HPA enabled without target metrics..."
if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" \
    --set image.repository=test-repo \
    --set image.tag=test-tag \
    --set autoscaling.enabled=true \
    --set autoscaling.targetCPUUtilizationPercentage=null \
    --set autoscaling.targetMemoryUtilizationPercentage=null \
    --set env.DB_DRIVER=postgres \
    --set secrets.managementToken.existingSecret.name=test-secret \
    --set secrets.databaseUrl.existingSecret.name=test-db-secret 2>&1); then
    echo "✗ Validation should have failed for HPA without metrics" >&2
    exit 1
else
    if echo "$TEMPLATE_OUTPUT" | grep -q "no target metrics are configured"; then
        echo "✓ Validation correctly rejected HPA without target metrics"
    else
        echo "✗ Unexpected error message" >&2
        echo "$TEMPLATE_OUTPUT" >&2
        exit 1
    fi
fi
echo ""

# Test ENABLE_PROJECT_METRICS and the check of the ingress paths.
# $1 is the expected value of the variable, "unset", or "refused:<path>". The other arguments go to helm.
expect_project_metrics() {
    local want=$1 got
    shift
    if TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" "$@" 2>&1); then
        got=$(echo "$TEMPLATE_OUTPUT" | grep -A1 'name: ENABLE_PROJECT_METRICS' | sed -n 's/.*value: "\(.*\)"/\1/p' || true)
        got=${got:-unset}
    elif echo "$TEMPLATE_OUTPUT" | grep -F "ingress path \"${want#refused:}\" publishes the metrics page" |
        grep -F "for example /v1 and /health" | grep -qF 'set env.ENABLE_PROJECT_METRICS to "false"'; then
        got=$want
    else
        got=$TEMPLATE_OUTPUT
    fi
    if [ "$got" != "$want" ]; then
        echo "✗ Project metrics with '$*': expected ${want}, got ${got}" >&2
        exit 1
    fi
    echo "✓ ${want}: $*"
}
echo "Testing the switch of the project metrics and the ingress check..."
METRICS_ON=(--set metrics.enabled=true)
WITH_INGRESS=(--set metrics.enabled=true --set ingress.enabled=true)
FIRST_PATH='ingress.hosts[0].paths[0]'
expect_project_metrics unset
expect_project_metrics true "${METRICS_ON[@]}"
expect_project_metrics false "${METRICS_ON[@]}" --set env.ENABLE_PROJECT_METRICS=false
expect_project_metrics true --set-string env.ENABLE_PROJECT_METRICS=true
expect_project_metrics unset --set ingress.enabled=true
# The default path is / with the type Prefix
expect_project_metrics refused:/ "${WITH_INGRESS[@]}"
expect_project_metrics refused:/ --set ingress.enabled=true --set-string env.ENABLE_PROJECT_METRICS=1
# A template reads each non-empty string as true, so the deployment turns the switch on
expect_project_metrics refused:/ --set ingress.enabled=true --set-string metrics.enabled=false
expect_project_metrics false "${WITH_INGRESS[@]}" --set-string env.ENABLE_PROJECT_METRICS=false
expect_project_metrics true "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=/v1" --set 'ingress.hosts[0].paths[1].path=/health'
expect_project_metrics refused:/ "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=/v1" --set 'ingress.hosts[0].paths[1].path=/'
expect_project_metrics refused:/ "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=/v1" --set 'ingress.hosts[1].paths[0].path=/'
# null is a path without a type
for PATH_TYPE in Prefix ImplementationSpecific null; do
    for PUBLISHED in / /metrics /metrics/ /metrics/prometheus; do
        expect_project_metrics "refused:${PUBLISHED}" "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=${PUBLISHED}" --set "${FIRST_PATH}.pathType=${PATH_TYPE}"
    done
    for OTHER in /met /v1; do
        expect_project_metrics true "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=${OTHER}" --set "${FIRST_PATH}.pathType=${PATH_TYPE}"
    done
done
# Exact
expect_project_metrics true "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=/" --set "${FIRST_PATH}.pathType=Exact"
expect_project_metrics true "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=/metrics" --set "${FIRST_PATH}.pathType=Exact"
expect_project_metrics refused:/metrics/prometheus "${WITH_INGRESS[@]}" --set "${FIRST_PATH}.path=/metrics/prometheus" --set "${FIRST_PATH}.pathType=Exact"
# Another METRICS_PATH
expect_project_metrics true "${WITH_INGRESS[@]}" --set env.METRICS_PATH=/internal/stats --set "${FIRST_PATH}.path=/metrics"
expect_project_metrics refused:/internal "${WITH_INGRESS[@]}" --set env.METRICS_PATH=/internal/stats --set "${FIRST_PATH}.path=/internal"
echo ""

# Test MODEL_PRICES. $1 is the expected YAML value of the variable, or empty. The other arguments go to helm.
expect_model_prices() {
    local want=$1 got
    shift
    TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" "$@" 2>&1)
    got=$(echo "$TEMPLATE_OUTPUT" | grep -A1 'name: MODEL_PRICES' | sed -n 's/.*value: //p' || true)
    if [ "$got" != "$want" ]; then
        echo "✗ Model prices with '$*': expected '${want}', got '${got}'" >&2
        exit 1
    fi
    echo "✓ Model prices '${want}': $*"
}
echo "Testing the model prices..."
MODEL_PRICES=(--set-json 'metrics.modelPrices={"gpt-6-luna":{"input":0.10,"output":2}}')
expect_model_prices ''
expect_model_prices '"{\"gpt-6-luna\":{\"input\":0.1,\"output\":2}}"' "${MODEL_PRICES[@]}"
expect_model_prices '"{}"' "${MODEL_PRICES[@]}" --set-string 'env.MODEL_PRICES=\{\}'
echo ""

echo "Testing the monitoring example..."
# The ingress is on, so that the ingress check sees the paths of the example.
if ! TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" -f "${CHART_DIR}/examples/values-monitoring.yaml" \
    --set ingress.enabled=true 2>&1); then
    echo "✗ The monitoring example does not render" >&2
    echo "$TEMPLATE_OUTPUT" >&2
    exit 1
fi
for EXPECTED in 'kind: ServiceMonitor' 'kind: PrometheusRule' '  llm-proxy.json: |-' 'path: /v1'; do
    if ! grep -qF -- "$EXPECTED" <<< "$TEMPLATE_OUTPUT"; then
        echo "✗ The monitoring example has no '${EXPECTED}'" >&2
        exit 1
    fi
done
if [ "$(echo "$TEMPLATE_OUTPUT" | grep -c 'release: kube-prometheus-stack')" -ne 2 ]; then
    echo "✗ The ServiceMonitor and the PrometheusRule need the label 'release'" >&2
    exit 1
fi
# Helm must not evaluate the templates of the alert annotations.
if ! helm template test-release "${CHART_DIR}" -f "${CHART_DIR}/examples/values-monitoring.yaml" \
    --show-only templates/prometheusrule.yaml | sed '1,/^spec:$/d; s/^  //' | diff -B "${CHART_DIR}/rules/llm-proxy.yaml" -; then
    echo "✗ The PrometheusRule differs from rules/llm-proxy.yaml" >&2
    exit 1
fi
for OFF in '--set=metrics.enabled=true' '--set=metrics.prometheusRule.enabled=true'; do
    TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" "$OFF")
    if grep -q 'kind: PrometheusRule' <<< "$TEMPLATE_OUTPUT"; then
        echo "✗ The chart renders a PrometheusRule with only ${OFF}" >&2
        exit 1
    fi
done
echo "✓ The monitoring example renders the ServiceMonitor, the dashboard and the unchanged rules"
echo ""

# Test the startup probe. $1 is the expected text, or empty. The other arguments go to helm.
expect_startup_probe() {
    local want=$1 got
    shift
    TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" "$@" 2>&1)
    got=$(echo "$TEMPLATE_OUTPUT" | grep -A6 'startupProbe:' | xargs || true)
    if [ "$got" != "$want" ]; then
        echo "✗ Startup probe with '$*': expected '${want}', got '${got}'" >&2
        exit 1
    fi
    echo "✓ Startup probe '${want}': $*"
}
echo "Testing the startup probe..."
expect_startup_probe 'startupProbe: failureThreshold: 60 httpGet: path: /live port: http periodSeconds: 10 timeoutSeconds: 5'
expect_startup_probe '' --set startupProbe=null
echo ""

# Test the trace settings. $1 is the expected list of all OTEL_ variables. The other arguments go to helm.
expect_otel_env() {
    local want=$1 got
    shift
    TEMPLATE_OUTPUT=$(helm template test-release "${CHART_DIR}" --show-only templates/deployment.yaml "$@" 2>&1)
    # Each entry begins with "- name:". A secret reference has four more lines.
    got=$(awk '/- name: /{on=/- name: OTEL_/} /volumeMounts:/{on=0} on' <<< "$TEMPLATE_OUTPUT" | xargs)
    if [ "$got" != "$want" ]; then
        echo "✗ Trace settings with '$*': expected '${want}', got '${got}'" >&2
        exit 1
    fi
    if ! grep -qx '      terminationGracePeriodSeconds: 45' <<< "$TEMPLATE_OUTPUT"; then
        echo "✗ The grace period with '$*' is not 45 seconds" >&2
        exit 1
    fi
    echo "✓ Trace settings '${want}': $*"
}
echo "Testing the trace settings..."
OTEL_ON=(--set otel.endpoint=http://collector:4318)
OTEL_SECRET=(--set otel.headers.existingSecret.name=otel-headers)
OTEL_ENDPOINT='- name: OTEL_EXPORTER_OTLP_ENDPOINT value: http://collector:4318'
OTEL_NAME='- name: OTEL_SERVICE_NAME value: test-release-llm-proxy'
OTEL_SAMPLER='- name: OTEL_TRACES_SAMPLER value: always_on'
OTEL_HEADERS='- name: OTEL_EXPORTER_OTLP_HEADERS valueFrom: secretKeyRef: name: otel-headers key:'
expect_otel_env ''
expect_otel_env '' "${OTEL_SECRET[@]}"
expect_otel_env '' --set otel=null
expect_otel_env "$OTEL_ENDPOINT $OTEL_NAME $OTEL_SAMPLER" "${OTEL_ON[@]}"
expect_otel_env "$OTEL_ENDPOINT $OTEL_NAME $OTEL_SAMPLER $OTEL_HEADERS OTEL_EXPORTER_OTLP_HEADERS" "${OTEL_ON[@]}" "${OTEL_SECRET[@]}"
expect_otel_env "$OTEL_ENDPOINT $OTEL_NAME $OTEL_SAMPLER $OTEL_HEADERS auth" "${OTEL_ON[@]}" "${OTEL_SECRET[@]}" \
    --set otel.headers.existingSecret.key=auth
# Missing values, for example with --reuse-values
expect_otel_env "$OTEL_ENDPOINT $OTEL_NAME $OTEL_SAMPLER" "${OTEL_ON[@]}" --set otel.headers=null
expect_otel_env "$OTEL_ENDPOINT $OTEL_NAME $OTEL_SAMPLER $OTEL_HEADERS OTEL_EXPORTER_OTLP_HEADERS" "${OTEL_ON[@]}" "${OTEL_SECRET[@]}" \
    --set otel.headers.existingSecret.key=null
# A variable in env comes first and appears once.
expect_otel_env "- name: OTEL_TRACES_SAMPLER value: traceidratio $OTEL_ENDPOINT $OTEL_NAME" "${OTEL_ON[@]}" \
    --set env.OTEL_TRACES_SAMPLER=traceidratio
expect_otel_env '- name: OTEL_EXPORTER_OTLP_ENDPOINT value: http://own:4318 - name: OTEL_EXPORTER_OTLP_HEADERS value: a=b - name: OTEL_SERVICE_NAME value: own '"$OTEL_SAMPLER" \
    "${OTEL_ON[@]}" "${OTEL_SECRET[@]}" --set env.OTEL_EXPORTER_OTLP_ENDPOINT=http://own:4318 --set env.OTEL_EXPORTER_OTLP_HEADERS=a=b \
    --set env.OTEL_SERVICE_NAME=own
echo ""

# Clean up mock chart if we created it
if [ "$MOCK_CREATED" = true ]; then
    echo "Cleaning up mock postgresql subchart..."
    rm -rf "${MOCK_CHART_DIR}"
    echo "✓ Mock postgresql subchart removed"
    echo ""
fi

echo "✅ All Helm chart validations passed!"
