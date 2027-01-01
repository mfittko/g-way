### Fixed

- A request without a valid token can no longer make the proxy read its body (#43)
- A refusal for an inactive project, a failed project check or a failed read of the provider key does not count against the limit of the token (#43)
- A Redis cache no longer returns answers of the old provider after a change of `base_url` (#43)
- The proxy publishes the event of a request whose provider answers with its own `X-PROXY-CACHE: hit` header (#43)
- The proxy publishes the event of a request whose answer ends in the middle, for example when the client leaves during a stream (#43)
- The file event log no longer estimates the tokens of a stream without `data: [DONE]` and without reported usage (#43)
