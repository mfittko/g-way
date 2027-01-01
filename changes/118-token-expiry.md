### Fixed

- Breaking: tokens expire at the promised time if the server does not run in UTC. On PostgreSQL, revoke the tokens that such a server created before and create new ones (#118)
