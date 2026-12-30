# Design

## Context

See proposal.md for motivation. These existing facts shape the approach:

- The DANS TSIG routes from `add-managed-tsig-keys` keep only descriptions (`tsig_key_descriptions`) and read keys and `TSIG-ALLOW-AXFR` live from PowerDNS. Attach and detach read the metadata, merge one value, and write it back. Delete scans every zone first.
- DANS TSIG changes are serialized by PostgreSQL session advisory locks per key and per zone (ADR-0014), held on one pooled connection.
- Every forwarded mutation records an audit intent first and exactly one outcome afterward. DANS never replays an unknown outcome (ADR-0006).
- ADR-0009 computes each request's authority from one primary-database snapshot (the authorization decision point).
- An instance stays unready when it sees an incompatible schema (`multi-instance-runtime`), so the database already acts as the shared authority between instances.
- The PowerDNS-compatible routes are classified per operation in `access-classes.json` and forwarded by `forwardMutation`.
- `POST /zones` and `PUT /zones/{id}` both write `TSIG-ALLOW-AXFR` from `master_tsig_key_ids`, and `PUT` does so for any value but `null`, so an empty list clears the metadata (PowerDNS 5.1.3 `updateDomainSettingsFromDocument`). `PATCH /zones/{id}` does not touch it.
- DANS has no encryption code, and `CONTEXT.md` states that DANS never stores a TSIG secret.

## Goals / Non-Goals

**Goals:**
- One mode value that every instance agrees on at each request, with no window of mixed behavior during deployments.
- With the mode on, every DANS-routed TSIG write goes through DANS, and the database decides what PowerDNS should hold.
- Keep the existing audit, no-replay, and lock guarantees.

**Non-Goals:**
- A background reconciler or automatic drift correction.
- Encryption of stored secrets, or a KMS integration.
- Managing secondary-side TSIG (`AXFR-MASTER-TSIG`, `slave_tsig_key_ids`).
- Stopping drift from `pdnsutil` or direct backend edits. DANS can only report it.
- Importing existing PowerDNS keys when the mode is turned on.

## Decisions

### D1. The mode lives in the database
A single-row table holds `mode` (`off` or `on`), `epoch` (incremented on every turn-on), and who changed it and when. Migration creates it as `off`, epoch 0. Each request reads the mode in the same snapshot as its authorization decision point, so a request that read the old mode may finish after a switch, matching ADR-0009.

Alternatives considered:
- **A per-instance config flag.** A rolling deploy leaves instances disagreeing, and nothing records the previous mode, so clearing old rows on turn-on cannot be detected.
- **A config flag checked against the database.** Running instances go unready as soon as the first restarted instance writes the new mode, which drops capacity during rollout, and the first instance to start performs a startup side effect.

### D2. Switching the mode
`POST /api/v1/dans/tsig-mode/enable` and `POST /api/v1/dans/tsig-mode/disable` are operator-only and record management audit events `dans.tsig_mode.enable` and `dans.tsig_mode.disable`.

- **Enable** is refused with `403` unless the handling instance's configuration sets `feature_mode_allowed: true` (default `false`). In one transaction, it sets `mode = on`, increments `epoch`, and deletes every key and attachment row from earlier epochs.
- **Disable** is always allowed. It sets `mode = off` and keeps the rows, which are ignored until the next enable clears them.
- **Locks:** both operations take a mode lock that every managed TSIG change also takes, in shared form, before its key and zone locks. A switch therefore waits for in-flight managed changes and blocks new ones. Once a change holds the mode lock, it compares the mode with its request's snapshot and returns `409` when the mode is off or its epoch changed, so a change that read zones or keys before an off-and-on cycle never writes them into the new epoch.
- **The gate only blocks turning on.** An instance with the gate off still follows a mode that is already on, so instances never disagree. The operations docs state that the gate should be set the same on every instance.
- **One gate for every feature mode.** `feature_mode_allowed` (`DANS_FEATURE_MODE_ALLOWED`, `--feature-mode-allowed`) allows turning on any feature mode, and managed TSIG mode is the first. Later modes read the same setting instead of adding one variable each. The trade-off is that a deployment allowing one mode allows them all, and each mode still needs an operator's explicit, audited enable.

### D3. Mode off
The PowerDNS-compatible routes are unchanged. Every DANS TSIG route returns `409` with `DansError` "managed TSIG mode is disabled", except the mode routes. The console hides the TSIG section and transfer-key panel and shows the mode with a link to enable it. The CLI exits `1` with the same message.

Alternative considered: keeping the shipped description-only behavior while off. This was rejected to keep one TSIG model; the proposal marks it as breaking.

### D4. Data model while on
A new migration adds two tables and drops `tsig_key_descriptions`:

```
tsig_managed_keys
  id uuid PK, epoch bigint, upstream text
  name text                -- canonical key name (decoded, lowercase, dot-terminated)
  algorithm text, secret text, description text (1..1024)
  created_by / created_at, updated_by / updated_at
  UNIQUE (epoch, upstream, name)

tsig_managed_attachments
  epoch bigint, upstream text, zone_name text (canonical), key_id uuid FK
  created_by / created_at
  PRIMARY KEY (epoch, upstream, zone_name, key_id)
```

Queries always filter on the current epoch, so stale rows are never read, even if a clear failed. `secret` is plaintext. Runtime grants cover both tables. The canonical-name rules and `tsigkey` encoding from the previous change stay as they are.

### D5. Push on change
Each managed operation takes its locks, writes its rows, records an intent, sends one upstream request, and records the outcome:

| Operation | Row change | Upstream request |
|---|---|---|
| create | insert key | `POST /tsigkeys` with the stored secret (generated by DANS when not supplied) |
| rotate | update secret | `PUT /tsigkeys/{id}` |
| describe | update description | none |
| attach / detach | insert / delete attachment | read `TSIG-ALLOW-AXFR`, merge one value, `PUT` (or `DELETE` when empty) |
| delete | delete key and its attachments | detach from every attached zone, then `DELETE /tsigkeys/{id}` |

- **Ordering.** Rows commit with the intent, before the upstream request. A definite failure removes or reverts the row in the outcome transaction. An unknown outcome keeps the row, so the database still holds the operator's intended state. Drift then shows any difference, and resync fixes it on request. Nothing is retried.
- **Uncertain commits.** A commit that the database reports as rolled back is a definite `503`. Any other commit error (for example a connection lost during `COMMIT`) leaves DANS unable to tell whether the rows and intent were stored, so the change stops before the upstream request and returns `504`, telling the operator to check the current state and drift.
- **Secret generation.** DANS generates secrets itself (32 random bytes for SHA-256, 48 for SHA-384, 64 for SHA-512, Base64 encoded) so the database holds the secret before the upstream call.
- **Attach and detach** keep the merge rule from the previous change: values DANS does not manage are preserved.
- **Delete** sends one audited metadata write per attached zone, then the key deletion. It stops at the first failure and reports which zones were detached.
- **Rotate** is `POST /tsig-keys/{id}/rotate` with an optional supplied secret, audited as `dans.tsig_key.rotate`. The digest excludes the secret, and the new secret is returned once. The CLI requires `--confirm`.

### D6. Gateway rejection while on
The passthrough checks the mode, read in the request snapshot, before recording an intent. While on, it rejects these with `409` and a `DansError` naming the DANS route to use, without forwarding:

- `POST`, `PUT`, and `DELETE` on `/tsigkeys` and `/tsigkeys/{id}`
- `PUT`, `POST`, and `DELETE` on zone metadata when the kind is `TSIG-ALLOW-AXFR`. A `POST /zones/{z}/metadata` body is inspected for that kind.
- `POST /zones` with a non-empty `master_tsig_key_ids`
- `PUT /zones/{id}` with any `master_tsig_key_ids` other than `null`

All reads pass through, including `GET /tsigkeys/{id}`, which returns the secret. `slave_tsig_key_ids` and `AXFR-MASTER-TSIG` pass through. A rejection records a management audit event so attempts are visible.

Alternative considered: stripping `master_tsig_key_ids` from zone creation. This was rejected because it silently creates a zone without the transfer access the client requested.

### D7. Drift and resync
- **Drift.** `GET /tsig-keys/drift` and `GET /zones/{zone_id}/transfer-keys/drift` compare the database with live PowerDNS. They report keys missing upstream, algorithm or secret mismatches (from one `GET /tsigkeys/{id}` per managed key), attachments missing upstream, and unmanaged keys and values. The all-keys report reads every current zone's metadata, like the reference scan, so it finds unmanaged values in zones without an attachment; resync reads only zones with a recorded attachment, because it never changes unmanaged values. A failed read makes the report incomplete (`503`) rather than clean.
- **Resync.** `POST /tsig-keys/resync` (all managed state) and `POST /zones/{zone_id}/transfer-keys/resync` (one zone) take the mode lock in shared form plus the relevant key and zone locks. They push only what differs, one audited request each (`dans.tsig_key.resync`, `dans.zone_transfer_key.resync`), and never remove an unmanaged key or value. They stop at the first failure and report what was applied.

Alternative considered: making resync remove unmanaged items. This was rejected because, with the mode starting empty, it would break transfers that secondaries already rely on.

A stopped delete or resync returns `TSIGKeyDeleteFailed` or `TSIGResyncFailed` for `409`, `502`, `503`, and `504`. `error` is always present. The progress fields (`detached` and `failed`, or `applied` and `failed`) appear only once a write was attempted or applied, so early refusals keep the usual error body and still match the contract.

### D8. Unmanaged keys while on
Keys and values already in PowerDNS when the mode turns on appear as `unmanaged` in lists and drift. Because PowerDNS writes are blocked, the DANS delete and detach routes accept unmanaged keys and values, with the same audit and lock rules and no row changes. DANS does not offer to adopt them.

### D9. Audit and secret hygiene
New actions: `dans.tsig_mode.enable`, `dans.tsig_mode.disable`, `dans.tsig_key.rotate`, `dans.tsig_key.resync`, `dans.zone_transfer_key.resync`, `dans.zone_transfer_key.record`, `dans.zone_transfer_key.forget`, and `dans.powerdns_tsig_write.rejected`. `record` and `forget` are management events for an attachment DANS starts or stops recording without an upstream write, because PowerDNS already lists the key or no longer does. Existing `dans.*` actions keep their names. No audit record, log line, or digest contains a secret. Create and rotate digests cover `{name, algorithm, description, secret_supplied}`.

### D10. Attachments end with their zone
Attachments are keyed by zone name, and a zone deleted and created again under the same name is a different zone. Zone deletion through DANS (bound, unbound, and retried) forgets the zone's attachments, in every epoch, in the transaction that retires the binding or records the deletion intent. Zone creation through DANS forgets attachments still recorded under the new zone's name, which covers a zone deleted directly in PowerDNS. Both take the zone's TSIG lock as a transaction-scoped advisory lock on the same key the session locks use, so they wait for a transfer-key change in progress, and they record `dans.zone_transfer_key.forget` with the reason and count. Rebinding a zone that outlived a failed deletion keeps its attachments, because the zone still exists. Creating a zone forgets attachments even when the zone's binding is still active: DANS created the earlier zone, PowerDNS deleted it directly, and the binding outlived it.

Zone creation and deletion also hold the zone's TSIG lock as a session lock, without the mode lock, from before the PowerDNS request until the outcome is recorded, on one pooled connection that runs the binding and outcome transactions; their transaction-scoped lock on the same key succeeds at once there. A transfer-key change therefore cannot run between PowerDNS creating or deleting the zone and DANS recording it. Zone creation and deletion take the TSIG zone lock before any zone binding lock, and TSIG changes take no binding lock, so the two orders cannot deadlock. A key deletion holds every zone that records an attachment of the key as well as every zone that lists it, because a rejected deletion restores the recorded attachments; it re-reads both under its locks and refuses with `409` if either names a zone it does not hold.

Alternatives considered:
- **Keying attachments by zone binding.** Unbound zones and zones created outside DANS have no binding, so they could not be attached.
- **Clearing attachments when a resync finds the zone empty.** A resync cannot tell a recreated zone from one whose metadata was removed directly, which is the drift resync exists to repair.

### D11. Documentation
- `CONTEXT.md`: redefine **TSIG key** (stored by DANS in managed mode), and add **TSIG mode**, **Managed key**, and **Unmanaged key**.
- A new ADR-0015 records plaintext secret storage and the reversal of the previous design's D1. It references ADR-0006 for no-replay and ADR-0014 for the added mode lock.
- The runbooks state that backups hold live TSIG secrets while the mode is on, and describe drift handling and resync.
- `docs/api.md`, `docs/cli.md`, and `docs/frontend.md` document both modes.

## Risks / Trade-offs

- [The shipped description feature disappears by default] → The release notes and upgrade runbook call it out, and turning the mode on restores key management with descriptions.
- [Database backups, replicas, and restore copies hold live transfer secrets] → Documented in ADR-0015 and the runbooks. Secrets never appear in logs or audit records.
- [Secrets readable through `GET /tsigkeys/{id}` without a DANS reveal audit] → Accepted. The route stays operator-only, and its passthrough read is logged as before.
- [Direct PowerDNS or `pdnsutil` writes still cause drift] → Drift is reported, and resync is explicit. ADR-0007 already declares direct PowerDNS writes unsupported.
- [An unknown push outcome leaves the database ahead of PowerDNS] → Drift shows it, and resync applies it on request. No automatic retry.
- [Rotation breaks secondaries until they are updated] → The CLI requires `--confirm`, and the console warns before rotating.
- [Delete with many attached zones makes many upstream writes and can stop partway] → Each write is audited, the result lists which zones were detached, and repeating the delete continues from there.
- [Instances with different gate values] → The gate only affects `enable` on the instance that handles it, and the docs ask for the same value everywhere.
- [A zone deleted and recreated directly in PowerDNS keeps its recorded attachments, and a resync pushes them to the new zone] → Documented as a limitation. DANS cannot see the change; detaching the key or creating the zone through DANS forgets them.

## Migration Plan

1. Ship the migration: create the mode row (`off`, epoch 0) and the two managed tables, and drop `tsig_key_descriptions`. Update runtime grants. The existing coordinated-upgrade and paired-rollback process applies. Rolling back restores the paired backup, including the descriptions.
2. After the upgrade the mode is off. The PowerDNS routes work as before, and the DANS TSIG routes report "feature disabled".
3. To adopt the mode, a platform operator sets `feature_mode_allowed: true` on every instance, and a DANS operator runs `dans tsig mode enable`.
4. The integration gate covers both modes: passthrough while off, and while on, rejection, create, attach, a signed AXFR, rotation, drift after a direct metadata write, resync, and delete.

## Open Questions

- Resolved: the gate is the shared `feature_mode_allowed` setting (`DANS_FEATURE_MODE_ALLOWED`).
- The JSON layout of the drift report, beyond the categories listed in D7.
