### Added

- `REDIS_PASSWORD`, `REDIS_USERNAME` and `REDIS_TLS` protect the Redis connection of the proxy and the dispatcher (#37)
- Breaking: if `REDIS_USERNAME` or `REDIS_TLS` is already set, it now has an effect, see [the settings](docs/getting-started/configuration.md#event-bus-and-instrumentation) (#37)
- Breaking: a login inside `REDIS_ADDR` no longer works for the Redis cache. Move the login to `REDIS_PASSWORD` or `REDIS_CACHE_URL` (#37)
- Before you set a password in Redis, replace a Helm secret that ends with a line break, see [Protect Redis](docs/deployment/helm.md#protect-redis) (#37)
- With an invalid `REDIS_DB`, the Redis cache uses database 0 instead of the memory of the process (#37)
