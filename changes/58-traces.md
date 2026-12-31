### Added

- The proxy sends [traces](docs/observability/instrumentation.md#traces) over OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` or Helm `otel.endpoint` is set (#58)
- With traces on, log lines of `/v1/` requests with a `request_id` also have the `trace_id` (#58)
- A pod of the proxy can take 40 seconds to stop instead of 30, so that the last traces arrive (#58)
