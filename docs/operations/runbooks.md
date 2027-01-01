# DANS operations runbooks

These procedures use the released `dans` executable for both API and maintenance work. Keep PostgreSQL DDL and runtime credentials separate, capture every one-time token into a restricted file or secret manager, and keep the PowerDNS API inaccessible to clients.

## Initial migration and bootstrap

1. Verify the release checksum and version before it receives credentials:

   ```sh
   sha256sum --check SHA256SUMS
   chmod 0755 ./dans_v0.0.0_linux_amd64
   ./dans_v0.0.0_linux_amd64 version
   ```

2. Restrict the PowerDNS API listener to DANS, create the PostgreSQL DDL/runtime roles described in [database-roles.md](database-roles.md), and place their connection URLs in separate mounted files.
3. Check and migrate with the DDL credential. The API process never migrates at startup.

   ```sh
   dans --database-url-file /run/secrets/dans-ddl-url --output json db status
   dans --database-url-file /run/secrets/dans-ddl-url --output json db migrate
   ```

4. Apply `internal/database/privileges/runtime.sql` with the DDL role. Never give the runtime role schema ownership, `CREATE`, or migration-ledger write privileges.
5. Bootstrap exactly once with the runtime credential. The output contains the only copy of the new token, so create the destination with restrictive permissions before invoking DANS.

   ```sh
   umask 077
   dans --database-url-file /run/secrets/dans-runtime-url --output json \
     bootstrap --handle platform-admin --display-name 'Platform admin' \
     --token-label initial >operator-credential.json
   ```

6. Import the token from `operator-credential.json` into the client secret store, then remove access to the one-time output according to the organization's credential-handling policy.
7. Start only same-version API instances with the runtime credential and PowerDNS key. Keep them behind the trusted TLS ingress and wait for every `/readyz` response to become 200 before admitting management traffic.

Bootstrap is serialized and only initializes an empty installation. There is no HTTP bootstrap or recovery endpoint.

## Backup

Back up DANS and authoritative PowerDNS as a coordinated pair. Stop or drain every DANS writer, then coordinate any other permitted PowerDNS writer so neither store changes until both backups are captured. PowerDNS backup steps depend on its configured backend; use that backend's supported consistent-backup procedure, including zone metadata and any key material, and verify the copy can be restored. Do not hot-copy an active SQLite database. The two stores have no shared atomic snapshot, so record their capture times and treat unquiesced copies as potentially inconsistent.

Use a PostgreSQL role permitted to make backups and a format that the restore procedure has tested. A custom-format DANS example is:

```sh
umask 077
pg_dump --format=custom --file=dans-2026-08-14.dump --dbname=service=dans-backup
pg_restore --list dans-2026-08-14.dump >/dev/null
sha256sum dans-2026-08-14.dump >dans-2026-08-14.dump.sha256
```

The rate-limit Redis holds only disposable bucket state. Do not back it up or restore it; an empty Redis simply starts every identity with full buckets.

Store the database dump, its checksum, the matching PowerDNS backup and verification record, DANS version, and expected schema status together under restricted access. Both backups are security-sensitive: DANS contains token digests and authorization/audit history, while PowerDNS may contain DNSSEC or TSIG secrets. While managed TSIG mode is on, DANS stores TSIG secrets in plaintext, so DANS backups and every restore copy hold live zone-transfer secrets; protect them like the PowerDNS key material. A restore brings back the managed keys and attachments of the backup, so read `dans tsig-keys drift` after restore finalization and resync only what should match. Regularly restore both to isolated stores, run `dans db status` with the matching binary, and verify database row counts and constraints plus the deployment's required zones, records, metadata, and keys before calling the pair verified. Keep raw backups and restore diagnostics out of CI-visible output and artifacts.

## Restore finalization

Never start an API instance against restored state before finalization and authoritative preflight.

1. Stop every DANS API instance and block ingress traffic. Keep other PowerDNS writers quiesced while the backup pair is made or selected.
2. Restore the verified database backup into a clean, isolated database using the matching DANS release and reapply the runtime grants. Restore the paired PowerDNS backup into a separate authoritative instance using its backend-specific procedure. Keep every DANS instance for these restored stores stopped; do not point ingress or a background instance at them yet.
3. Before admission, compare the expected zone inventory, required metadata and key material, and representative forward and PTR answers against the captured source inventory. Verify that DANS zone bindings correspond to the restored authoritative zones. If any required item is missing or mismatched, keep DANS stopped and repair or reseed the authoritative copy. These checks sample the deployment's relevant state; they do not prove every record or an atomic cross-store snapshot.
4. Select an existing enabled operator by UUID or handle and finalize with the runtime database credential:

   ```sh
   umask 077
   dans --database-url-file /run/secrets/dans-runtime-url --output json \
     restore finalize --handle platform-admin --token-label after-restore \
     --confirm >replacement-credential.json
   ```

5. Store the replacement secret immediately. Finalization revokes every token in the restored state and emits exactly one new operator token; all old client secrets must now receive HTTP 401.
6. Configure restored DANS to use only the restored PowerDNS endpoint. Start only the matching release, wait for readiness on every instance, verify the replacement credential authenticates as the same operator, and confirm captured pre-restore credentials receive HTTP 401 before reopening the TLS ingress. Check that expected identity, delegation, and audit history survived the database restore; make one authorized test write and verify it reaches the restored authoritative instance only.

A standard PostgreSQL restore preserves the installation metadata and cannot be recognized automatically as a copy. The stop → paired restore → authoritative preflight → offline finalize → start order is therefore an operator-enforced boundary, not a readiness check that detects an accidental early start or arbitrary mismatched zones. The integration gate rehearses this sequence against disposable PostgreSQL 16 and 18 databases and a SQLite-backed PowerDNS fixture; production PowerDNS backup and recovery remain backend-specific operator procedures.

If finalization fails, keep every instance stopped, preserve its diagnostic and database logs, and retry only after correcting the durable database problem. The command is intentionally unavailable over HTTP.

## Token rotation and offline recovery

An authenticated identity rotates its own token by creating the replacement first, deploying that secret to every client, testing it, and only then revoking the old token ID:

```sh
printf '%s\n' '{"label":"automation-2026-08"}' |
  dans --output json me token-create --data - >new-token.json

# Configure the new token, verify `dans me get`, then revoke the old ID.
dans me token-revoke OLD_TOKEN_UUID
```

The token plaintext appears only in `new-token.json`. Token revocation is permanent and immediate at the next authorization decision point. Operators can use `dans identities tokens create IDENTITY_ID --data FILE` and `revoke` for another identity under the same create-before-revoke sequence.

If every usable operator token is lost, stop relying on the API and issue a token only for an existing enabled operator through the offline runtime-database path:

```sh
umask 077
dans --database-url-file /run/secrets/dans-runtime-url --output json \
  recover operator-token --handle platform-admin --token-label recovery-2026-08 \
  >recovery-credential.json
```

Recovery cannot create, enable, or promote an identity. Investigate and audit why recovery was needed, store the replacement secret, create normally rotated tokens, and revoke any recovered token no longer required.

## Coordinated upgrade and rollback

DANS v1 does not support mixed-version rolling upgrades. Follow [coordinated-upgrades.md](coordinated-upgrades.md): verify a backup, drain and stop all old instances, run the target binary's `dans db migrate` with the DDL role, reapply runtime grants, start only the target version, and reopen traffic only after readiness succeeds.

Before a migration, rollback may restart the previous version. After a migration, an in-place binary downgrade is unsupported: restore the matching verified DANS/PowerDNS backup pair, pass authoritative preflight, run restore finalization, and start only the matching older binary. Authoritative DNS continues serving while the DANS management plane is unavailable; if restoring PowerDNS is required, plan its backend-specific availability impact separately.

The migration that introduces managed TSIG mode drops the TSIG key descriptions recorded by earlier releases; the keys and their `TSIG-ALLOW-AXFR` values in PowerDNS are untouched, and the mode starts `off`. Only the paired rollback restore above brings the descriptions back. Export them first (for example with `dans --output json tsig-keys list` on the old release) if you need to keep them.

## Rate-limit Redis outage

When rate limiting is enabled and Redis is unreachable, returns errors, or answers slower than `rate_limit_redis_timeout`, DANS fails open: it admits requests unmetered, including DNS mutations, and keeps reporting ready. Authorization, audit, and PowerDNS behavior are unchanged; only throttling stops.

1. Detect the outage from the structured logs. Each instance logs one `rate_limit.fail_open` warning when an outage starts, then at most one more every 10 seconds with a `suppressed` count of the admissions it did not log individually. The `reason` field is `timeout`, `connection`, or `script`; it never contains the Redis address or credentials. Access-log entries for affected requests carry `"rate_limit":"unmetered"`. Alert on any `rate_limit.fail_open` event.
2. Check Redis from a host on its private network (`redis-cli -u "$(cat /secure/dans/redis-url)" --no-auth-warning ping`, or the orchestrator's health status). A `script` reason usually means the Redis ACL does not allow the bucket script's commands or keys; compare it with the documented ACL line.
3. Restore Redis: restart it, or replace it with an empty instance. Nothing needs to be recovered from the old instance. DANS needs no restart; every instance reconnects on its next request.
4. Confirm recovery: each instance logs one `rate_limit.recovered` event with `unmetered_admissions`, the total admitted without metering during the outage, and access-log entries return to `admitted` or `throttled`.

While Redis is down, the per-instance `max_concurrent_requests` limit remains the only overload control. If unmetered traffic is a concern during a long outage, reduce that limit or restrict ingress rather than disabling DANS. Requests whose cost exceeds a bucket's capacity are still rejected with `413`, because that check needs no Redis.

## Failed or unknown DNS mutation

Never automatically retry a mutation whose audit result is `failed` or `unknown`. An unknown result means PowerDNS may already have committed it.

1. Export immutable evidence and preserve the request and operation identifiers:

   ```sh
   dans audit export --result unknown >unknown-events.ndjson
   dans audit export --result failed >failed-events.ndjson
   ```

2. Inspect current state through DANS reads and, where applicable, an authoritative DNS query. For an RRset:

   ```sh
   dans --output json rrsets get ZONE_ID owner.example.com. A
   dig @authoritative.example owner.example.com. A
   ```

3. Compare the observed state with the sanitized audit summary and intended complete RRset. Do not infer success solely from a client timeout.
4. If another write is required after the state is understood, submit it explicitly. It becomes a new operation with a new durable intent; DANS never replays the earlier operation.

A successful PowerDNS zone-creation response followed by a local binding failure is recorded as an `unknown` outcome with response class `binding_error`. The affected instance stays unready so the unmanaged lifetime cannot be missed. Preserve the response and audit evidence, inspect the zone through DANS, create or verify the matching active binding with `dans bindings create --data FILE`, and confirm every `binding_error` incident is reconciled. Then restart only the affected instance to clear its sticky lifecycle alarm and wait for `/readyz` before returning it to service.

For a failed or unknown zone deletion, the old binding stays retired and all of its delegations stay revoked. Observe it first:

```sh
dans bindings observe RETIRED_BINDING_UUID
```

Then choose exactly one operator action:

- If the zone is absent, run `dans bindings confirm-absent RETIRED_BINDING_UUID`.
- If it is present and must be deleted, run `dans bindings retry-delete RETIRED_BINDING_UUID`; this creates one new audited deletion attempt.
- If a present or recreated zone must remain managed, create `rebind.json` containing `{"zone_id":"CURRENT_POWERDNS_ZONE_ID"}` and run `dans bindings rebind RETIRED_BINDING_UUID --data rebind.json`.

A rebind creates a new generation with no inherited delegations. Never reactivate the retired binding or copy its old grants; create new delegations only after independently reviewing the new zone lifetime.

## Recover an AXFR source rollout

Alert on `dans.powerdns_axfr_write.rejected`: a client tried to change `ALLOW-AXFR-FROM` through the PowerDNS-compatible API while managed AXFR source mode was on. Move the client to the managed zone routes.

A group update is saved before its per-zone writes. If A succeeded, B failed or is unknown, and C was not attempted, do not assume the old access was revoked on B or C. Inspect the saved group and its usage, the audit outcomes and `dans axfr-groups drift`. A failed read means unknown, not clean. Review pending removals first. Confirm that each zone still represents the same zone lifetime, especially after any direct upstream delete and recreation that DANS could not observe.

Check whether a missing source was intentionally revoked before resyncing, since resync restores it. If the only drift is missing sources supplied exclusively by one group, you can detach that group without restoring them. This also lets you undo a saved attachment that PowerDNS rejected. Missing sources needed by other groups or already obsolete entries still block detach. Any managed drift blocks attach.

If PowerDNS confirms a zone has vanished, detach its recorded groups. If a failed final detach left only ownership, run a zone-scoped resync to clear it, then repeat the deployment drift check.

Use `dans zones axfr-sources resync ZONE_ID --confirm` for one reviewed zone or `dans axfr-groups resync --confirm` for all recorded zones. Re-read drift and verify transfers from expected and removed clients. A pre-existing address, `AUTO-NS`, server-wide allowance or TSIG can still authorize a transfer independently. Never reset the mode as a repair: it leaves upstream grants intact and forgets ownership on re-enable. After restoring a matched backup pair, inspect drift before making changes. See [AXFR sources](../api.md#managed-axfr-sources).

## TSIG keys and direct PowerDNS writes

Whether DANS manages TSIG keys is a deployment-wide **TSIG mode**, stored in the database and `off` by default. See [the API reference](../api.md#tsig-keys-and-transfer-keys) for what each mode does and [ADR-0015](../adr/0015-store-tsig-secrets-in-managed-mode.md) for why secrets are stored.

### While the mode is off

The `dans tsig-keys` and `dans zones transfer-keys` commands fail with `managed TSIG mode is disabled`. Manage keys through the PowerDNS-compatible `/api/v1/servers/localhost/tsigkeys` and zone metadata routes, which keep their PowerDNS behavior and audit actions. DANS stores no new secret and runs no reference scan. If the mode was on before, the database and every backup still hold the plaintext secrets of the keys managed then, until the next enable deletes them, so keep handling backups as secret material. Because there is no reference scan, a key deleted through those routes is deleted even while zones list it in `TSIG-ALLOW-AXFR`. PowerDNS keeps those values, and recreating a key with the same name silently restores transfer access for every zone that still lists it. Before recreating a deleted key name, read each relevant zone's `TSIG-ALLOW-AXFR` metadata through the compatibility route and remove the values that should not regain access.

### Enabling the mode

1. Set `feature_mode_allowed` to `true` (`DANS_FEATURE_MODE_ALLOWED=true` or `--feature-mode-allowed true`) on every DANS instance and restart them. The setting only allows enabling; it never changes the mode. It also lets operators turn on any other feature mode.
2. Confirm backups of the DANS database are handled as secret material (see [Backup](#backup)): from now on they hold live TSIG secrets.
3. Turn the mode on and check the result:

   ```sh
   dans --output json tsig mode enable --confirm
   dans --output json tsig mode show
   ```

   A `403` naming `feature_mode_allowed` means the instance that answered does not allow enabling. Enabling starts a new epoch with no managed keys or attachments; keys already in PowerDNS list as `unmanaged`.
4. Create new keys with `dans tsig-keys create` and attach them with `dans zones transfer-keys attach ZONE_ID KEY_ID`. Existing PowerDNS keys stay usable but unmanaged; DANS does not import their secrets.

While the mode is on, DANS rejects PowerDNS-compatible TSIG key writes and `TSIG-ALLOW-AXFR` metadata writes with `409`, audited as `dans.powerdns_tsig_write.rejected`, and the error names the DANS route to use. Alert on that action: it means a client still writes the old way.

To turn the mode off, run `dans tsig mode disable --confirm`. Disabling is always allowed, changes nothing in PowerDNS, and keeps the stored rows unused; the next enable deletes them. Until then the database, and every backup taken meanwhile, still holds those keys' plaintext secrets, and the keys and attachments created while the mode was on stay active in PowerDNS. Keep handling backups as secret material after disabling.

### Direct writes, drift, and resync

DANS serializes its own TSIG changes across every API instance, but writes made directly to PowerDNS or with `pdnsutil` bypass DANS and its locks. They show up as drift. DANS never repairs drift on its own.

1. Read drift for every key and attachment, or for one zone:

   ```sh
   dans --output json tsig-keys drift
   dans --output json zones transfer-keys drift ZONE_ID
   ```

   `missing_upstream`, `algorithm_mismatch`, and `secret_mismatch` describe managed state PowerDNS no longer matches. `unmanaged` items exist only in PowerDNS. A `503` means the read did not complete; it never reports a partial result as clean.
2. Decide whether the direct write was intended. If PowerDNS should match DANS, push the managed differences:

   ```sh
   dans --output json tsig-keys resync --confirm
   dans --output json zones transfer-keys resync ZONE_ID --confirm
   ```

   Resync recreates missing keys, replaces mismatched ones with the stored algorithm and secret, and merges missing attachments. It never removes or changes an unmanaged key or value. It stops at the first failure without retrying: a `502` result is a definite failure, and a `504` means the outcome is unknown, so read drift again before repeating it.
3. Remove an unmanaged value with `dans zones transfer-keys detach ZONE_ID DETACH_ID --confirm`, using the `detach_id` that `dans zones transfer-keys list ZONE_ID` reports for it, and an unmanaged key with `dans tsig-keys delete KEY_ID --confirm`.

### Rotating and deleting keys

Rotate a managed key's secret, then deploy the new secret to every secondary that uses it. The old secret stops working as soon as PowerDNS accepts the change:

```sh
umask 077
dans --output json tsig-keys rotate KEY_ID --confirm >rotated-key.json
```

The secret appears only in that output. Use `dans tsig-keys reveal KEY_ID` (audited) to read a managed key's current secret again.

Before deleting a key, check which zones list it:

```sh
dans --output json tsig-keys usage KEY_ID
dans tsig-keys delete KEY_ID --confirm
```

Delete detaches the key from every zone that lists it, then deletes it. If a detach or the deletion fails, the output lists the detached and failed zones and the key still exists (or its state is unknown after a timeout); read usage and drift before deciding on another attempt. A DANS change that waits longer than `database_lock_timeout` for another one returns `503`; read the live state before repeating it.
