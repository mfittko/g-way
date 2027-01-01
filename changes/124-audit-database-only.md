### Fixed

- Breaking: an empty `AUDIT_LOG_FILE` turns only the file off, and the events go to the database. To turn the audit off, set `AUDIT_ENABLED=false` (#124)
- Breaking: the server does not start with an empty `AUDIT_LOG_FILE` and `AUDIT_STORE_IN_DB=false`, see [Enabling and Disabling](docs/deployment/security.md#enabling-and-disabling) (#124)
