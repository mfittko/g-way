# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Common Changelog](https://common-changelog.org/).

New entries go to a file in [`changes/`](changes/README.md). A release moves them into this file. The versions v0.1.2, v0.1.3 and v0.1.4 have no entries.

---

## v0.7.0 (January 02, 2027)

### Changed

- Breaking: MySQL is removed. With `DB_DRIVER=mysql`, the server does not start. First use v0.6.0 to [move the data to PostgreSQL](docs/database/mysql-to-postgresql.md) (#135)
- Breaking: the chart refuses MySQL values and changes nothing. In-cluster MySQL stays until you [move the data](docs/database/mysql-to-postgresql.md#in-cluster-mysql) (#135)
- Breaking: the build tag `mysql`, the build argument `MYSQL_SUPPORT`, the compose profile `mysql` and `make mysql-integration-test` are removed (#135)
- A pull request that adds, changes or deletes a migration also needs a decision record in `docs/decisions/` (#135)
- Breaking: with an unknown `DB_DRIVER` such as `postgresql` or `sqlite3`, the server and `gway migrate` stop. Until now they used the SQLite file. Set `postgres` or `sqlite` (#138)
- The admin UI, the command help, the Grafana dashboards, the alert text, the chart and the API description show the name gway (#152)
- Old dashboard links still open. Alert names, metric names, variables and the chart name stay the same (#152)
- Breaking: `gway openai chat` uses `gpt-6-luna` by default. Allow it in your own model list, or set `--model`. OpenAI shuts down `gpt-4.1-mini` on January 14, 2027 (#156)
- `gway openai chat` sends a temperature only if you set one, because newer models can refuse it. Until now it sent 0.7 (#156)
- `gway openai chat` sends `--max-tokens` as `max_completion_tokens`. The limit now includes reasoning tokens. A provider that knows only `max_tokens` can refuse it (#156)
- The tokens list of the admin UI shows the start of each token ID with a link to the token details, and it labels the request counts (#23)
- The projects list of the admin UI links each project name to its page (#23)
- The action icons in both lists have a name for screen readers that contains the token ID or the project (#23)
- The audit event of a project update lists `is_active` in `updated_fields` if the request contains it, also if the status stays the same (#44)

### Added

- Events have `incomplete: true` if the answer ended in the middle, also in Helicone and Lunary, see [Incomplete Answers](docs/observability/instrumentation.md#incomplete-answers) (#141)
- The built-in model list also allows GPT-5.6 Sol, Terra and Luna, GPT-6 Sol and Luna, GPT-6.1 Sol and Terra, and GPT-6.2 Sol. OpenAI shuts down GPT-4o and GPT-4.1 on January 14, 2027 (#154)

### Fixed

- SIGTERM ends a server at once during its start, for example while it waits for the migration lock. Until now it ignored the signal (#106)
- A provider answer that ends because the request body timed out has the metric status `broken` instead of `canceled` and counts as an error (#115)
- Reactivating a token in the admin UI keeps its request limit (#20)
- Saving an old edit page of a token, also after "Back" in the browser, no longer overwrites a request limit that another administrator set (#20)
- The admin UI says that a revoked token can be reactivated until it expires, and no longer says that tokens cannot be revoked individually (#20)
- The page links in the admin UI keep the project of a token list, the search and the filters of the audit events, and the page size (#21)
- The examples for a new token contain a complete request and the address from the new setting `ADMIN_UI_PROXY_URL`, see [Admin UI](docs/getting-started/configuration.md#admin-ui-configuration) (#22)
- The copy buttons of the admin UI also work on plain HTTP and say when a copy failed (#22)
- A reload after "Generate Token" no longer creates a second token (#22)
- Screen readers announce the name of the token field and of each copy button (#22)
- The admin UI confirms each saved, created or revoked project and token, and a revocation opens the same filtered tokens list again (#24)
- If the Management API does not answer, the admin UI always shows a page, and it says when a change can be complete (#24)
- Error pages of the admin UI name the reason and no longer show the internal address of the Management API (#24)
- The admin login no longer calls a token invalid when the Management API does not answer (#24)
- Messages in the admin UI no longer disappear after 5 seconds (#24)
- The submit button of an admin form works again after "Back" in the browser (#24)
- The admin UI shows an error if a redirect of `ADMIN_UI_API_BASE_URL` drops a change. Until now it could show a token as revoked that still worked (#24)
- The form for a new token in the admin UI offers all projects, not only the first 100 (#25)
- The form for a new token no longer selects an inactive project. It says that the project is inactive and links to its settings (#25)
- The button above the tokens of one project selects this project in the form for a new token (#25)
- Without a project, the form for a new token links to the form for a new project (#25)
- A search of the audit events without a match says so and links to all events (#25)
- Overlapping edits of a project change only their own fields, so a rename no longer restores an old provider key or undoes a deactivation (#44)
- Saving an old edit page of a project in the admin UI no longer changes the status that another administrator set (#44)
- After "Back" in the browser, the edit pages of projects and tokens show the current status, so a new status change is no longer dropped (#44)
- A project change that is saved but gets an error from the database applies to the next request of the same process (#44)

## v0.6.0 (January 01, 2027)

### Changed

- The image of a pull request has the tag `pr-<number>` in place of the branch name (#131)
- Breaking: `GET /manage/tokens` answers 400 to an empty `projectId` and to other parameters such as `project_id`, see [Query Parameters](docs/guides/token-management.md#query-parameters) (#132)
- v0.6.0 is the last version with MySQL. Before the next update, move your data, see [Move From MySQL to PostgreSQL](docs/database/mysql-to-postgresql.md) (#135)
- With MySQL, set the image tag to `0.6.0` until you move your data, because `latest` changes with each merge to `main` (#135)
- With `DB_DRIVER=mysql`, the server logs a warning at each start, because v0.6.0 is the last version with MySQL (#135)
- Breaking: each answer outside `/v1` has its own `X-Request-ID`. To find events by the ID of the client, use `search`, see [Request ID](docs/deployment/security.md#request-id-and-text-limits) (#41)
- Breaking: `start_time` and `end_time` of `/manage/audit` must be RFC 3339 times, see [Time Filters](docs/deployment/security.md#time-filters) (#41)
- Audit events cut long texts of a client, also in the audit file, see [the limits](docs/deployment/security.md#request-id-and-text-limits) (#41)
- The log entry `request started` has the `X-Request-ID` of the client in the field `client_request_id` (#41)
- A stop can take up to 45 seconds. The chart and Compose allow this. `docker run` needs `--stop-timeout 45`, see [Single Container](docs/getting-started/installation.md#single-container) (#41)
- Breaking: the client address and the headers of the admin UI count only from private addresses or `TRUSTED_PROXIES`, see [Client Address](docs/deployment/security.md#client-address) (#41)
- The server log has the client address of each [refused management token](docs/deployment/security.md#refused-management-tokens), also for a login in the admin UI (#41)
- Breaking: `/v1/` checks the token before path, method, parameters and origin, so a bad token gets 401, a used-up one 429, see [the order](docs/guides/api-configuration.md#order-of-the-checks) (#43)
- Breaking: a request of an inactive project gets 403 `project_inactive` also for a denied path, method, body or origin (#43)
- Requests that the proxy refuses for an inactive project, a failed project check or a failed read of the provider key publish no event (#43)
- A limited token of an inactive project gets 403 and an audit event for each request, because refused requests no longer use up its limit (#43)
- The metrics and traces show the project of a request with a denied path, method, model or origin (#43)
- After the update, the Redis cache starts empty, because its keys now contain the base URL (#43)
- New tokens hold 128 random bits. Replace older tokens if others could read your database, token lists or logs, see [the steps](docs/security/encryption.md#tokens-from-earlier-versions) (#48)
- With `ENCRYPTION_KEY`, the Management API and the admin UI show `****` in place of the token hash (#48)
- The dialogs that revoke or reactivate a token show the token ID and the project (#48)
- The log entry `token created` has the field `token_id` and no longer a part of the token (#48)

### Fixed

- Breaking: an empty `AUDIT_LOG_FILE` turns only the file off, and the events go to the database. To turn the audit off, set `AUDIT_ENABLED=false` (#124)
- Breaking: the server does not start with an empty `AUDIT_LOG_FILE` and `AUDIT_STORE_IN_DB=false`, see [Enabling and Disabling](docs/deployment/security.md#enabling-and-disabling) (#124)
- The time filters of `/manage/audit` work on PostgreSQL and MySQL (#41)
- Long or invalid texts of a client no longer keep an event out of the audit trail on PostgreSQL and MySQL (#41)
- Requests that finish during a shutdown keep their audit events, usage counts and cache counts (#41)
- The server log has the cause of a failed project check (#41)
- MySQL stores the audit events of denied and failed `/v1` requests. It refused them until now, and they are only in the audit file (#41)
- An audit event goes to the database also if the audit file cannot be written (#41)
- The audit trail has the address of the browser for each request of the admin UI, also without a reverse proxy (#41)
- A request without a valid token can no longer make the proxy read its body (#43)
- A refusal for an inactive project, a failed project check or a failed read of the provider key does not count against the limit of the token (#43)
- A Redis cache no longer returns answers of the old provider after a change of `base_url` (#43)
- The proxy publishes the event of a request whose provider answers with its own `X-PROXY-CACHE: hit` header (#43)
- The proxy publishes the event of a request whose answer ends in the middle, for example when the client leaves during a stream (#43)
- The file event log no longer estimates the tokens of a stream without `data: [DONE]` and without reported usage (#43)
- Breaking: the dispatcher follows no redirect and sends no events until the endpoint is the final address, see [Event Loss](docs/guides/troubleshooting.md#event-loss) (#80)

## v0.5.0 (January 01, 2027)

### Changed

- Breaking: compose publishes Redis, PostgreSQL and MySQL only on `127.0.0.1`, see [Docker Compose](docs/deployment/security.md#connect-from-another-computer) (#37)
- Breaking: compose passes `ENCRYPTION_KEY` to the proxy, which then refuses plaintext tokens, see [the update steps](docs/deployment/security.md#update-an-existing-compose-stack) (#37)
- The Helm ingress examples publish only `/v1` and `/health`. The path `/` in your own values still publishes `/metrics`, which has no login (#37)
- Breaking: during a database failure, `/v1` answers 503 instead of 401 `invalid_token`, see [Database Failures](docs/guides/troubleshooting.md#database-failures) (#40)
- Breaking: `/manage` and `/enroll` answer 500 instead of 404 if a read fails, see [Database Failures](docs/guides/troubleshooting.md#database-failures) (#40)
- The project and token pages of the admin UI show "not found" only for a missing record (#40)
- Breaking: the provider no longer receives the `OpenAI-Organization` and `OpenAI-Project` of the client, see [Billing Headers](docs/deployment/security.md#billing-headers) (#42)
- Breaking: the proxy no longer sends `X-Forwarded-For` and removes more forwarding headers and invalid query parameters, see [API Security](docs/deployment/security.md#api-security) (#42)
- Breaking: a request gets 400 if a `param_whitelist` name occurs twice or in another letter case, see [Parameter Names](docs/guides/api-configuration.md#parameter-names) (#42)

### Added

- `REDIS_PASSWORD`, `REDIS_USERNAME` and `REDIS_TLS` protect the Redis connection of the proxy and the dispatcher (#37)
- Breaking: if `REDIS_USERNAME` or `REDIS_TLS` is already set, it now has an effect, see [the settings](docs/getting-started/configuration.md#event-bus-and-instrumentation) (#37)
- Breaking: a login inside `REDIS_ADDR` no longer works for the Redis cache. Move the login to `REDIS_PASSWORD` or `REDIS_CACHE_URL` (#37)
- Before you set a password in Redis, replace a Helm secret that ends with a line break, see [Protect Redis](docs/deployment/helm.md#protect-redis) (#37)
- With an invalid `REDIS_DB`, the Redis cache uses database 0 instead of the memory of the process (#37)
- The proxy sends [traces](docs/observability/instrumentation.md#traces) over OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` or Helm `otel.endpoint` is set (#58)
- With traces on, log lines of `/v1/` requests with a `request_id` also have the `trace_id` (#58)
- A pod of the proxy can take 40 seconds to stop instead of 30, so that the last traces arrive (#58)

### Fixed

- `/health` and the header `X-Proxy-Version` report the version of the image. Images up to 0.4.0 always report `0.1.0` (#111)
- Breaking: tokens expire at the promised time if the server does not run in UTC. On PostgreSQL, revoke the tokens that such a server created before and create new ones (#118)

## v0.4.0 (January 01, 2027)

### Changed

- Breaking: the provider no longer receives `traceparent`, `tracestate` and `baggage`. An upstream gateway cannot continue the trace, see [API Security](docs/deployment/security.md#api-security) (#58)
- A pull request now adds its changelog entry as a new file in `changes/` and no longer edits `CHANGELOG.md` (#92)
- Kubernetes restarts a container during a database migration only after 10 minutes, not after 70 to 100 seconds (#94)
- Breaking: if your `livenessProbe` is removed or allows a start above 10 minutes, set `startupProbe`, see [Health Checks](deploy/helm/llm-proxy/README.md#health-checks) (#94)

### Added

- The Grafana dashboard adds up all replicas and shows usage and estimated cost by project and model, latency by model, errors by status, and refused requests by project (#57)
- Helm `metrics.prometheusRule.enabled` creates two alerts, see [Monitoring](docs/deployment/helm.md#monitoring) (#57)
- With `ENABLE_PROJECT_METRICS=true`, the metrics page also shows the name of each project (#57)
- The dashboard supports Grafana 12.3.0 and Prometheus 3.8.1 or newer (#57)
- With `ENABLE_PROJECT_METRICS=true`, the metrics page shows the [estimated cost](docs/observability/instrumentation.md#estimated-cost) in US dollars by project and model (#57)
- `MODEL_PRICES` and Helm `metrics.modelPrices` set own prices. An [invalid value](docs/getting-started/configuration.md#metrics-and-monitoring) stops the start (#57)

### Fixed

- Links in the documentation lead to existing pages (#98)

## v0.3.0 (December 31, 2026)

### Changed

- **Breaking: new image address** ([#85](https://github.com/mfittko/gway/issues/85)): The image is now `ghcr.io/mfittko/gway`. Set `image.repository` of the chart and the image in your own files to this address. The images 0.1.4 and 0.2.0 stay at `ghcr.io/mfittko/g-way`. The registry has no redirect. The chart address `oci://ghcr.io/mfittko/charts/llm-proxy` does not change.
- **Breaking: the chart refuses a published metrics page** ([#57](https://github.com/mfittko/gway/issues/57)): `helm upgrade` fails with `metrics.enabled` when a path in `ingress.hosts` publishes the metrics page, for example the default path `/`. This also applies to an installation that uses only the totals. The running release stays. Publish only the needed paths, for example `/v1` and `/health`, or set `env.ENABLE_PROJECT_METRICS` to `"false"`. The [chart README](deploy/helm/llm-proxy/README.md#project-metrics-and-the-ingress-check) lists the refused paths.
- **Breaking: the chart refuses an unknown event bus** ([#91](https://github.com/mfittko/gway/issues/91)): `helm upgrade` fails when `env.LLM_PROXY_EVENT_BUS` is `redis`, empty or another value that the server does not know. The running release stays. Set `redis-streams`, or `in-memory` for one instance without the dispatcher. Since `v0.1.4`, the server exits with the refused values. If you still run an older image with `redis`, change the image and the value together. Events that wait in the old Redis list are not read.
- **Totals count every request** ([#57](https://github.com/mfittko/gway/issues/57)): `llm_proxy_requests_total`, `llm_proxy_errors_total` and `/metrics` now also count streams, cache hits, denied requests and failed connections. The values rise. Check alerts with fixed limits.
- **Uncompressed answers** ([#57](https://github.com/mfittko/gway/issues/57)): Clients receive uncompressed answers for chat completions, completions, embeddings and responses. The provider still sends gzip to the proxy. The traffic between the proxy and the client grows, and an ingress can compress it again. For clients that send `Accept-Encoding`, cached answers of these paths from before the update are not used again.
- **Usage of streamed chat completions** ([#57](https://github.com/mfittko/gway/issues/57)): With `ENABLE_PROJECT_METRICS=true`, the proxy now asks for the usage also when `OBSERVABILITY_ENABLED` is `false`. The client then receives one more chunk, as it already does with observability on.
- **Breaking: the server refuses `--file-event-log` with Redis Streams** ([#36](https://github.com/mfittko/gway/issues/36)): If `--file-event-log` or `FILE_EVENT_LOG` is set and `LLM_PROXY_EVENT_BUS` is not `in-memory`, the server exits with an error. `redis-streams` is the default. Before, the server took events from the dispatcher. Set `LLM_PROXY_EVENT_BUS=in-memory`, or remove the setting and run `llm-proxy dispatcher --service file --endpoint <path>` with its own `REDIS_CONSUMER_GROUP`. The dispatcher writes a [different JSON format](docs/observability/instrumentation.md#event-format) than the server flag, so change programs that read the file.
- **Breaking: other users can no longer read the log, event and SQLite files** ([#35](https://github.com/mfittko/gway/issues/35)): New files get mode 0600. At the next start, existing files lose the rights of other users, so 0644 becomes 0640. This applies to the application log, the audit log, the event files, and the SQLite file with `-wal` and `-shm`. A log collector, a backup job or an added container with another user ID loses the access. Members of the group keep the access to existing files and lose it for new files. The [security guide](docs/deployment/security.md#file-modes) lists who is affected and gives the two commands that keep a reader. After a rollback, the files keep the stricter modes, and the earlier version works with them.
- **Publish time in the payload** ([#36](https://github.com/mfittko/gway/issues/36)): With Redis Streams, the `timestamp` of a dispatcher payload is the time at which the proxy published the event. Before, it was the time at which the dispatcher handled it.
- **Redis 7.0 or newer** ([#36](https://github.com/mfittko/gway/issues/36)): The dispatcher needs this version. With Redis 6.2, events that are trimmed before their delivery stay pending and block the recovery of other events.
- **Rollback of the dispatcher** ([#36](https://github.com/mfittko/gway/issues/36)): With Redis 7.0 or newer, the update needs no step. Before you go back to an earlier version, wait until `redis-cli XPENDING llm-proxy-events llm-proxy-dispatchers` shows 0. Use your own names if you changed `REDIS_STREAM_KEY` or `REDIS_CONSUMER_GROUP`. If this is not possible, pause the traffic after the rollback for one claim time plus one block time for each 100 pending events. The earlier version claims the events of another consumer only when no new event arrives.
- **Warning about a large backlog** ([#36](https://github.com/mfittko/gway/issues/36)): The dispatcher logs a warning when a check finds that the unread and pending events reach 80 percent of `REDIS_STREAM_MAX_LEN`. Set the same value for the proxy and the dispatcher. The [backlog warning](docs/observability/instrumentation.md#backlog-warning) section gives the log texts for an alert and the cases in which Redis deletes events without an earlier warning.
- **Weak management tokens stop the start** ([#34](https://github.com/mfittko/gway/issues/34)): The proxy and the admin service exit at the start if `MANAGEMENT_TOKEN` has fewer than 16 characters or is the example value of `.env.example`. `llm-proxy setup` refuses the same tokens and writes no file. The error names the reason and the command `openssl rand -base64 32`. Before the update, set a new value for both services if your token is weak. Scripts and CLI calls that use the old token need the new one.
- **Cache and `Vary`** ([#29](https://github.com/mfittko/gway/issues/29)): The proxy no longer caches a response that varies on a request header other than `Accept`, `Accept-Encoding`, `Accept-Language` or `Origin`, also when the client asks for a lifetime.
- **Cache entries** ([#29](https://github.com/mfittko/gway/issues/29)): Entries from an earlier version are no longer used. In Redis, they end with their lifetime.
- **The command is now `gway`** ([#70](https://github.com/mfittko/gway/issues/70)): `llm-proxy` continues to work as a second name of the same program, with the same commands, flags, settings, data and exit codes. These points differ:
  - The help, the usage text after an error and some messages show `gway`. A script that compares this text needs a change.
  - `completion` writes a script for `gway`, also when you run `llm-proxy completion`. A profile that runs `source <(llm-proxy completion bash)` then completes `gway` and no longer `llm-proxy`. A completion file from an earlier version continues to work for `llm-proxy`.
  - In the container, the process has the name `gway`. A check such as `pgrep llm-proxy` needs the new name.
  - In the image and in `bin/`, `llm-proxy` is a symbolic link to `gway`. `cp` and `COPY --from` copy the program. `docker cp` copies only the link, so use `-L` or the path `/app/bin/gway`.
  - Images up to `v0.2.0` have no `gway`. Before a rollback, change scripts that call `gway` back to `llm-proxy`.
- **Instances on PostgreSQL wait for a running migration** ([#82](https://github.com/mfittko/gway/issues/82)): An instance or a command with a pending migration waits up to five minutes while another one migrates. Before, it stopped with an error after one second. An instance without a pending migration starts at once. During the update to this version, an instance of the earlier version that restarts while a migration runs still stops, and it starts again after the migration. The default liveness probe of the Helm chart stops a container that waits or migrates for more than about 70 to 100 seconds. The [troubleshooting guide](docs/database/postgresql-troubleshooting.md#failed-to-acquire-lock) gives the recovery for a lock that stays. The log now also shows the SQL statements of a migration.
- **The program refuses a version table outside the current schema** ([#82](https://github.com/mfittko/gway/issues/82)): On PostgreSQL, the server and the `gway migrate` commands exit with an error if `goose_db_version` is in a schema of `search_path` that is not the current schema. `gway setup` prints the error as a warning. The error names both schemas. Set `search_path` in `DATABASE_URL` to the schema of the table, for example `search_path=public`.
- **One event in each request to Helicone and Lunary** ([#36](https://github.com/mfittko/gway/issues/36)): The dispatcher sends up to 20 requests at the same time. `--batch-size`, `DISPATCHER_BATCH_SIZE` and the Helm value `dispatcher.config.batchSize` now apply only to the file service. Lunary gets more requests than before.
- **Rule for failed deliveries** ([#36](https://github.com/mfittko/gway/issues/36)): Helicone and Lunary follow the same [rule for the HTTP status](internal/dispatcher/README.md#rule-for-the-http-status). An event with the answer 400, 413 or 422 is dropped at once. An event with the answer 500 is dropped after four attempts. With a wrong API key (401 or 403) or a wrong address (404), the dispatcher now waits and sends no other event until you correct the setting and restart it. Dropped events appear in the log entry `Dropping events that the backend does not accept` with their request IDs. This entry replaces `Permanent backend error, skipping batch` and `Failed to send batch after all retries`, so change alerts that search for them.

### Added

- **Request metrics by project and model** ([#57](https://github.com/mfittko/gway/issues/57)): `ENABLE_PROJECT_METRICS=true` adds the number of requests, their duration, the time to the first byte and the running requests to `/metrics/prometheus`. The default is `false`. The Helm chart sets `true` with `metrics.enabled`, so the page then shows project IDs and model names. The [instrumentation guide](docs/observability/instrumentation.md#request-metrics-by-project-and-model) describes each metric and label.
- **Token metrics by project and model** ([#57](https://github.com/mfittko/gway/issues/57)): `ENABLE_PROJECT_METRICS=true` also adds `llm_proxy_tokens_total` with the input, cached input, cache write and output tokens that the provider reported. `llm_proxy_responses_without_usage_total` counts the answers without these numbers, for example aborted streams and all answers of `/v1/messages`.

### Fixed

- **Events survive a stop, a crash and a replacement of the dispatcher** ([#36](https://github.com/mfittko/gway/issues/36)): With Redis Streams, an event stays pending until the backend accepts or refuses it. Before, a restart lost the events that the dispatcher had already read. The next dispatcher takes over within 65 seconds with the default settings, also during steady traffic. Some events can be sent twice. The [delivery guarantee](docs/observability/instrumentation.md#delivery-guarantee) lists what is lost and what is sent twice.
- **Delivery continues after Redis lost its data** ([#36](https://github.com/mfittko/gway/issues/36)): The dispatcher creates the consumer group again. Before, it read no event until a restart.
- **Zero in the stream times** ([#36](https://github.com/mfittko/gway/issues/36)): For 0 or a negative value of `REDIS_STREAM_CLAIM_TIME` or `REDIS_STREAM_BLOCK_TIME`, the dispatcher logs a warning and uses the default.
- **Stream limit in the Helm chart** ([#36](https://github.com/mfittko/gway/issues/36)): The chart passes `env.REDIS_STREAM_MAX_LEN` to the dispatcher too. Before, only the proxy got it.
- **Large numbers in a Helm values file** ([#91](https://github.com/mfittko/gway/issues/91)): An unquoted whole number from 1000000 upward in `env`, `dispatcher.config.bufferSize` or `dispatcher.config.batchSize` now reaches the program as written. Before, the chart wrote `1e+06`. The dispatcher then exited, and the proxy used the default for most limits, often without a message. Check these values before the update, because a limit that the program ignored now applies, for example a higher `MAX_REQUEST_SIZE`.
- **Only complete answers in the cache** ([#29](https://github.com/mfittko/gway/issues/29)): The proxy no longer caches a stream that the client aborts or that the idle limit cuts. A stream above `HTTP_CACHE_MAX_OBJECT_BYTES` is no longer stored cut. The client gets the whole stream, and the cache stores nothing. The proxy also no longer caches an HTTP/1 response that has no length and ends only with the connection, because a cut answer looks complete there.
- **Cache hits for responses with `Vary` and for browsers** ([#29](https://github.com/mfittko/gway/issues/29)): A repeated request is now a hit when the upstream sends one of the four `Vary` headers above, or when the client sends `Origin`. Before, the entry was stored and often not found.
- **CORS headers of a cache hit** ([#29](https://github.com/mfittko/gway/issues/29)): A cache hit now has the `Access-Control-Allow-Origin` of the current request, so a browser no longer blocks it.
- **Requests with `Cache-Control: no-cache`** ([#29](https://github.com/mfittko/gway/issues/29)): The proxy no longer adds its own `If-None-Match` and `If-Modified-Since`. Before, a client without a copy could get a 304 without a body.
- **Tokens with a `max_requests` above 2147483647 on SQLite** ([#75](https://github.com/mfittko/gway/issues/75)): Such a token works again, and you can list, edit and revoke it. Before, its requests got 401, and the list of all tokens and the bulk revocation of its project failed with 500. A row from an earlier version needs no repair. Before a rollback to an earlier version, lower the limit to 2147483647 or less, because that version cannot read the row.
- **Events survive an unreachable backend** ([#36](https://github.com/mfittko/gway/issues/36)): The dispatcher retries without a limit while Helicone, Lunary or the event file is not available. The wait between two attempts is at most 30 seconds. Before, it dropped the events after four attempts.
- **A refused event no longer discards other events** ([#36](https://github.com/mfittko/gway/issues/36)): Before, one answer 400 or 500 of Helicone also lost the later events of the batch. When Lunary answers 200 and reports `success: false` for an event, the dispatcher now retries the event and logs the loss. Before, the event was lost without a log entry.
- **No repeated lines in the event file** ([#36](https://github.com/mfittko/gway/issues/36)): After a failed write or a failed sync to disk, the file dispatcher no longer writes the same events again.
- **A token edit changes only the given fields** ([#32](https://github.com/mfittko/gway/issues/32)): `PATCH /manage/tokens/{id}` no longer undoes an overlapping revocation or limit change. Requests that are counted during an edit or a revocation stay in `request_count`. With MySQL, a `PATCH` that sets a value that is already set no longer returns 500.
- **Box "Active" on the token edit page** ([#32](https://github.com/mfittko/gway/issues/32)): Clearing the box now deactivates the token. If the box is unchanged, saving the page keeps the status, so an old page no longer activates a revoked token.
- **Stored revocation time** ([#32](https://github.com/mfittko/gway/issues/32)): Every way to revoke a token now stores `deactivated_at`, and a second revocation keeps the first time. Activating the token clears it. Tokens that were revoked before the update keep an empty `deactivated_at`.
- **Default image tag of the chart** ([#77](https://github.com/mfittko/gway/issues/77)): The default tag is now the version without `v`, as in the registry. Before, the chart selected a tag such as `v0.2.0`, which does not exist. For a chart up to 0.2.0, set `image.tag` to the version without `v`, for example `0.2.0`.

## v0.2.0 (December 30, 2026)

### Changed

- **Breaking: exact list of endpoints and models** ([#15](https://github.com/mfittko/gway/pull/15)): The proxy admits a path only if it equals an entry of `allowed_endpoints`, or if it is below an entry that ends in `/*`. Before, an entry admitted every path that starts with it. The shipped `openai` entry and the built-in configuration now admit only `/v1/chat/completions`, `/v1/embeddings`, `/v1/models` and `/v1/moderations`. Legacy completions, edits, files, images, audio, threads, messages and runs get 404 until you add them to your own configuration file. An installation without a configuration file now also gets the model list of the `openai` entry. A request for a model outside the list gets 400. Check the [upgrade points](docs/guides/api-configuration.md#breaking-change-narrower-defaults) before the update.
- **Breaking: higher minimum versions of the databases** ([#13](https://github.com/mfittko/gway/pull/13)): The supported minimum rises for PostgreSQL from 13 to 15 and for MariaDB from 10.5 to 10.11. MySQL stays at 8.0. The program does not refuse an older version. A PostgreSQL password with `@` now gives a wrong host, because `docker-compose.yml` and the Helm chart insert the password into the connection URL without encoding. Change such a password. In your own `DATABASE_URL`, write `%40` for `@`.
- **One more chunk in streamed chat completions** ([#18](https://github.com/mfittko/gway/pull/18)): A stream of `/v1/chat/completions` now ends with one more chunk with an empty `choices` list before `data: [DONE]`. This happens only if `OBSERVABILITY_ENABLED` is `true`, which is the default, and the request does not set `stream_options.include_usage`. The chunk contains the usage. With `include_usage: false`, the client does not get the chunk, and the event contains no usage of the provider.
- **Go 1.27.5 and Alpine 3.25** ([#12](https://github.com/mfittko/gway/pull/12)): Before, the versions were Go 1.23.9 and Alpine 3.18. `GOMAXPROCS` now follows the CPU limit of the container. A low limit gives at least 2, unless the machine has fewer CPUs. The environment variable `GOMAXPROCS` overrides the value. The [Go documentation](https://pkg.go.dev/runtime#GOMAXPROCS) gives the details.
- **Project responses mask the provider key** ([#32](https://github.com/mfittko/gway/issues/32)): The responses of `POST /manage/projects` and `PATCH /manage/projects/{id}`, and the `--json` output of `llm-proxy manage project create` and `update`, no longer contain the full key. `api_key` stays in the response and is masked, for example `sk-abcde...wxyz`. A client that needs the full key must keep the value that it sent.
- **Failed bulk revocation returns 500** ([#32](https://github.com/mfittko/gway/issues/32)): `POST /manage/projects/{id}/tokens/revoke` returns 500 with the counts if a revocation fails. `PATCH /manage/projects/{id}` with `revoke_tokens=true` returns 500 if the token list or a revocation fails, and the other changes are then already saved. Both try every listed token. Repeat the same request to revoke the rest. Before, both returned 200 after a failed revocation.
- **Admin sessions in server memory** ([#34](https://github.com/mfittko/gway/issues/34)): The admin UI cookie holds only a random session ID. Every administrator signs in once after the update, and again after each restart of the admin service. "Keep me logged in" ends with a restart. Set a new `MANAGEMENT_TOKEN` after the update, because old cookies contain the token in readable form.
- **Session lifetime** ([#34](https://github.com/mfittko/gway/issues/34)): Without "Keep me logged in", the session ends after 24 hours, also when the browser stays open.
- **Logout** ([#34](https://github.com/mfittko/gway/issues/34)): Logout works over plain HTTP and ends the session of this browser only. The address `/auth/logout` typed into the browser shows 404. The Logout button stays.
- **Cross-site requests** ([#34](https://github.com/mfittko/gway/issues/34)): The admin UI refuses a POST from a foreign site with 403. A plain HTTP reverse proxy that changes the `Host` header or removes its port makes the login fail with 403. The [troubleshooting guide](docs/guides/troubleshooting.md#403-forbidden-on-login-behind-a-reverse-proxy) gives the proxy settings. Over HTTPS, current browsers send `Sec-Fetch-Site`, so the header does not matter.
- **Request body limit** ([#34](https://github.com/mfittko/gway/issues/34)): The admin UI refuses a form above 1 MiB.
- **`migrate encrypt` refuses unsafe runs** ([#54](https://github.com/mfittko/gway/pull/54)): The command changes no row if an encrypted provider key does not decrypt with `ENCRYPTION_KEY`. `migrate encrypt` and `migrate encrypt-status` fail if the SQLite file does not exist, or if `--db` is given with another driver. The [encryption guide](docs/security/encryption.md) gives the order of the migration, the backup commands and the recovery.
- **Server refuses a missing or wrong `ENCRYPTION_KEY`** ([#33](https://github.com/mfittko/gway/issues/33)): The server exits if no key is set and the database holds an encrypted provider key or a hashed token, or if none of the encrypted provider keys decrypts with the key. Such an installation does not start after the update. If only some fail, the server starts and logs an error with the project IDs. The [encryption guide](docs/security/encryption.md#recovery-when-provider-keys-do-not-decrypt) gives the recovery.
- **`setup` refuses an existing configuration file** ([#33](https://github.com/mfittko/gway/issues/33)): If the configuration file exists, `llm-proxy setup` exits with an error in both modes and leaves the file unchanged. Before, it overwrote the file and deleted `ENCRYPTION_KEY`. Edit the file, or give a new path with `--config`. Interactive setup now fails without an OpenAI API key, and it creates new files with mode 0600. The old interactive setup created files that other users of the machine can read. Run `chmod 600` on these files.
- **Circuit breaker removed** ([#30](https://github.com/mfittko/gway/issues/30)): A failed request affects only its own caller. The proxy no longer answers 503 "Upstream unavailable (circuit breaker open)". Requests during an upstream outage now count against the request limit of the token.
- **Early refusal of requests** ([#27](https://github.com/mfittko/gway/issues/27)): Requests of an inactive project now get 403 `project_inactive`, as `LLM_PROXY_ENFORCE_PROJECT_ACTIVE` promises by default. A failed lookup of the project status now gets 503 `service_unavailable`, because the project check is on by default. A request body above `MAX_REQUEST_SIZE` (default 10485760 bytes) gets 413 `request_too_large`. The value is a number of bytes. The proxy ignores a value such as `50MB` and uses the default. A request that ends before token validation succeeds publishes no event.
- **Request ID for rejected tokens** ([#35](https://github.com/mfittko/gway/issues/35)): The 401 and 429 answers to a rejected token now have the header `X-Request-ID`. The log entry `Validation error` has the same ID in `request_id`, and its field `token` is gone.
- **Cache limits** ([#29](https://github.com/mfittko/gway/issues/29)): `HTTP_CACHE_MAX_OBJECT_BYTES` now takes effect, with a default of 1 MB. The limit for cached streams falls from 2 MB to 1 MB, and other responses above 1 MB are no longer cached. With `HTTP_CACHE_STREAM_RESPONSES=true`, a stream above the limit is stored cut and served to later requests, so raise `HTTP_CACHE_MAX_OBJECT_BYTES` or keep the setting off. The in-memory cache holds at most 64 MiB. The documentation no longer lists the setting for a default TTL, which never had an effect.
- **Cache entries** ([#29](https://github.com/mfittko/gway/issues/29)): A GET without `Cache-Control: public, max-age=N` no longer gets an entry that a GET with this header stored, and the reverse. Entries from an earlier version are no longer used.
- **Cache purge** ([#29](https://github.com/mfittko/gway/issues/29)): A purge by method and URL deletes all variants of the URL for all projects. With Redis, it scans the whole Redis database, which the event bus can share. A Redis error during the purge now returns 500.
- **Long generations arrive complete** ([#31](https://github.com/mfittko/gway/issues/31)): `REQUEST_TIMEOUT` (default 30 s) no longer cuts answers on `/v1/`. The provider setting `timeouts.request` had no effect before and is now the idle limit of a call, with a default of 10 minutes: a call ends when the client gets no response data for that time. The shipped provider file and the built-in configuration no longer set `response_header`, which ended a non-streamed answer after 30 s. If your own provider file has a low `request` or `response_header` value, remove the line or raise the value. Otherwise it ends every non-streamed answer that takes longer. An ingress or load balancer needs a higher idle limit than `timeouts.request`. The [troubleshooting guide](docs/guides/troubleshooting.md#504-gateway-timeout) gives the details.
- **Less output of `setup`, the server start and the logs** ([#35](https://github.com/mfittko/gway/issues/35)): `llm-proxy setup` no longer prints the management token. The value is in the configuration file. The line `Loaded environment from .env` at the server start is gone. The admin log no longer shows which token was used for a login. For a failed delivery to Helicone, the dispatcher logs the run ID and the status. The error text of Helicone is gone.

### Added

- **Tokens for client apps** ([#17](https://github.com/mfittko/gway/pull/17)): With `POST /enroll`, each install of a client app gets its own token without the management token. The endpoint is off until you set `ENROLLMENT_KEY`. `ENROLLMENT_PROJECT_ID` and `ENROLLMENT_TOKEN_MAX_REQUESTS` are then required. The [token guide](docs/guides/token-management.md#client-app-enrollment) describes the settings, the limit and the risks of a key in a client app.
- **Usage, caller, model and image inputs in events** ([#18](https://github.com/mfittko/gway/pull/18), [#52](https://github.com/mfittko/gway/pull/52)): Events now contain the usage that the provider reported, the project, the obfuscated token, the requested model and the number of image inputs. If you use Helicone or Lunary, new data leaves your installation. Lunary receives the whole payload with all these fields. Helicone receives the project (`project_id`), the obfuscated token (`token_id`), the model (`model`) and the usage, without the number of image inputs. An uncompressed stream above the capture limit now keeps its usage. The [instrumentation guide](docs/observability/instrumentation.md#identity-model-and-image-inputs) describes the fields.

### Fixed

- **Token and project changes apply at once** ([#32](https://github.com/mfittko/gway/issues/32)): A revoked token, a new request limit, a new provider key and a new project status apply to the next request on the proxy process that handles the change. Before, a revoked token without a request limit could work for up to 5 minutes. Other proxy processes apply a token change within 30 seconds.
- **`revoke_tokens` works for an inactive project** ([#32](https://github.com/mfittko/gway/issues/32)): `PATCH /manage/projects/{id}` with `is_active=false` and `revoke_tokens=true` also revokes the tokens if the project is already inactive. Before, it returned 200 and the tokens stayed active.
- **No keys in the proxy and server log** ([#35](https://github.com/mfittko/gway/issues/35)): The debug entry `Upstream request` is gone. It contained the provider key, all other request headers and the query string. The debug entries `handleProjects: header` and `handleProjects: config.ManagementToken` are gone. They contained the headers of requests to `/manage/projects` except `Authorization`, and the first four characters of the management token. The warning about a malformed `REDIS_CACHE_URL` no longer contains the URL with its password. This warning was logged at the default level too. Search the old logs for `Failed to parse RedisCacheURL`, and replace the Redis password if the entry appears. If you ran with the log level `debug` (`LOG_LEVEL=debug`, `--log-level debug`, `DEBUG=1`, `--debug` or `-v`), replace the provider keys and delete the old logs. At every log level, `Validation error` contained the full rejected value if it did not start with `sk-`, for example a management token sent to `/v1/` by mistake. Search the old logs for this entry, replace every key that appears there, and delete these logs.
- **No prompts, `.env` content and keys in logs and help texts** ([#35](https://github.com/mfittko/gway/issues/35)): These places showed secrets at every log level:
  - After a failed delivery to Helicone, the dispatcher logged the full prompt and answer, and the error text of Helicone. Search for `Payload:`, `Helicone API error` and `helicone API returned status`.
  - For a JSON body that was cut, invalid or not decompressible, the dispatcher logged the first 64 bytes as hex. Search for `First 64 bytes`.
  - After a syntax error in the `.env` file, `server`, `server -d` and `admin` printed the rest of the file or of the line, with all keys in it. Search for `in variable name near` and `unterminated quoted value`.
  - With `--help` or a wrong flag, `admin`, `setup`, `dispatcher` and `openai chat` printed the values of `MANAGEMENT_TOKEN`, `OPENAI_API_KEY`, `LLM_PROXY_API_KEY` and `PROXY_TOKEN` as defaults of the flags. Search for `Usage:`.
  - `setup` printed the management token. Search for `Generated Management Token`. With an existing configuration file, interactive `setup` also printed the existing management token, and an existing provider key without the prefix `sk-`, in its prompts. Search for `OpenAI API Key [` and `(leave empty to generate) [`.
  - The admin UI logged the first four and last four characters of the management token at each login. Search for `login attempt`.

  Search the old logs for these texts, also the logs of containers and CI jobs. Replace every key and token that appears there, and delete these logs. The [security guide](docs/deployment/security.md#secure-logging) lists what the logs contain now.
- **Cached answers stay in their project** ([#29](https://github.com/mfittko/gway/issues/29)): A project could receive a cached answer of another project, and a client could store an answer under the key of another request body.
- **`migrate encrypt` uses the database of the server** ([#54](https://github.com/mfittko/gway/pull/54)): `migrate encrypt` and `migrate encrypt-status` now open the database that `DB_DRIVER`, `DATABASE_URL` and `DATABASE_PATH` select, also from the `.env` file. Before, they always opened SQLite and reported success. If you use PostgreSQL or MySQL, run `migrate encrypt` again.
- **`migrate encrypt` removes old plaintext from SQLite files** ([#54](https://github.com/mfittko/gway/pull/54)): Former provider keys and tokens stayed readable in the database file. Run the command again to clean a file that an older version migrated, and replace the provider keys that were stored in plaintext, because backups can still contain them.

## v0.1.1 (March 27, 2026)

### Added

- **Stable Tag Contract** ([#269](https://github.com/sofatutor/llm-proxy/pull/269)): Defines distinct `v*` and `v*-stable` release tag classes with shared validation tooling to enforce deterministic production eligibility and artifact publishing behavior.
- **Automated GitHub Releases** ([#269](https://github.com/sofatutor/llm-proxy/pull/269)): Adds a release workflow that validates tag shapes, gates release creation to `*-stable` refs, and generates release notes automatically for approved stable releases.
- **MySQL Documentation** ([#246](https://github.com/sofatutor/llm-proxy/pull/246)): Comprehensive documentation updates for MySQL support including README updates, database selection guide, Helm deployment docs, configuration reference, architecture docs, and production HA guidance so users can confidently deploy and operate llm-proxy with MySQL alongside SQLite and PostgreSQL.

### Changed

- **Expanded release documentation** ([#269](https://github.com/sofatutor/llm-proxy/pull/269)): Updates the release-process guide with the versioning contract, valid/invalid tag examples, and a documented checklist so operators know how `v*` and `v*-stable` flows behave.


## v0.1.0 (January 06, 2026)

The date sections below belong to v0.1.0, the first version.

## January 03, 2026

### Changed

- **Respect DB driver config** ([#258](https://github.com/sofatutor/llm-proxy/pull/258)): Proxy now initializes the database through the shared factory so `DB_DRIVER` is honored instead of silently falling back to SQLite, and new tests cover the selection logic.
- **Harden MySQL+encryption** ([#258](https://github.com/sofatutor/llm-proxy/pull/258)): Adding fail-fast behavior when encryption is required but missing, wiring secrets through the Helm chart, preventing SQLite-scaled deployments, and aligning CI/Docs ensures secure MySQL setups are detected early.

### Fixed

- **Avoid quota tracking on cache hits** ([#260](https://github.com/sofatutor/llm-proxy/pull/260)): Ensures cached responses (including POST cache hits) bypass token usage tracking so request counters and quotas reflect upstream calls only.


## January 02, 2026

### Added

- **MySQL Helm Chart Support** ([#255](https://github.com/sofatutor/llm-proxy/pull/255)): Adds comprehensive MySQL support to the Helm chart with values, templates, helper functions, deployment integration, and updated docs so users can deploy llm-proxy with MySQL alongside SQLite and PostgreSQL.
- **MySQL Compose Profile** ([#253](https://github.com/sofatutor/llm-proxy/pull/253)): Added optional MySQL backend with dedicated Docker Compose services, build flags, docs, and environment vars so teams can run isolated dev and test stacks alongside existing databases.
- **MySQL Integration Suite** ([#256](https://github.com/sofatutor/llm-proxy/pull/256)): Introduced comprehensive MySQL integration tests and helpers covering connections, migrations, CRUD operations, concurrency, transactions, and stats so the suite can be exercised locally and validated in CI.
- **MySQL CI Pipeline** ([#256](https://github.com/sofatutor/llm-proxy/pull/256)): Added a dedicated GitHub Actions job with MySQL 8.0 services, health checks, environment configuration, a Makefile target, and a helper script so integration suites run reliably and contribute coverage in CI.
- **MySQL Compose Profile** ([#253](https://github.com/sofatutor/llm-proxy/pull/253)): Added optional MySQL backend with dedicated Docker Compose services, build flags, docs, and environment vars so teams can run isolated dev and test stacks alongside existing databases.

### Fixed

- **Coverage Merge Logic** ([#256](https://github.com/sofatutor/llm-proxy/pull/256)): Ensured duplicate coverage entries from multiple suites are merged by taking the maximum count per line so the combined report stays accurate.

## January 01, 2026

### Added

- **Encryption Key Secret** ([#252](https://github.com/sofatutor/llm-proxy/pull/252)): Helm chart deployments can now inject `ENCRYPTION_KEY` from configured Kubernetes secrets across both main and admin pods, with new values and helper templates so encryption-at-rest can be enabled without manual environment overrides.
- **MySQL Schema Migrations** ([#248](https://github.com/sofatutor/llm-proxy/pull/248)): Adds MySQL-specific goose migrations that translate the existing PostgreSQL schema into MySQL 8.0+ syntax with dialect-aware type mappings, index-friendly length limits, and four incremental scripts covering core tables, deactivation tracking, cache hit counts, and token identifiers.
- **Encryption Security Docs** ([#250](https://github.com/sofatutor/llm-proxy/pull/250)): Added comprehensive security guidance covering encryption, `.env` examples, AGENTS documentation, and troubleshooting so operators understand how to configure `ENCRYPTION_KEY` and migrate securely.
- **MySQL Driver Integration** ([#247](https://github.com/sofatutor/llm-proxy/pull/247)): Introduces a build-tag gated MySQL driver with connection pooling, health checks, dynamic table discovery, and stub fallback so the proxy can optionally compile with MySQL support while maintaining PostgreSQL parity.
- **Redis Dashboard Config** ([#239](https://github.com/sofatutor/llm-proxy/pull/239)): Added optional Redis metrics dashboard ConfigMap for Grafana sidecar discovery so the upstream Helm chart can ship the Redis exporter dashboard via `metrics.redisDashboard`.

### Changed

- **Encryption Key Guidance** ([#252](https://github.com/sofatutor/llm-proxy/pull/252)): README, NOTES, and validation scripts now document the ENCRYPTION_KEY secret setup, warn when it is absent, and ensure both deployments honor custom key names so operators can follow secure defaults and verify the injection path.
- **MySQL Migration Runner** ([#248](https://github.com/sofatutor/llm-proxy/pull/248)): Extends migration detection to recognize MySQL drivers, resolves mysql-specific migration paths, and introduces named-lock helpers mirroring PostgreSQL advisory locks so schema updates run safely across dialects.
- **Provider-Agnostic API Keys** ([#250](https://github.com/sofatutor/llm-proxy/pull/250)): Renamed `openai_api_key` to `api_key` across schema, migrations, CLI, API, admin UI, and tests while maintaining encryption, migration, and backward-compatibility behaviors so deployments remain provider-neutral without breaking existing installations.
- **Admin Probe Defaults** ([#239](https://github.com/sofatutor/llm-proxy/pull/239)): Admin deployment now uses dedicated liveness/readiness probes targeting `/auth/login`, avoiding Helm rollout failures caused by reusing the main service probes.

## December 31, 2025

### Added

- **Admin UI Workload** ([#231](https://github.com/sofatutor/llm-proxy/pull/231)): Adds an optional `admin.enabled` Helm workload with Deployment, Service, and Ingress templates so the Admin UI can be exposed through customizable ingress settings.
- **Token Env Support** ([#237](https://github.com/sofatutor/llm-proxy/pull/237)): Benchmark mode now honors CLI token environment variables so credentials can be supplied securely and consistently like other commands.

### Changed

- **Cache Fastpath Tuning** ([#233](https://github.com/sofatutor/llm-proxy/pull/233)): Skips token tracking and upstream API-key lookups on true cache hits while deferring key resolution until a request must go upstream, hardens POST body hashing to opted-in requests with bounded sizes, and retunes Redis cache client defaults for more reliable caching behavior.
- **Clarify Token Counters** ([#235](https://github.com/sofatutor/llm-proxy/pull/235)): Clarifies the admin UI’s token request counter semantics, sharpens the env-file warning messaging, and trims login token input so administrators avoid confusion and stray whitespace issues.
- **Async Unlimited Token Tracking** ([#234](https://github.com/sofatutor/llm-proxy/pull/234)): Moves unlimited-token usage tracking into an async, bounded-buffer flow while keeping limited-token tracking synchronous, preventing slowdowns under load (buffer overflows are logged at DEBUG and may drop events).
- **Helm OCI Publishing** ([#231](https://github.com/sofatutor/llm-proxy/pull/231)): Publishes Helm charts to `oci://ghcr.io/<owner>/charts/llm-proxy` and ensures Docker smoke tests for `v*` tags pull the semver bump so release artifacts no longer collide.
- **Helm Security Defaults** ([#231](https://github.com/sofatutor/llm-proxy/pull/231)): Aligns container and Helm security contexts with stable numeric UID/GID, executable permissions, and updated NOTES/values defaults for ingress URLs and `fsGroup` so deployments start with consistent settings.
- **Pooled Benchmark Client** ([#237](https://github.com/sofatutor/llm-proxy/pull/237)): Benchmark requests reuse a pooled HTTP client with aggressive keep-alive defaults to reduce variance and stress connection reuse across runs.

### Fixed

- **Token Logging Obfuscation** ([#236](https://github.com/sofatutor/llm-proxy/pull/236)): Masks tokens in logs and error messages to prevent accidental secret leakage, improving operational security without changing behavior.
- **Consistent Validator Cache** ([#234](https://github.com/sofatutor/llm-proxy/pull/234)): Fixes cached validator population to use token-string lookup (`GetTokenByToken`) instead of ID lookup, ensuring the cache is populated correctly for validation requests.
- **Atomic Token Request Limit** ([#232](https://github.com/sofatutor/llm-proxy/pull/232)): Prevents token usage from exceeding `max_requests` by atomically guarding updates, distinguishing quota failures, aligning mock and DB semantics, and adding regression tests, while also fixing Prometheus metric writes to satisfy staticcheck.

## December 29, 2025

### Added

- **Grafana Dashboard Provisioning** ([#230](https://github.com/sofatutor/llm-proxy/pull/230)): Adds a ready-to-import Grafana dashboard JSON with overview, request, cache, and runtime panels plus Helm sidecar provisioning guidance so Prometheus operability can be visualized and monitored consistently.
- **Runtime Metrics Export** ([#228](https://github.com/sofatutor/llm-proxy/pull/228)): Added Go runtime metrics (goroutines, heap/memory, and GC stats) to the `/metrics/prometheus` handler so capacity planning and operational monitoring can surface key resource signals, with tests ensuring these metrics appear regardless of proxy initialization.
- **Helm Deployment Docs** ([#222](https://github.com/sofatutor/llm-proxy/pull/222)): Adds docs/deployment/helm.md, updates docs/deployment/index.md with a Helm section, and captures Helm quick starts for SQLite, PostgreSQL, Redis, ingress, and autoscaling along with secure defaults, dispatcher secret guidance, and clarified deployment source choices.

### Changed

- **Observability Docs Coverage** ([#230](https://github.com/sofatutor/llm-proxy/pull/230)): Documents Grafana import options and dashboard placement across observability docs and Helm READMEs so operators understand how to provision the new dashboard alongside the existing Prometheus metrics.
- **Observability Docs Update** ([#228](https://github.com/sofatutor/llm-proxy/pull/228)): Expanded docs/observability/instrumentation.md with a table of the new runtime metrics and sample PromQL queries so operators know what metrics are available and how to query them.

## December 28, 2025

### Added

- **Publish Helm Chart OCI** ([#223](https://github.com/sofatutor/llm-proxy/pull/223)): Helm chart is now built, packaged with dependencies, and published as an OCI artifact to GHCR from version tags so cluster installs no longer require cloning the repository.

### Changed

- **Document OCI Helm Install** ([#223](https://github.com/sofatutor/llm-proxy/pull/223)): README, Helm docs, deployment guide, and release process docs now describe the OCI installation flow with placeholder versions, standardized ghcr.io references, clarified dependency packaging, and removal of unsupported search commands.


## December 27, 2025

### Added

- **Ingress and HPA Helm Support** ([#221](https://github.com/sofatutor/llm-proxy/pull/221)): Added optional Ingress and HorizontalPodAutoscaler templates with TLS, annotations, and autoscaling metrics validation plus README/EXAMPLES docs so production deployments can opt into standard routing and scaling without introducing cloud-specific dependencies.
- **PostgreSQL Helm Config** ([#219](https://github.com/sofatutor/llm-proxy/pull/219)): Added optional in-cluster and external PostgreSQL configuration to the Helm chart with configurable SSL mode so deployments can choose managed Postgres securely while reusing Bitnami helpers.
- **Prometheus metrics endpoint** ([#218](https://github.com/sofatutor/llm-proxy/pull/218)): Adds a `/metrics/prometheus` handler and route that exposes the proxy’s counters in Prometheus text exposition format while keeping the JSON `/metrics` endpoint intact, with new tests covering format output, key metrics, and resilience when initialization is missing.
- **External Redis Helm Support** ([#217](https://github.com/sofatutor/llm-proxy/pull/217)): Added support for configuring external Redis backends for the event bus, HTTP cache, and distributed rate limiting with validation, environment injections, and secret safeguards so the chart can safely switch between managed Redis and in-memory defaults while doc samples explain secure setup.
- **Secure Helm secrets** ([#215](https://github.com/sofatutor/llm-proxy/pull/215)): Added secure injection for MANAGEMENT_TOKEN and DATABASE_URL so production can reference existing Secrets while still supporting optional chart-managed values, external Postgres connections, and partial secret deployments without storing sensitive data in values.yaml.
- **Helm validation workflow** ([#214](https://github.com/sofatutor/llm-proxy/pull/214)): Added a deterministic validation script plus CI job that lint-checks and renders the Helm chart with representative overrides so chart regressions fail fast during validation.
- **Helm installer helper** ([#214](https://github.com/sofatutor/llm-proxy/pull/214)): Introduced a repo-local Helm install script that downloads releases, verifies SHA-256 checksums, and keeps CI compliant with the organization allowlist before running chart validation.
- **Bootstrap Helm chart** ([#208](https://github.com/sofatutor/llm-proxy/pull/208)): Introduced a minimal Helm chart with a Deployment, Service, and health probes so the proxy can be deployed to Kubernetes, providing the foundational structure future enhancements will extend.

### Changed

- **Secure dispatcher config** ([#220](https://github.com/sofatutor/llm-proxy/pull/220)): Removed dispatcher.apiKey.value so non-file services must supply API keys via existing secrets, simplified validation, and refreshed docs/NOTES messaging so the optional dispatcher deployment stays secure and clearly documented while tests mirror the new errors.
- **Postgres Helm Docs** ([#219](https://github.com/sofatutor/llm-proxy/pull/219)): Cleaned Helm examples numbering, removed a redundant NOTES warning, and expanded helper comments so operators understand how Bitnami ports and SSL configuration propagate into the chart values.
- **Clarify metrics documentation** ([#218](https://github.com/sofatutor/llm-proxy/pull/218)): Documented the new Prometheus scraping example, explained that METRICS_PATH covers both JSON and Prometheus endpoints, updated wording to “additional,” and reaffirmed that the existing `/metrics` JSON behavior remains unchanged so operators can configure scraping reliably.
- **Harden Helm deployment** ([#215](https://github.com/sofatutor/llm-proxy/pull/215)): Enforced deterministic env var ordering, added NOTES warnings for missing MANAGEMENT_TOKEN, tightened documentation and prerequisites, and rewrote the Helm secret tests to use --show-only rendering plus scoped validation for more reliable verification.
- **Document Helm validation** ([#214](https://github.com/sofatutor/llm-proxy/pull/214)): Updated the Helm chart README to explain how to run the new validation script locally so contributors understand the linting and templating coverage provided by CI.

### Fixed

- **Metrics stability improvements** ([#218](https://github.com/sofatutor/llm-proxy/pull/218)): Eliminated the data race in `Metrics()`, added nil guards, increased uptime precision to full floats, and made the Prometheus handler tests verify no panic on write failures so metrics stay accurate and reliable.
- **Chart service annotations fix** ([#214](https://github.com/sofatutor/llm-proxy/pull/214)): Prevented emitting an empty Service annotations block to keep rendered templates clean and avoid confusing diffs.

## December 15, 2025

### Added

- **Publish latest Docker tag** ([#201](https://github.com/sofatutor/llm-proxy/pull/201)): Docker workflow now tags GHCR images from the default branch with `:latest` alongside the existing `:main` and `:sha-xxxxx` tags, aligning published artifacts with the README reference and keeping PR builds unchanged.

### Changed

- **Realign Docs Links** ([#197](https://github.com/sofatutor/llm-proxy/pull/197)): Updated documentation references after the reorg, added lightweight redirect stubs for legacy entrypoints, refreshed archived issue tracking docs, and introduced the Phase 6 runtime config proposal for DB overrides.


## December 14, 2025

### Added

- **Redis Streams dispatcher** ([#193](https://github.com/sofatutor/llm-proxy/pull/193)): Integrated the dispatcher with Redis Streams for durable at-least-once delivery plus automatic recovery and detailed lag/processing metrics so operator health checks can observe processing rate, lag count, stream length, and last processed time; added unit and integration tests that cover health, metric collection, exponential backoff, and recovery scenarios.
- **Localize admin timestamps** ([#192](https://github.com/sofatutor/llm-proxy/pull/192)): Admin UI timestamps now emit RFC3339 UTC metadata consumed by new client-side localization so viewers see times in their local timezone while UTC-only fields remain explicit, backed by template helper tests and browser/Playwright coverage.

### Changed

- **Redis Streams only** ([#195](https://github.com/sofatutor/llm-proxy/pull/195)): Completed the Redis Streams rollout by removing the legacy Redis LIST backend, switching defaults/config/examples to redis-streams, updating docker-compose/config/docs with Streams-specific knobs, and cleaning up unused constructors and dispatcher code so production always runs on durable consumer groups (no migration path required).
- **Documented package READMEs** ([#194](https://github.com/sofatutor/llm-proxy/pull/194)): Completed README coverage for all internal packages by adding comprehensive admin and config documentation, standardizing sections across the ten packages, and fixing docs links so every reference and configuration guide stays consistent and discoverable.
- **Redis Streams CLI defaults** ([#193](https://github.com/sofatutor/llm-proxy/pull/193)): Proxy CLI now uses the redis-streams bus by default, auto-generates unique dispatcher consumers, ensures the consumer group exists, exposes new stream tuning knobs, and adds exponential backoff with permanent-error bypass to prevent stalled delivery during Redis or Helicone issues.
- **Obfuscate secrets** ([#189](https://github.com/sofatutor/llm-proxy/pull/189)): Management API GETs and Admin UI templates now return pre-obfuscated token and project values, keep token secrets show-once, and only update API keys when a new value is supplied so secrets cannot be redisplayed, while token creation/display flows still surface max_requests alongside the protected values.
- **UUID-based token identifiers** ([#189](https://github.com/sofatutor/llm-proxy/pull/189)): Tokens now use stable UUID IDs for management operations and database relations while keeping the secret value separate, backed by updated lookups and secure token store hashing so identifiers never leak secrets.
- **Aligned DB bootstrap/migrations** ([#189](https://github.com/sofatutor/llm-proxy/pull/189)): SQLite now treats scripts/schema.sql as the authoritative schema, PostgreSQL adds a goose migration for the token UUID column, and migration/CLI wiring was updated so bootstrap flows stay consistent with the new token model.
- **Hardened dev/CI workflows** ([#189](https://github.com/sofatutor/llm-proxy/pull/189)): Docker images bundle scripts/schema.sql, a postgres-test compose profile/service on port 55432 supports isolated integration runs, the redundant migration validation step was removed from the unit-tests job, and docs now clarify migration and bootstrap guidance for contributors.

### Fixed

- **Refresh cache timing headers** ([#190](https://github.com/sofatutor/llm-proxy/pull/190)): Cache entries now strip upstream timing and Date headers plus Set-Cookie before storage, and cache hits reset proxy timing headers so benchmarks reflect fresh timestamps and no stale upstream latency is reported.

## December 03, 2025

### Added

- **Unified Redis Configuration** ([#187](https://github.com/sofatutor/llm-proxy/pull/187)): Builds REDIS_CACHE_URL from REDIS_ADDR/REDIS_DB when the explicit cache URL is missing so the HTTP cache and event bus share a single Redis configuration while keeping backward compatibility.
- **Cache Stats in Admin UI** ([#187](https://github.com/sofatutor/llm-proxy/pull/187)): Adds cache_hit_count to the token API response and shows request, cache hit, and upstream request badges in the Admin UI token list so operators can monitor cache effectiveness at a glance.
- **Redis Streams EventBus** ([#185](https://github.com/sofatutor/llm-proxy/pull/185)): Implements a Redis Streams backend with consumer groups to deliver durable, distributed events with at-least-once semantics, automatic recovery, and stream trimming, configurable through new environment variables for batching, timeouts, and stream limits.
- **Automated Changelog Generation** ([#184](https://github.com/sofatutor/llm-proxy/pull/184)): GitHub Actions workflow that generates changelog entries on PR approval using OpenAI API.

### Changed

- **Documented Redis Config** ([#187](https://github.com/sofatutor/llm-proxy/pull/187)): Updated Docker compose and twelve documentation files to refer to the unified REDIS_ADDR configuration so deployments and guides stay aligned with the new Redis setup.
- **Redis Streams Documentation** ([#185](https://github.com/sofatutor/llm-proxy/pull/185)): Expanded the instrumentation docs with comprehensive Redis Streams configuration guidance, covering environment variable defaults, usage examples, and deployment comparisons to simplify observability.
- **Enhanced CHANGELOG.md** ([#184](https://github.com/sofatutor/llm-proxy/pull/184)): Transformed 79 PR entries from basic titles to detailed entries with descriptions.
- **December 2025 Documentation Cleanup** ([#183](https://github.com/sofatutor/llm-proxy/pull/183)): Major documentation reorganization reducing ~30 top-level items to 8 collapsible sections (Getting Started, Architecture, Admin UI, Guides, Database, Observability, Deployment, Development). Updated technical debt docs marking PostgreSQL, migrations, distributed rate limiting, and cache invalidation as resolved. Bumped brownfield architecture to v2.0 with AWS ECS production deployment section. Added Jekyll front matter to all pages.

### Fixed

- **Lint os.Unsetenv** ([#187](https://github.com/sofatutor/llm-proxy/pull/187)): Handles os.Unsetenv return values in config tests to satisfy errcheck.

## December 02, 2025

### Added

- **Database Migration System Epic** ([#147](https://github.com/sofatutor/llm-proxy/pull/147)): Complete stories 1.1 (Goose library integration) and 1.2 (initial schema migrations). Implemented goose-based migration runner with embedded Go API, transaction support, and SQLite/PostgreSQL compatibility. Added SQL migrations for projects, tokens, audit_events tables with up/down support and version tracking via `goose_db_version` table.
- **Redis-Backed Distributed Rate Limiting** ([#151](https://github.com/sofatutor/llm-proxy/pull/151)): Horizontal scaling support with Redis-backed rate limiter using atomic Lua scripts for INCR+EXPIRE operations. Configurable via `DISTRIBUTED_RATE_LIMIT_*` environment variables with automatic fallback to in-memory limiter. Added health check integration and comprehensive Redis connection management.
- **PostgreSQL Driver Support** ([#153](https://github.com/sofatutor/llm-proxy/pull/153)): Production database support with pgx driver and driver selection factory pattern. Configurable via `DATABASE_DRIVER` (sqlite/postgres) and `DATABASE_URL` for PostgreSQL connection strings. All stores implement PostgreSQL-compatible queries with `$1` parameter placeholders.
- **PostgreSQL Docker Compose & Integration Tests** ([#156](https://github.com/sofatutor/llm-proxy/pull/156)): Production-like development environment with `docker-compose.postgres.yml`, health checks, automatic schema initialization. Added `scripts/run-postgres-integration.sh` for integration testing against real PostgreSQL, plus CI workflow for PostgreSQL validation.
- **Conditional PostgreSQL Compilation** ([#158](https://github.com/sofatutor/llm-proxy/pull/158)): Build tags for optional PostgreSQL support via `factory.go` (SQLite only), `factory_postgres.go` (postgres tag), and `factory_postgres_stub.go`. Default binary ~31MB without PostgreSQL, ~37MB with. Added `POSTGRES_SUPPORT` Dockerfile arg and CI testing for both variants.
- **Encryption for Sensitive Data at Rest** ([#160](https://github.com/sofatutor/llm-proxy/pull/160)): AES-256-GCM encryption for API keys with `enc:v1:` prefix, SHA-256 token hashing for lookup with bcrypt verification. Added `SecureProjectStore`, `SecureTokenStore`, `SecureRevocationStore`, `SecureRateLimitStore` wrappers. New `llm-proxy migrate encrypt` and `encrypt-status` CLI commands. Configurable via `ENCRYPTION_KEY` environment variable.
- **Per-Token Cache Hit Tracking** ([#161](https://github.com/sofatutor/llm-proxy/pull/161)): Async cache statistics aggregation with buffered channel, 5-second flush intervals or 100-event batches. Added `cache_hit_count` column via migration `00003_add_cache_hit_count.sql`. Admin UI displays CACHED | UPSTREAM / LIMIT badges. Configurable via `CACHE_STATS_BUFFER_SIZE` (default 1000).
- **Core Package README Documentation** ([#168](https://github.com/sofatutor/llm-proxy/pull/168)): Comprehensive READMEs for `internal/server`, `internal/proxy`, `internal/token`, `internal/database` with consistent structure: Purpose, Architecture (mermaid diagrams), Key Types, Configuration, Testing, Troubleshooting, Related Packages.
- **Infrastructure Package README Documentation** ([#169](https://github.com/sofatutor/llm-proxy/pull/169)): Comprehensive READMEs for `internal/eventbus`, `internal/dispatcher`, `internal/audit`, expanded `internal/logging`. Added mermaid diagrams for event flow and dispatcher architecture.
- **Log Search Guide & CLI Helper** ([#170](https://github.com/sofatutor/llm-proxy/pull/170)): New `docs/logging.md` with structured field conventions and reference table. Added `scripts/log-search.sh` CLI helper with documented jq queries, Loki/LogQL, Elasticsearch/KQL, and Datadog examples.
- **User Documentation Suite** ([#171](https://github.com/sofatutor/llm-proxy/pull/171)): New guides for `docs/installation.md`, `docs/configuration.md`, `docs/token-management.md`, `docs/troubleshooting.md`, `docs/performance.md`. Expanded Admin UI docs with `docs/admin/index.md`, projects, tokens, quickstart, and screens documentation.
- **AWS ECS Deployment Architecture RFC** ([#173](https://github.com/sofatutor/llm-proxy/pull/173)): New `docs/architecture/planned/aws-ecs-cdk.md` with ECS Fargate, Aurora PostgreSQL Serverless v2, ElastiCache Redis architecture. Cost-optimized defaults ~$130/month with path-based routing for dual-port architecture.

### Changed

- **PostgreSQL Documentation** ([#157](https://github.com/sofatutor/llm-proxy/pull/157)): New database selection guide comparing SQLite vs PostgreSQL use cases, troubleshooting guide for common PostgreSQL issues, and comprehensive configuration documentation for connection pooling, SSL, and performance tuning.
- **HMAC-SHA256 Token ID Hashing in Redis** ([#159](https://github.com/sofatutor/llm-proxy/pull/159)): Security fix replacing raw token IDs in Redis rate limit keys with HMAC-SHA256 hashes (first 16 hex characters). Added `KeyHashSecret` config and `DISTRIBUTED_RATE_LIMIT_KEY_SECRET` environment variable. Backward compatible—without secret uses plaintext.
- **Documentation Cleanup & Reorganization** ([#172](https://github.com/sofatutor/llm-proxy/pull/172)): Reorganized `docs/issues/` into `done/`, `planned/`, `backlog/` subdirectories. Deleted ~3,800 lines of redundant/stale documentation. Added GitHub Pages link to README.

## November 11, 2025

### Added

- **Technical Debt Documentation & Epic Breakdowns** ([#141](https://github.com/sofatutor/llm-proxy/pull/141)): Comprehensive documentation of technical debt with brownfield architecture, technical debt register (13 items across 4 priorities), and BMad epic breakdowns with 24 sub-issues. Created 8 parent issues and actionable stories with effort estimates, dependencies, and risk mitigation plans.
- **GitHub Copilot Custom Agents** ([#142](https://github.com/sofatutor/llm-proxy/pull/142)): Seven specialized AI agents for different development roles: dev (full stack developer with TDD), po (product owner), qa (test architect), architect (system architect), pm (product manager), sm (scrum master), and analyst (business analyst). Each agent includes persona, principles, and project-specific context.
- **Database Migration System with Goose** ([#143](https://github.com/sofatutor/llm-proxy/pull/143)): Implemented migration runner using goose with embedded Go API, transaction support, and SQLite/PostgreSQL compatibility. Includes 13 test cases with 90.2% coverage, SQL migration format with up/down support, and version tracking via goose_db_version table.
- **Schema Migration Implementation** ([#146](https://github.com/sofatutor/llm-proxy/pull/146)): Initial schema migration files for projects, tokens, and audit_events tables, plus soft deactivation columns. Replaced initDatabase() with MigrationRunner, added environment-aware path resolution, and comprehensive migration integration tests.

## September 12, 2025

### Added

- **Complete Phase 6 HTTP Caching: Metrics, Vary, Purge** ([#103](https://github.com/sofatutor/llm-proxy/pull/103)): Production-ready HTTP caching with provider-agnostic cache metrics (hits, misses, bypass, stores) exposed via `/metrics` endpoint. Implemented full Vary header handling with per-response driven cache key generation honoring upstream Vary headers. Added cache purge infrastructure with exact key and prefix-based purging interfaces.
- **Cache Purge Management Endpoint & CLI** ([#107](https://github.com/sofatutor/llm-proxy/pull/107)): New `POST /manage/cache/purge` endpoint protected by management token with exact and prefix purge support. Added `llm-proxy manage cache purge` CLI command with method, URL, and optional prefix flags. Includes `ActionCachePurge` audit action for tracking cache operations and exported cache key generation functions.

### Changed

- **Phase 6 Cache Documentation Polish** ([#108](https://github.com/sofatutor/llm-proxy/pull/108)): Updated CLI reference with cache purge command response formats and examples. Documented cache metrics counters in instrumentation docs with header clarifications. Enhanced architecture docs with per-response Vary cache key strategy and operations purge section.

## September 11, 2025

### Added

- **Project Active Guard Middleware** ([#94](https://github.com/sofatutor/llm-proxy/pull/94)): Optional proxy guard that denies requests for inactive projects with 403 Forbidden and `project_inactive` error code. Configurable via `LLM_PROXY_ENFORCE_PROJECT_ACTIVE` (default true), ready for caching with TTL settings.
- **Proxy Audit Events & OpenAPI Updates** ([#95](https://github.com/sofatutor/llm-proxy/pull/95)): Comprehensive audit logging for proxy lifecycle actions including project inactive denials (403) and database errors (503). Updated OpenAPI spec with 403/503 error schemas, `ErrorResponse` schema, and bulk token revoke endpoint documentation.
- **Phase 5 E2E Test Implementation** ([#98](https://github.com/sofatutor/llm-proxy/pull/98)): New Playwright specs for audit, workflows, and cross-feature testing. Projects default to active on create; token creation forbidden for inactive projects. Admin UI enhancements with conditional action buttons based on project/token state.

### Changed

- **Phase 5 Documentation Updates** ([#99](https://github.com/sofatutor/llm-proxy/pull/99)): Enhanced architecture docs with data flow diagrams, lifecycle management components. Updated README features section and CLI documentation to accurately distinguish CLI-available vs API-only operations. Marked Phase 5 as completed in PLAN.md.

## September 10, 2025

### Added

- **Management API Extensions** ([#85](https://github.com/sofatutor/llm-proxy/pull/85)): Individual token management (GET/PATCH/DELETE `/manage/tokens/{id}`), bulk token revoke for projects, and enhanced project controls (`is_active` toggle, `revoke_tokens` flag). Includes critical security fix for missing authentication middleware on `/manage/projects` endpoint.
- **Admin UI Enhancements with Playwright E2E** ([#93](https://github.com/sofatutor/llm-proxy/pull/93)): Token views (show/edit/update/revoke), project bulk revoke, status badges, and HTML form method override middleware. Complete Playwright E2E testing setup with CI workflow, fixtures for login/seed flows, and ephemeral DB per run.

## August 15, 2025

### Added

- **Phase 6 HTTP Caching** ([#87](https://github.com/sofatutor/llm-proxy/pull/87)): Redis-backed shared HTTP response cache with in-memory fallback. Opt-in via standard headers (public/s-maxage/max-age), RFC-aligned behavior. Streaming capture-and-store, optional POST caching via request Cache-Control, auth-aware public reuse, upstream conditional revalidation (If-None-Match/If-Modified-Since), and exact client-forced TTL window via key suffix.

### Changed

- **Phase 6 Documentation Consolidation** ([#91](https://github.com/sofatutor/llm-proxy/pull/91)): Updated README, architecture, features, CLI reference, and instrumentation docs with comprehensive HTTP caching coverage including Redis backend, streaming support, and benchmark tool cache flags.

### Fixed

- **HTTP Cache & Streaming Fixes** ([#92](https://github.com/sofatutor/llm-proxy/pull/92)): Fixed cache status header ordering so `modifyResponse` correctly sets "stored" status. Restored proper cache opt-in logic honoring client Cache-Control headers. Added early return for streaming responses to prevent cache/metrics processing. Fixed duplicate error count increments.

## August 14, 2025

### Added

- **Audit Events Admin UI** ([#66](https://github.com/sofatutor/llm-proxy/pull/66)): Comprehensive audit event management interface with paginated list, time range/action/outcome/actor filtering, full-text search, event detail view, and navigation integration for security investigations and compliance auditing.
- **Token & Project Soft Deactivation** ([#76](https://github.com/sofatutor/llm-proxy/pull/76)): Database foundation with `is_active`/`deactivated_at` columns, complete RevocationStore implementation (individual, batch, project-wide, expired token revocation), and idempotent soft deletion patterns.
- **Developer Documentation** ([#73](https://github.com/sofatutor/llm-proxy/pull/73)): New `code-organization.md` and `testing-guide.md` guides. Updated architecture docs for async event system, enhanced CONTRIBUTING.md with TDD workflow.
- **Cursor Rules** ([#74](https://github.com/sofatutor/llm-proxy/pull/74)): Repo-aligned Cursor rule documents for PRD generation, task breakdown, and task progress tracking with Go-specific workflows.
- **GitHub Pages Planning** ([#77](https://github.com/sofatutor/llm-proxy/pull/77)): PRD and task breakdown for marketing site, CI coverage publishing, and Admin UI screenshots.

## August 13, 2025

### Added

- **Async Observability Pipeline** ([#41](https://github.com/sofatutor/llm-proxy/pull/41)): Complete pluggable dispatcher architecture with File, Lunary, and Helicone backends. Enhanced CLI for dispatcher configuration, batching with exponential backoff retry, graceful shutdown, and background daemon mode.
- **Audit Logging with Client IP Tracking** ([#64](https://github.com/sofatutor/llm-proxy/pull/64)): Comprehensive audit logging for security-sensitive events with client IP capture (X-Forwarded-For, X-Real-IP fallback) and database storage enabling firewall rule derivation and security analytics.
- **Structured Logging Foundation** ([#56](https://github.com/sofatutor/llm-proxy/pull/56)): Context-aware structured logging with Request/Correlation ID propagation middleware. Helicone manual-logger cost tracking compatibility. Token counting for 4o/omni/o1 models using `o200k_base` encoding.

### Changed

- [docs] Update logging, context propagation, and audit logging documentation ([#72](https://github.com/sofatutor/llm-proxy/pull/72))
- [logging] Replace ad-hoc logging with structured zap logging across codebase ([#71](https://github.com/sofatutor/llm-proxy/pull/71))
- [docs] Add comprehensive audit logging documentation ([#69](https://github.com/sofatutor/llm-proxy/pull/69))
- **Docker Optimization** ([#58](https://github.com/sofatutor/llm-proxy/pull/58)): Lean runtime image with non-root user, healthcheck, volumes. Added GHCR build/push CI workflow, Makefile docker targets, and docker-compose security hardening with Postgres scaffold.
- **Phase 5/6 Documentation Refresh** ([#48](https://github.com/sofatutor/llm-proxy/pull/48)): Linked issue docs to GitHub issues, marked completed Phase 5 items as done, added AWS CDK/Helm deployment guidance, and structured agent instruction files.

## July 03, 2025

### Changed

- **Public API Documentation** ([#42](https://github.com/sofatutor/llm-proxy/pull/42)): Reorganized and expanded project documentation, consolidated agent guidance for improved clarity and efficiency.

## June 04, 2025

### Added

- **Async Event Bus Implementation** ([#34](https://github.com/sofatutor/llm-proxy/pull/34)): Full async event bus with fan-out subscriber support, Redis implementation for distributed delivery, metrics, batching, and retry logic. New `dispatcher` CLI command for JSONL event logging and `--file-event-log` flag. Fixed OpenAI token counting using `tiktoken-go` for accurate prompt/completion token separation.

### Changed

- **Copilot Agent Environment** ([#37](https://github.com/sofatutor/llm-proxy/pull/37)): Refactored workflow for robust, cache-enabled, docs-aware development. Same Go version and caching as main CI, multi-level caching for modules/build/tools, non-blocking validation steps, and comprehensive environment summary.

### Reverted

- **Test Coverage for PR34** ([#40](https://github.com/sofatutor/llm-proxy/pull/40)): Reverted ineffective coverage additions from PR#39.

## May 25, 2025

### Added

- **Benchmark Tool Core** ([#29](https://github.com/sofatutor/llm-proxy/pull/29)): Robust CLI for performance and load testing with concurrent request handling, flexible flag parsing, and detailed latency metrics (overall, upstream, proxy). Supports worker pool for concurrent requests and debug output.

- **Short-Lived Tokens** ([#30](https://github.com/sofatutor/llm-proxy/pull/30)): Token durations now support 1 minute to 365 days (previously 1 hour minimum). UI, backend, and API all support granular duration selection. Added CLI `--config` flag for API provider configuration.

- **Async Observability Middleware** ([#33](https://github.com/sofatutor/llm-proxy/pull/33)): Generic async observability middleware with in-memory event bus. Configurable via `OBSERVABILITY_ENABLED` and `OBSERVABILITY_BUFFER_SIZE` environment variables. Wired into server and proxy components.

### Changed

- **Issue-Based Workflow Migration** ([#28](https://github.com/sofatutor/llm-proxy/pull/28)): Migrated to fully issue-based workflow with all phases tracked in `docs/issues/`. WIP.md and PLAN.md now serve as high-level indices. Automated release workflow via Makefile/GitHub Actions and SecOps with daily security scans.

- **Async Event Bus Architecture** ([#31](https://github.com/sofatutor/llm-proxy/pull/31)): Replaced synchronous file logging with modern, extensible, non-blocking observability pipeline. Event bus supports in-memory/Redis backends, batching, retries, and multiple subscribers. Cleanly separates app logs (zap) from instrumentation/event logs.

## May 24, 2025

### Added

- **Metrics & Readiness Probes** ([#23](https://github.com/sofatutor/llm-proxy/pull/23)): Added `/ready`, `/live`, and `/metrics` endpoints for health checks and Kubernetes orchestration. Thread-safe proxy metrics with uptime, request counts, and error rates.

- **Rotating JSON Log System** ([#24](https://github.com/sofatutor/llm-proxy/pull/24)): Production-grade log rotation with configurable max size, backups, and age. Prevents unbounded log file growth.

- **Async External Logging Worker** ([#26](https://github.com/sofatutor/llm-proxy/pull/26)): Buffered asynchronous worker for external logging with retry logic, error handling, and fallback to local logging.

### Changed

- **Admin UI Improvements** ([#22](https://github.com/sofatutor/llm-proxy/pull/22)): Enhanced `/health` endpoint returning admin UI and backend status. Unified dashboard template with improved status cards, project names in token list, and auto-refreshing backend status.

- **Issue-Based Workflow** ([#21](https://github.com/sofatutor/llm-proxy/pull/21)): Migrated to fully issue-based workflow with `docs/issues/` for tracking all phases. WIP.md and PLAN.md now serve as high-level indices. Automated release workflow and SecOps with daily security scans.

## May 23, 2025

### Added

- **Admin UI Foundation** ([#19](https://github.com/sofatutor/llm-proxy/pull/19)): Complete web interface as separate optional server (port 8081) with zero impact on main proxy performance. Modern Bootstrap 5 dashboard with statistics overview, project management (CRUD), and token management using Gin framework. Includes CLI integration (`llm-proxy admin-server`), graceful shutdown, and security-focused token handling.

### Fixed

- **Template Inheritance** ([#20](https://github.com/sofatutor/llm-proxy/pull/20)): Resolved "template undefined" errors causing blank pages in admin UI. Implemented flexible glob patterns for automatic template discovery, unique template block names, and dynamic template resolution.

## May 22, 2025

### Added

- **Management API Foundation** ([#18](https://github.com/sofatutor/llm-proxy/pull/18)): Complete management API endpoints for `/manage/projects` (CRUD) and `/manage/tokens` (GET, POST) with security enhancements. Token list endpoints return sanitized responses without exposing actual token values. Parallel test infrastructure using GitHub Actions test matrix.

- **Retry Logic & Circuit Breaker** ([#17](https://github.com/sofatutor/llm-proxy/pull/17)): Minimal retry logic for transient upstream failures with conservative backoff, simple circuit breaker to protect proxy when upstream is down, and validation scope enforcement (token, path, method only). Zero impact on latency for healthy traffic.

- **Transparent Proxy Core** ([#16](https://github.com/sofatutor/llm-proxy/pull/16)): Created `internal/api` package centralizing shared types and utilities. Enhanced proxy with streaming, allowlist, error handling, and metrics. Added new API endpoints (`/v1/audio/speech`, `/v1/threads`, `/v1/messages`, `/v1/runs`) and OPTIONS method to config.

- **Robust CLI** ([#15](https://github.com/sofatutor/llm-proxy/pull/15)): Production-ready CLI with setup command (interactive/non-interactive config), server command (foreground/daemon mode, PID file management), and OpenAI chat command (streaming responses, verbose mode, readline support). Comprehensive help output and usage documentation.

### Changed

- **Documentation Update** ([#14](https://github.com/sofatutor/llm-proxy/pull/14)): Updated project plan and architecture documentation for new CLI, management API, logging/monitoring features, and proxy configuration. Added `/health` endpoint for container orchestration.

## May 21, 2025

### Added

- **SQLite Database Layer** ([#8](https://github.com/sofatutor/llm-proxy/pull/8)): Complete SQLite database layer for projects and tokens with comprehensive test suite (100% coverage), utility functions for database operations and maintenance.

- **Token Management System** ([#9](https://github.com/sofatutor/llm-proxy/pull/9)): Comprehensive token management with secure UUID v7 generation (`tkn_` prefix), validation system, expiration management, soft/hard revocation, rate limiting, and performance-optimized caching via unified TokenManager interface.

- **Transparent Proxy Architecture** ([#10](https://github.com/sofatutor/llm-proxy/pull/10)): Core transparent proxy using `httputil.ReverseProxy` with middleware-based request processing, token validation, authorization header replacement, streaming responses (SSE), configurable endpoint/method allowlists, connection pooling, and comprehensive error handling.

- **API Allowlists & Token Validation** ([#11](https://github.com/sofatutor/llm-proxy/pull/11)): YAML configuration for API provider endpoints/methods, allowlist-based transparent proxying, token validation with caching, header manipulation, metadata extraction, and streaming response pass-through.

- **JSON File Logger** ([#13](https://github.com/sofatutor/llm-proxy/pull/13)): JSON logger with optional file output, integrated with server and proxy components.

## May 20, 2025

### Added

- **Project Foundation** ([#1](https://github.com/sofatutor/llm-proxy/pull/1)): Initial project setup including Dockerfile, devcontainer configuration, Makefile for common tasks, GitHub Actions workflows for CI/CD (lint, test, build, Docker), issue templates, and SQLite schema for projects/tokens.

- **Directory Structure** ([#2](https://github.com/sofatutor/llm-proxy/pull/2)): Created internal directories with placeholder README files explaining each component's purpose.

- **Project Configuration** ([#3](https://github.com/sofatutor/llm-proxy/pull/3)): Added test coverage targets and API doc generation to Makefile, comprehensive README with usage instructions, and `.env.example` with configuration options.

- **Application Setup** ([#4](https://github.com/sofatutor/llm-proxy/pull/4)): Implemented application entry point with CLI flag parsing, configuration management via environment variables, basic HTTP server with health check endpoint, and tests for config/server packages.

- **CI/CD & Docker** ([#5](https://github.com/sofatutor/llm-proxy/pull/5)): Added golangci-lint configuration, enhanced GitHub Actions with dependency management and formatting checks, improved Docker workflow with caching, updated Dockerfile with non-root user and volumes, created docker-compose.yml, and comprehensive OpenAPI 3.0 specification.

- **Security & Documentation** ([#6](https://github.com/sofatutor/llm-proxy/pull/6)): Enhanced `.env.example` with security settings, improved `.gitignore` for sensitive files, hardened Dockerfile with non-root execution and health checks, added security best practices documentation (`docs/deployment/security.md`), architecture documentation with diagrams, and CONTRIBUTING.md with TDD focus.

### Changed

- **Architecture Documentation** ([#7](https://github.com/sofatutor/llm-proxy/pull/7)): Revised implementation plan to clarify generic API proxy architecture (not OpenAI-specific), added whitelist/allowlist approach for valid API URIs and HTTP methods.
