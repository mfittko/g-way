---
title: Kubernetes / Helm
parent: Deployment
nav_order: 2
---

# Kubernetes Deployment with Helm

**Status**: Available  
**Chart Location**: [`deploy/helm/llm-proxy`](../../deploy/helm/llm-proxy/)

---

## Overview

Deploy LLM Proxy to Kubernetes using the official Helm chart. The chart supports:

- **SQLite** for single-instance deployments (development/testing)
- **PostgreSQL** for production (external or in-cluster)
- **MySQL** for existing installations up to v0.6.0 (external or in-cluster)
- **Redis** for event bus and caching (external)
- **Ingress** for external access with TLS
- **Horizontal Pod Autoscaler (HPA)** for automatic scaling
- **Dispatcher** for async event forwarding to observability platforms

### When to Use Helm

Choose Helm deployment when:
- You already have Kubernetes infrastructure
- You need fine-grained control over deployment configuration
- You want to integrate with existing K8s tooling (Ingress, HPA, service mesh)
- You need multi-region or multi-cluster deployments

For AWS-native deployments without existing K8s infrastructure, consider [AWS ECS](aws-ecs-cdk.md) instead.

---

## Prerequisites

- **Kubernetes 1.19+** cluster
- **Helm 3.0+** installed
- **kubectl** configured to access your cluster
- Container registry with the LLM Proxy image

---

## Quick Start Scenarios

> **Note on chart path**: These examples use the local chart path `deploy/helm/llm-proxy`, which requires the repository to be checked out. If you prefer to install from the published OCI registry, replace `deploy/helm/llm-proxy` with `oci://ghcr.io/mfittko/charts/llm-proxy --version <version>` in the `helm install` commands below.

### 1. SQLite (Single Instance, Development)

Minimal deployment for development or testing:

```bash
# Create management token secret
kubectl create secret generic llm-proxy-secrets \
  --from-literal=MANAGEMENT_TOKEN="$(openssl rand -base64 32)"

# Deploy with SQLite
helm install llm-proxy deploy/helm/llm-proxy \
  --set image.repository=your-registry/llm-proxy \
  --set image.tag=1.0.0 \
  --set secrets.managementToken.existingSecret.name=llm-proxy-secrets
```

**Note**: SQLite is the default database. Not suitable for multi-replica deployments.

### 2. PostgreSQL (External, Production)

Production deployment with external PostgreSQL:

```bash
# Create secrets
kubectl create secret generic llm-proxy-secrets \
  --from-literal=MANAGEMENT_TOKEN="$(openssl rand -base64 32)"

# NOTE: Replace USER and PASSWORD with your actual DB credentials; never commit real secrets
kubectl create secret generic llm-proxy-db \
  --from-literal=DATABASE_URL="postgres://USER:PASSWORD@postgres.example.com:5432/llmproxy?sslmode=verify-full"

# Deploy with external PostgreSQL
helm install llm-proxy deploy/helm/llm-proxy \
  --set image.repository=your-registry/llm-proxy \
  --set image.tag=1.0.0 \
  --set secrets.managementToken.existingSecret.name=llm-proxy-secrets \
  --set secrets.databaseUrl.existingSecret.name=llm-proxy-db \
  --set env.DB_DRIVER=postgres
```

**Important**: If building images yourself, ensure PostgreSQL support is enabled:
```bash
docker build --build-arg POSTGRES_SUPPORT=true -t your-registry/llm-proxy:1.0.0 .
```
Pre-built images from `ghcr.io/mfittko/gway` include PostgreSQL support by default.

**⚠️ Production HA Note**: For high-availability deployments, use an external managed PostgreSQL service (Aurora, RDS, Cloud SQL, Azure Database). The in-cluster PostgreSQL option is for development/testing only and does not provide HA or automatic failover.

### 2b. MySQL (External, Production)

> **v0.6.0 is the last version with MySQL.** Use PostgreSQL for a new installation. For an existing one, see [Move From MySQL to PostgreSQL](../database/mysql-to-postgresql.md).

Production deployment with external MySQL:

```bash
# Create secrets
kubectl create secret generic llm-proxy-secrets \
  --from-literal=MANAGEMENT_TOKEN="$(openssl rand -base64 32)"

# NOTE: Replace USER and PASSWORD with your actual DB credentials; never commit real secrets
kubectl create secret generic llm-proxy-db \
  --from-literal=DATABASE_URL="USER:PASSWORD@tcp(mysql.example.com:3306)/llmproxy?parseTime=true&tls=true"

# Deploy with external MySQL
helm install llm-proxy deploy/helm/llm-proxy \
  --set image.repository=your-registry/llm-proxy \
  --set image.tag=0.6.0 \
  --set secrets.managementToken.existingSecret.name=llm-proxy-secrets \
  --set secrets.databaseUrl.existingSecret.name=llm-proxy-db \
  --set env.DB_DRIVER=mysql
```

**Important**: If building images yourself, ensure MySQL support is enabled:
```bash
docker build --build-arg MYSQL_SUPPORT=true -t your-registry/llm-proxy:0.6.0 .
```
Pre-built images from `ghcr.io/mfittko/gway` include MySQL support by default.

**⚠️ Production HA Note**: For high-availability deployments, use an external managed MySQL service (Aurora MySQL, RDS MySQL, Cloud SQL MySQL, Azure Database for MySQL). The in-cluster MySQL option is for development/testing only and does not provide HA or automatic failover.

### 3. External Redis (Multi-Instance)

Deploy with Redis for event bus and caching:

```bash
# Create secrets
kubectl create secret generic llm-proxy-secrets \
  --from-literal=MANAGEMENT_TOKEN="$(openssl rand -base64 32)"

# NOTE: Replace USER and PASSWORD with your actual DB credentials; never commit real secrets
kubectl create secret generic llm-proxy-db \
  --from-literal=DATABASE_URL="postgres://USER:PASSWORD@postgres.example.com:5432/llmproxy?sslmode=verify-full"

# Create a secret with a new Redis password, and set the same password in Redis
# For the steps or an existing password, see "Protect Redis" below
openssl rand -hex 32 | tr -d '\n' | kubectl create secret generic redis-password --from-file=REDIS_PASSWORD=/dev/stdin

# Deploy with Redis
helm install llm-proxy deploy/helm/llm-proxy \
  --set image.repository=your-registry/llm-proxy \
  --set image.tag=1.0.0 \
  --set secrets.managementToken.existingSecret.name=llm-proxy-secrets \
  --set secrets.databaseUrl.existingSecret.name=llm-proxy-db \
  --set env.DB_DRIVER=postgres \
  --set redis.external.addr="redis.example.com:6379" \
  --set redis.external.password.existingSecret.name=redis-password \
  --set env.LLM_PROXY_EVENT_BUS="redis-streams" \
  --set replicaCount=3
```

**Note**: Redis is required for multi-instance deployments. The in-memory event bus only works with a single replica.

### 4. Ingress + TLS (External Access)

Expose the service via Ingress with automatic TLS:

```bash
helm install llm-proxy deploy/helm/llm-proxy \
  --set image.repository=your-registry/llm-proxy \
  --set image.tag=1.0.0 \
  --set secrets.managementToken.existingSecret.name=llm-proxy-secrets \
  --set secrets.databaseUrl.existingSecret.name=llm-proxy-db \
  --set env.DB_DRIVER=postgres \
  --set ingress.enabled=true \
  --set ingress.className=nginx \
  --set 'ingress.annotations.cert-manager\.io/cluster-issuer=letsencrypt-prod' \
  --set ingress.hosts[0].host=api.example.com \
  --set ingress.hosts[0].paths[0].path=/v1 \
  --set ingress.hosts[0].paths[0].pathType=Prefix \
  --set ingress.hosts[0].paths[1].path=/health \
  --set ingress.hosts[0].paths[1].pathType=Exact \
  --set ingress.tls[0].secretName=llm-proxy-tls \
  --set ingress.tls[0].hosts[0]=api.example.com
```

The example publishes only `/v1` and `/health`. The path `/` would also publish the page `/metrics`, which has no login. Add `/enroll` only for [client enrollment](../guides/token-management.md#client-app-enrollment), and `/manage` only for management from outside the cluster.

**Prerequisites**:
- NGINX Ingress Controller (or another Ingress controller) installed
- cert-manager for automatic TLS certificate management (optional)

### 5. Autoscaling (HPA)

Enable Horizontal Pod Autoscaler for automatic scaling:

```bash
helm install llm-proxy deploy/helm/llm-proxy \
  --set image.repository=your-registry/llm-proxy \
  --set image.tag=1.0.0 \
  --set secrets.managementToken.existingSecret.name=llm-proxy-secrets \
  --set secrets.databaseUrl.existingSecret.name=llm-proxy-db \
  --set env.DB_DRIVER=postgres \
  --set autoscaling.enabled=true \
  --set autoscaling.minReplicas=2 \
  --set autoscaling.maxReplicas=20 \
  --set autoscaling.targetCPUUtilizationPercentage=75
```

**Prerequisites**:
- metrics-server installed in your cluster
- Resource requests properly configured (CPU/memory)
- PostgreSQL database (SQLite does not support multi-replica)

**Note**: When HPA is enabled, the `replicaCount` value is ignored.

---

## Production Values File

For production deployments, use a `values.yaml` file:

```yaml
# production-values.yaml
image:
  repository: your-registry/llm-proxy
  tag: 1.0.0

secrets:
  managementToken:
    existingSecret:
      name: llm-proxy-secrets
  databaseUrl:
    existingSecret:
      name: llm-proxy-db

env:
  DB_DRIVER: postgres
  LOG_LEVEL: info
  LOG_FORMAT: json
  ENABLE_METRICS: "true"
  LLM_PROXY_EVENT_BUS: redis-streams

redis:
  external:
    addr: "redis.example.com:6379"
    db: 0
    password:
      existingSecret:
        name: redis-password

ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: letsencrypt-prod
  hosts:
    - host: api.example.com
      # Do not publish "/", see "Ingress + TLS (External Access)".
      paths:
        - path: /v1
          pathType: Prefix
        - path: /health
          pathType: Exact
  tls:
    - secretName: llm-proxy-tls
      hosts:
        - api.example.com

autoscaling:
  enabled: true
  minReplicas: 2
  maxReplicas: 20
  targetCPUUtilizationPercentage: 75

resources:
  requests:
    cpu: 200m
    memory: 256Mi
  limits:
    cpu: 2000m
    memory: 1Gi
```

Deploy with the values file:

```bash
helm install llm-proxy deploy/helm/llm-proxy -f production-values.yaml
```

---

## Dispatcher (Event Forwarding)

The optional dispatcher component forwards events to observability platforms:

```bash
# Create dispatcher API key secret
kubectl create secret generic dispatcher-secrets \
  --from-literal=DISPATCHER_API_KEY="your-lunary-api-key"

# Deploy with dispatcher for Lunary integration
helm install llm-proxy deploy/helm/llm-proxy \
  --set image.repository=your-registry/llm-proxy \
  --set image.tag=1.0.0 \
  --set secrets.managementToken.existingSecret.name=llm-proxy-secrets \
  --set redis.external.addr="redis.example.com:6379" \
  --set env.LLM_PROXY_EVENT_BUS="redis-streams" \
  --set dispatcher.enabled=true \
  --set dispatcher.service="lunary" \
  --set dispatcher.apiKey.existingSecret.name="dispatcher-secrets" \
  --set dispatcher.apiKey.existingSecret.key="DISPATCHER_API_KEY"
```

**Supported backends**:
- `file` - Write events to JSONL file (with PersistentVolumeClaim)
- `lunary` - Forward to Lunary.ai for LLM observability
- `helicone` - Forward to Helicone for LLM analytics

**Important**: Dispatcher requires Redis 7.0 or newer. It cannot be used with the in-memory event bus.

---

## Protect Redis

The proxy and the dispatcher log in to Redis with the password from `redis.external.password.existingSecret`. Set the name of an ACL user in `env.REDIS_USERNAME`, and turn on TLS with `env.REDIS_TLS`. The chart passes both to the proxy and the dispatcher. If you set `env.REDIS_CACHE_URL`, put the login and the scheme `rediss://` for the cache into this URL.

In a running installation, first update the image and the chart to a version that knows `REDIS_TLS`. An older image ignores the settings. Set passwords and users in the configuration file or the ACL file of Redis, or in the settings of the provider, and not in a command line. If Redis has no storage, its restart loses the events that wait.

### Password for the Default User

1. Create the secret. If it came from an earlier version of this guide, it ends with a line break, and Redis refuses it with `WRONGPASS`. Delete it first with `kubectl delete secret redis-password`.

   ```bash
   # A new password
   openssl rand -hex 32 | tr -d '\n' | kubectl create secret generic redis-password --from-file=REDIS_PASSWORD=/dev/stdin
   ```

   ```bash
   # The password of an existing Redis. The input is not visible. Enter this line alone.
   IFS= read -rs REDIS_PASSWORD
   ```

   ```bash
   printf '%s' "$REDIS_PASSWORD" | kubectl create secret generic redis-password --from-file=REDIS_PASSWORD=/dev/stdin
   unset REDIS_PASSWORD
   ```

2. Set `redis.external.password.existingSecret.name`. Restart the proxy and the dispatcher, and wait until all pods are new. Redis 6.2 or newer without a password accepts the login.
3. Set the same password in Redis. This command shows it: `kubectl get secret redis-password -o jsonpath='{.data.REDIS_PASSWORD}' | base64 --decode`.

### Own User

1. Create the user with its password in Redis. It needs access to the stream `llm-proxy-events` and to the cache keys `llmproxy:cache:*`. The default user stays active.
2. Create a second secret with another name for the password of this user. Then set `env.REDIS_USERNAME` and `redis.external.password.existingSecret.name` in one `helm upgrade`, and wait until all pods are new.
3. Protect or turn off the default user.

### TLS

The proxy and the dispatcher check the certificate and the host name. The certificate must come from an authority that the image trusts.

1. Open a TLS port in Redis next to the port without TLS.
2. Set `redis.external.addr` to the TLS port and `env.REDIS_TLS` to `"true"`, and wait until all pods are new.
3. Close the port without TLS.

---

## Monitoring

The chart brings a Grafana dashboard and two alert rules. The dashboard shows usage and estimated cost by project and model, latency by model, errors by status, and refused requests by project. The alert rules report a high error share and a project that the provider refuses. The oldest supported versions are Prometheus 3.8.1 and Grafana 12.3.0.

The metrics page has no login and shows project IDs, project names and model names. If the ingress of the chart publishes the page, the chart [refuses to render](https://github.com/mfittko/gway/blob/main/deploy/helm/llm-proxy/README.md#project-metrics-and-the-ingress-check). Publish only the needed paths, for example `/v1` and `/health`.

### With the kube-prometheus-stack

1. Turn on the feature flag in the values of the kube-prometheus-stack:

   ```yaml
   prometheus:
     prometheusSpec:
       enableFeatures:
         - created-timestamp-zero-ingestion
   ```

   Without the flag, Prometheus misses everything that a new series counted before its first scrape. A short job can then cost money and show 0.

2. Copy [`examples/values-monitoring.yaml`](https://github.com/mfittko/gway/blob/main/deploy/helm/llm-proxy/examples/values-monitoring.yaml) and set both `release` labels to the name of your Helm release of the kube-prometheus-stack. By default, its Prometheus ignores a ServiceMonitor and a PrometheusRule without this label.

   ```yaml
   metrics:
     enabled: true
     serviceMonitor:
       enabled: true
       labels:
         release: kube-prometheus-stack
     prometheusRule:
       enabled: true
       labels:
         release: kube-prometheus-stack
     grafanaDashboard:
       enabled: true
   ```

3. If your own values set `ingress.hosts`, publish only the needed paths there, for example `/v1` and `/health`. The list in your own values replaces the list of the example. The chart refuses the path `/`.

4. Put the file before your own values, so that your own values win:

   ```bash
   helm upgrade llm-proxy deploy/helm/llm-proxy -f values-monitoring.yaml -f production-values.yaml
   ```

### Without the Prometheus Operator

1. Set `metrics.enabled=true`. The service then has the `prometheus.io` annotations. Prometheus needs one target for each pod. With more than one replica, the address of the service as the target gives wrong numbers. If your Prometheus does not yet scrape each pod of an annotated service, add the scrape configuration of [Example 16](https://github.com/mfittko/gway/blob/main/deploy/helm/llm-proxy/EXAMPLES.md#example-16-vanilla-prometheus-with-annotations).
2. Start Prometheus with `--enable-feature=created-timestamp-zero-ingestion`.
3. Copy [`rules/llm-proxy.yaml`](https://github.com/mfittko/gway/blob/main/deploy/helm/llm-proxy/rules/llm-proxy.yaml) to your Prometheus server and add its path to `rule_files`.
4. [Import the dashboard](https://github.com/mfittko/gway/blob/main/deploy/helm/llm-proxy/dashboards/README.md#importing-the-dashboard) into Grafana.

### Alerts

Both rules need `ENABLE_PROJECT_METRICS=true`, which `metrics.enabled` sets.

| Alert | Condition |
|-------|-----------|
| `LLMProxyErrors` | For 10 minutes, more than 10 percent of the requests have a 5xx status or end in the middle of the answer, with more than 5 such requests in 5 minutes. It fires for each namespace and job. |
| `LLMProxyProviderRefusesProject` | The provider answers more than half of the requests of one project with 401, 403 or 429, with more than 5 such requests in 15 minutes. Check the API key, the quota and the rate limit of the project at the provider. |

### Traces

The proxy can send traces to any collector that accepts OTLP over HTTP. The chart installs no collector.

1. If the collector needs a login, create a Secret with the headers in the form `name=value,name=value`. A space in a value is `%20`.

   ```bash
   kubectl create secret generic otel-headers \
     --from-literal=OTEL_EXPORTER_OTLP_HEADERS='authorization=Basic%20<credentials>'
   ```

2. Set the address with its scheme. Leave out `headers` if the collector needs no login.

   ```yaml
   otel:
     endpoint: http://otel-collector.monitoring:4318
     headers:
       existingSecret:
         name: otel-headers
   ```

3. With `otel.endpoint`, the chart sets `OTEL_TRACES_SAMPLER` to `always_on`, so each request has a trace. To keep fewer traces, set the sampler in `env`:

   ```yaml
   env:
     OTEL_TRACES_SAMPLER: traceidratio
     OTEL_TRACES_SAMPLER_ARG: "0.1"
   ```

[Traces](../observability/instrumentation.md#traces) describes the spans, all variables and the link from a log line to a trace in Grafana.

A pod of the proxy has 45 seconds to stop: 30 seconds for the running requests, 5 seconds for the last usage counts and 5 seconds for the last traces.

---

## Verification

After deployment, verify the installation:

```bash
# Check pod status
kubectl get pods -l app.kubernetes.io/name=llm-proxy

# Check service
kubectl get svc -l app.kubernetes.io/name=llm-proxy

# View logs
kubectl logs -l app.kubernetes.io/name=llm-proxy

# Test health endpoints
kubectl port-forward svc/llm-proxy 8080:8080
curl http://localhost:8080/live
curl http://localhost:8080/ready
```

For Ingress deployments:

```bash
# Check Ingress status
kubectl get ingress

# Test external access (after DNS is configured)
curl https://api.example.com/health
```

---

## Upgrading

Upgrade an existing deployment:

```bash
# Upgrade with new image version (needs Helm 3.14 or later)
helm upgrade llm-proxy deploy/helm/llm-proxy \
  --reset-then-reuse-values \
  --set image.tag=1.1.0

# Upgrade with new values file
helm upgrade llm-proxy deploy/helm/llm-proxy -f production-values.yaml
```

---

## Uninstalling

```bash
# Uninstall the release
helm uninstall llm-proxy

# Optionally, delete secrets
kubectl delete secret llm-proxy-secrets llm-proxy-db redis-password
```

---

## Complete Documentation

For comprehensive documentation, see:

- **[Helm Chart README](../../deploy/helm/llm-proxy/README.md)** - Full configuration reference
- **[Helm Chart Examples](../../deploy/helm/llm-proxy/EXAMPLES.md)** - Additional deployment examples
- **[values.yaml](../../deploy/helm/llm-proxy/values.yaml)** - All configurable values

The chart-local documentation includes:
- Detailed configuration for all components
- Security best practices
- Secret management strategies
- Health check configuration
- Resource limits and requests
- PostgreSQL subchart configuration (in-cluster development)
- Advanced dispatcher scenarios
- Troubleshooting guides

---

## Comparison: Helm vs AWS ECS

| Factor | Helm / Kubernetes | AWS ECS |
|--------|------------------|---------|
| **Infrastructure** | Requires existing K8s cluster | AWS-native, no K8s needed |
| **Cost** | Depends on cluster setup | ~$130/mo for low traffic |
| **Complexity** | Higher (K8s knowledge required) | Lower (managed service) |
| **Portability** | Multi-cloud, on-premise | AWS only |
| **Tooling** | Rich K8s ecosystem | AWS-native tools |
| **Scaling** | HPA, cluster autoscaler | ECS auto-scaling |
| **Best For** | Existing K8s infrastructure | AWS-first deployments |

**Recommendation**:
- **Choose Helm** if you already have Kubernetes infrastructure or need multi-cloud portability
- **Choose AWS ECS** for AWS-native deployments without existing K8s infrastructure

See the [AWS ECS Architecture Guide](aws-ecs-cdk.md) for AWS-specific deployment.

---

## See Also

- [Performance Tuning](performance.md) - Optimization and resource planning
- [Security Best Practices](security.md) - Production security guidelines
- [Configuration Reference](../getting-started/configuration.md) - Environment variables and settings
- [Token Management](../guides/token-management.md) - API token configuration
