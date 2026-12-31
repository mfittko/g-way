### Changed

- Kubernetes restarts a container during a database migration only after 10 minutes, not after 70 to 100 seconds (#94)
- Breaking: if your `livenessProbe` is removed or allows a start above 10 minutes, set `startupProbe`, see [Health Checks](deploy/helm/llm-proxy/README.md#health-checks) (#94)
