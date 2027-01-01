### Fixed

- The time filters of `/manage/audit` work on PostgreSQL and MySQL (#41)
- Long or invalid texts of a client no longer keep an event out of the audit trail on PostgreSQL and MySQL (#41)
- Requests that finish during a shutdown keep their audit events, usage counts and cache counts (#41)
- The server log has the cause of a failed project check (#41)
- MySQL stores the audit events of denied and failed `/v1` requests. It refused them until now, and they are only in the audit file (#41)
- An audit event goes to the database also if the audit file cannot be written (#41)
