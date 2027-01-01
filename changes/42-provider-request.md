### Changed

- Breaking: the provider no longer receives the `OpenAI-Organization` and `OpenAI-Project` of the client, see [Billing Headers](docs/deployment/security.md#billing-headers) (#42)
- Breaking: the proxy no longer sends `X-Forwarded-For` and removes more forwarding headers and invalid query parameters, see [API Security](docs/deployment/security.md#api-security) (#42)
- Breaking: a request gets 400 if a `param_whitelist` name occurs twice or in another letter case, see [Parameter Names](docs/guides/api-configuration.md#parameter-names) (#42)
