### Changed

- Breaking: the provider no longer receives `traceparent`, `tracestate` and `baggage`. An upstream gateway cannot continue the trace, see [API Security](docs/deployment/security.md#api-security) (#58)
