---
status: accepted
---

# Store TSIG secrets in managed TSIG mode

The previous TSIG design (D1 of `add-managed-tsig-keys`) kept PowerDNS as the only store of TSIG keys and secrets; DANS recorded only descriptions. That left DANS unable to say which keys may transfer its zones, because the PowerDNS-compatible routes and direct PowerDNS writes could change keys and `TSIG-ALLOW-AXFR` at any time. This decision reverses D1 for deployments that opt in.

DANS keeps one deployment-wide **TSIG mode** in a single database row, `off` by default, with an epoch that increases each time the mode is turned on. Each request reads the mode in its authorization snapshot ([ADR-0009](0009-use-a-database-snapshot-not-distributed-request-locks.md)), so every instance agrees and a request that read the old mode may finish under it. A configuration gate, `feature_mode_allowed`, must be true on the instance that handles a turn-on; it is shared by every feature mode, so one opt-in per deployment covers managed TSIG mode and any later mode; it never switches the mode by itself, and turning the mode off is always allowed. A per-instance flag was rejected because a rolling deploy would leave instances disagreeing.

While the mode is on, DANS stores each managed key's name, algorithm, secret, and description, and each managed zone attachment, in `tsig_managed_keys` and `tsig_managed_attachments`. Secrets are stored in plaintext: DANS has no encryption or KMS integration, and adding one is out of scope. Database backups, replicas, and restore copies therefore hold live transfer secrets from the first time the mode is turned on, and still hold them after it is turned off, until the next turn-on deletes the earlier rows. Logs, audit records, audit digests, and audit export still never contain a secret. Rows carry the epoch they were created in; queries read only the current epoch, and turning the mode on deletes earlier epochs, so keys from an earlier period are never pushed or resynced again. Turning the mode off keeps the rows but ignores them.

Every managed change commits its row change together with its audit intent before the single upstream request, and records exactly one outcome afterward ([ADR-0006](0006-persist-audit-intent-before-dns-mutations.md)). A definite failure reverts the row in the outcome transaction; an unknown outcome keeps it, so the database still holds the operator's intent, drift reports any difference, and an explicit resync applies it. Nothing is replayed automatically.

Mode switches are serialized with DANS TSIG changes by one more PostgreSQL session advisory lock, extending [ADR-0014](0014-serialize-dans-tsig-changes-with-advisory-locks.md): every DANS TSIG change takes the mode lock in shared form before its key and zone locks, and a switch takes it exclusively. A switch therefore waits for in-flight changes and blocks new ones, and both report `503` at `database_lock_timeout` without contacting PowerDNS.
