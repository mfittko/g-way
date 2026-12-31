### Added

- The Grafana dashboard adds up all replicas and shows usage and estimated cost by project and model, latency by model, errors by status, and refused requests by project (#57)
- Helm `metrics.prometheusRule.enabled` creates two alerts, see [Monitoring](docs/deployment/helm.md#monitoring) (#57)
- With `ENABLE_PROJECT_METRICS=true`, the metrics page also shows the name of each project (#57)
- The dashboard supports Grafana 12.3.0 and Prometheus 3.8.1 or newer (#57)
