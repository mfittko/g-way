### Added

- The Grafana dashboard shows usage, estimated cost, latency and errors by project and model, and it adds up all replicas (#57)
- Helm `metrics.prometheusRule.enabled` creates two alerts, see [Monitoring](docs/deployment/helm.md#monitoring) (#57)
- With `ENABLE_PROJECT_METRICS=true`, the metrics page also shows the name of each project (#57)
- The dashboard supports Grafana 12.3.0 and Prometheus 3.8.1 or newer (#57)
