### Changed

- New tokens hold 128 random bits. Replace older tokens if others could read your database, token lists or logs, see [the steps](docs/security/encryption.md#tokens-from-earlier-versions) (#48)
- With `ENCRYPTION_KEY`, the Management API and the admin UI show `****` in place of the token hash (#48)
- The dialogs that revoke or reactivate a token show the token ID and the project (#48)
- The log entry `token created` has the field `token_id` and no longer a part of the token (#48)
