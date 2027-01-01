### Fixed

- SIGTERM ends a server at once during its start, for example while it waits for the migration lock. Until now it ignored the signal (#106)
