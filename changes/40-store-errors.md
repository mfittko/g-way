### Changed

- Breaking: during a database failure, `/v1` answers 503 instead of 401 `invalid_token`, see [Database Failures](docs/guides/troubleshooting.md#database-failures) (#40)
- Breaking: `/manage` and `/enroll` answer 500 instead of 404 if a read fails, see [Database Failures](docs/guides/troubleshooting.md#database-failures) (#40)
- The project and token pages of the admin UI show "not found" only for a missing record (#40)
