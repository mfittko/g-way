# Authenticate first

## Status

Accepted, 2027-01-01 ([issue 43](https://github.com/mfittko/gway/issues/43), [PR 139](https://github.com/mfittko/gway/pull/139))

## Context

Until this change, the proxy checked the method, the path, the parameters and the origin of a request to `/v1/` before the token. A caller without a token could make the proxy read a body up to `MAX_REQUEST_SIZE`. A request of an inactive project counted as usage of the token, and so did a request whose project status or provider key the proxy could not read.

The base URL, the allowed paths and the parameter list were fixed for the process. [Issue 16](https://github.com/mfittko/gway/issues/16) needs them for each project, and the project is known only after the token check.

## Decision

The proxy checks each request to `/v1/` in this order and answers with the first refusal:

1. The declared length of the body.
2. An `OPTIONS` request gets 204 without a token.
3. The token, without counting the request.
4. The project.
5. The method.
6. The path.
7. The parameters of a `POST` request.
8. The origin.
9. The response cache. A hit ends here.
10. The provider key.
11. The request limit of the token. This step counts the request.

The [API configuration guide](../guides/api-configuration.md#order-of-the-checks) names the answer of each refusal. These rules belong to the order:

- The proxy reads nothing from the body before step 5.
- Only a request that the proxy sends to the provider counts as usage and publishes an event. Without `param_whitelist`, the proxy sees that a body without a declared length is too long only while it sends the body. Such a request gets 413 and counts.
- `authenticate` puts one `upstream` value with the base URL, the allowed paths and the parameter list into the request context. The path check, the parameter check, the cache key, the metrics label `route` and the director read it from there. A director call without the value panics, so that no provider key goes to a default address.

Rejected alternatives:

- Count the request in step 3 with `ValidateTokenWithTracking`. Each denied request would count as usage.
- Authenticate inside of `ObservabilityMiddleware`. This middleware reads the start of the body first. A capture that starts with the first read would need a lock, because the transport can still read the body when the handler ends.
- Use the provider of the instance when the context has no `upstream`. With issue 16, a mistake would send the key of one project to the provider of another.
- Add a provider interface or a registry. There is one implementation, and a later issue can extend the struct.

## Consequences

- Without a valid token, a denied path, method, model or origin gets 401. A request of an inactive project gets 403 `project_inactive` for these too. Both changes are breaking.
- Issue 16 can select the provider of a project at one place, in `authenticate`.
- Blocked paths and models leave no event and no audit event. The metrics and traces show them with the project.
- Each refusal of an inactive project writes an audit event, and the limit of the token no longer bounds these events. To end them, deactivate the project with `revoke_tokens: true`.
- Token data can be up to 30 seconds old in step 3. A token that has just reached its limit can still get a cached answer or the refusal of steps 4 to 8.
- The cache key contains the base URL, so the cache ignores its entries from before the update once.
- Rollback: revert the change and supersede this record. No stored data and no setting changes.
