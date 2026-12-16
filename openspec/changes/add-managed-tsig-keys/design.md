## Context

See proposal.md for why this change is needed. These existing facts shape the approach:

- DANS already proxies the PowerDNS TSIG key routes (`/servers/{s}/tsigkeys`) and zone metadata routes. Both are operator-only, and their mutations go through `forwardMutation` in `internal/httpserver/proxy.go`. That function records an audit intent containing a SHA-256 digest of the request body, sends one upstream request, and records one outcome.
- A PowerDNS `TSIGKey` has `name`, `id` (derived from the name), `algorithm`, and `key`. It has no description field. Listing keys returns no secrets. Getting one key returns its secret.
- In PowerDNS 5.1.3, `TSIG-ALLOW-AXFR` holds the key names that may sign outbound zone transfers. A metadata `PUT` replaces every value of that kind, and PowerDNS offers no conditional write.
- The project's capacity target is 400 zones (`rrset-browse-index`). DANS-owned routes live in `api/openapi/dans-overlay.yaml` under `/api/v1/dans`, and each route is classed in `access-classes.json`.
- The CLI uses only the public API (ADR-0008). Destructive commands require `--confirm`, and secrets come only from environment variables or files.

## Goals / Non-Goals

**Goals:**
- Keep the DANS state for this feature to one small description table, and read everything else live from PowerDNS.
- Use the existing audit intent and outcome path for every forwarded mutation, so outcomes and no-replay behavior match the rest of DANS.
- Make the DANS views reflect writes made through the PowerDNS-compatible routes, with no reconciliation step.

**Non-Goals:**
- A background reconciler, a cache of PowerDNS keys or metadata, or an index of references.
- Changing how the compatibility routes compute audit digests. That is a possible follow-up, covered under Risks.

## Decisions

### D1. PowerDNS is the source of truth, and DANS stores only descriptions
DANS stores one row per described key. It never stores secrets or attachments.

Alternatives considered:
- **DANS stores encrypted secrets and runs a reconciler.** This adds key management and backup sensitivity. It also conflicts with the rule that DANS never replays a mutation automatically.
- **DANS stores attachment rows.** This allows stronger guards, but the rows drift whenever an operator uses the PowerDNS metadata route.
- **No descriptions at all.** This would need no DANS state, but the user wants descriptions.

### D2. Data model and identity
Migration `000004` adds this table:

```
tsig_key_descriptions
  id               uuid PK
  upstream         text NOT NULL
  powerdns_key_id  text NOT NULL       -- canonical key name: decoded, lowercase, dot-terminated
  name             text NOT NULL       -- name recorded at the last write
  description      text NOT NULL (1..1024 chars)
  created_by_identity_id / created_at
  updated_by_identity_id / updated_at
  UNIQUE (upstream, powerdns_key_id)
```

A PowerDNS key ID is not the key name. PowerDNS escapes every name octet other than a letter, digit, or hyphen as `=XX` with uppercase hex, so `my_key` has ID `my=5Fkey.`, and it matches IDs case-insensitively while echoing the request's case (see Open Questions). DANS therefore uses the canonical key name as its only internal identity: decoded, lowercase, and dot-terminated, such as `my_key.`. The description row, audit targets, upstream key-list lookups, and `TSIG-ALLOW-AXFR` comparisons all use it. A route accepts the listed ID with either hex case, or the plain name with or without the trailing dot, and decodes it to the canonical name before any lookup or audit target. DANS re-encodes the canonical name with uppercase hex for each upstream path and for every `id` it reports. A listed upstream ID that cannot be decoded is an upstream error, and the reference scan fails closed on it with `503`.

The key name is the identity, which follows decision 6 from the exploration. If someone deletes a key through the PowerDNS API and recreates it with the same name, the old description matches the new key.

Alternatives considered:
- **A fingerprint of the secret.** DANS would have to read and derive data from the secret.
- **A generation counter.** It cannot see deletes made outside DANS, which is the case that matters.

The runtime grants in `privileges/runtime.sql` gain `SELECT`, `INSERT`, `UPDATE`, and `DELETE` on this table.

### D3. API shape
Every route is operator-only, sits under `/api/v1/dans/servers/{server_id}`, and follows the existing `rrsets` path style. A key is addressed by its PowerDNS key ID.

```
GET    /tsig-keys?limit&cursor&name_prefix      listTSIGKeyDescriptions
POST   /tsig-keys                               createDescribedTSIGKey
GET    /tsig-keys/{tsig_key_id}                 getDescribedTSIGKey
PUT    /tsig-keys/{tsig_key_id}/description     putTSIGKeyDescription
DELETE /tsig-keys/{tsig_key_id}/description     deleteTSIGKeyDescription (orphans only)
POST   /tsig-keys/{tsig_key_id}/reveal          revealTSIGKeySecret
GET    /tsig-keys/{tsig_key_id}/usage           getTSIGKeyUsage
DELETE /tsig-keys/{tsig_key_id}                 deleteDescribedTSIGKey
GET    /zones/{zone_id}/transfer-keys           listZoneTransferKeys
PUT    /zones/{zone_id}/transfer-keys/{tsig_key_id}    attachZoneTransferKey
DELETE /zones/{zone_id}/transfer-keys/{tsig_key_id}    detachZoneTransferKey
```

- **Listing.** DANS reads the full upstream key list, which is small, and merges it with that upstream's description rows. It sorts the result by key ID and pages through it with an opaque cursor. The cursor is the unpadded URL-safe Base64 of a version octet, a 12-octet digest of the `name_prefix` filter, and the DNS wire form of the last listed key name. It is at most 358 characters for any key, so the longest key IDs still produce cursors the API accepts, and a cursor made under one filter is rejected under another. The `name_prefix` filter is a literal match of at most 255 characters. Orphaned rows are merged into the same ordering and carry `status: orphaned`.
- **Key ID length.** An escaped key ID can take six characters per name octet, because `\DDD` in a name becomes `=5CDDD`, so the `tsig_key_id` path parameter allows 2004 characters.
- **Status values.** Each listed item has one of three statuses: `described`, `undescribed`, or `orphaned`.
- **Error shapes and rate limits.** Errors use the existing `DansError` shape. Rate-limit operation buckets apply automatically with the built-in defaults.

### D4. Key creation ordering
1. Validate the request: a DNS key name, an algorithm from the allowlist, an optional Base64 secret, and a description.
2. Record an audit intent with action `dans.tsig_key.create`. The request digest is computed over a sanitized form of the body that contains `{name, algorithm, description, secret_supplied}` and never the secret.
3. Send one `POST /tsigkeys` upstream.
4. Record the outcome. In the same transaction, on success, upsert the description row, replacing any orphan for that key ID.
5. Return `201` with `{id, name, algorithm, description, secret}`.

**Failure handling:**
- On a definite upstream failure, DANS changes no row.
- On an unknown outcome, DANS changes no row and does not replay. A key created this way later appears as `undescribed`.
- If the outcome transaction fails after a 201, DANS still returns the secret, because without it the key cannot be used. It reports `description: null` with `description_recorded: false` and becomes unhealthy, following the existing outcome-persistence rule.

**Alternative considered:** writing the description before the upstream call. That approach needs restore logic for orphans that get replaced, and it leaves stray rows behind after definite failures.

### D5. Attach and detach
1. Take the locks from D12: the zone's lock, and for attach the key's lock first.
2. Read `TSIG-ALLOW-AXFR`. PowerDNS answers a kind that was never set with that kind and an empty array, so any response without the kind, without an array of values, or with a `null` value is an upstream error (`502`).
3. For attach, check that the key is in the current upstream key list.
4. Compare values as canonical key names, ignoring case and normalizing the trailing dot (metadata values are key names such as `my_key`, not escaped IDs), and merge the change while preserving every other value, including unresolved ones.
5. If the list does not change, return `200` with no write.
6. Otherwise, record an intent with action `dans.zone_transfer_key.attach` or `dans.zone_transfer_key.detach`. The target is the PowerDNS zone, and the details carry the key ID.
7. Write the merged list with one `PUT` to that metadata kind, and record the outcome.

A detach that empties the list sends `DELETE` on that metadata kind instead of a `PUT` with no values. Detach does not require the key to exist, so operators can remove references to keys that were already deleted.

Each listed value carries a `detach_id`: the key ID of the value read literally as a key name, or `null` when the value is not a valid key name. The detach route decodes `=XX` escapes, so the raw text of a value such as `my=5Fkey`, whose `=` is literal, would address the different key `my_key`. Its detach ID is `my=3D5fkey.`. A value without a detach ID cannot be removed through DANS; operators remove it through the PowerDNS metadata route.

Alternative considered: setting `master_tsig_key_ids` through `PUT /zones/{id}`. That would write the same metadata, but it brings in zone-level side effects and makes the audit intent less precise.

### D6. Reference scan
1. List the current zones from PowerDNS (`GET /zones`). DANS does not use the browse index for this, because the index can lag behind PowerDNS and the guard needs the current state.
2. Read each zone's `TSIG-ALLOW-AXFR` with bounded concurrency (8) within the request deadline.
3. If any read fails or returns a malformed response (including a `null` metadata value), if the key or zone list is not an array or contains `null`, or if the deadline is reached, report the scan as incomplete with `503`.

The usage route and the delete guard share this code.

The scan makes up to 401 upstream reads at the capacity target. It runs only when an operator asks for usage or deletes a key. Delete holds the key's lock (D12) from the scan through the upstream deletion. It calls the usage scan, then records an intent with action `dans.tsig_key.delete` and sends one upstream `DELETE`. The outcome transaction removes the description row when the result is a 2xx or a 404.

### D7. Reveal
Reveal is a read, so it records a single management audit event (`dans.tsig_key.reveal`) rather than an intent and outcome pair. DANS commits that event before calling `GET /tsigkeys/{id}`. It returns `{id, name, algorithm, secret}`, and every authenticated response already carries `Cache-Control: no-store`. If the audit commit fails, DANS returns `503`, following the existing audit-gated rule.

Alternative considered: showing the secret only once. PowerDNS already returns the secret to operators through the compatibility route, so an audited, explicit reveal is more honest about what operators can do.

### D8. Audit action naming
The DANS operations use `dans.*` actions so that audit filters can tell them apart from passthrough `powerdns.tsig_key.*` and `powerdns.metadata.*` events.

- `dans.tsig_key.create`
- `dans.tsig_key.delete`
- `dans.tsig_key.reveal`
- `dans.tsig_key_description.update`
- `dans.tsig_key_description.delete`
- `dans.zone_transfer_key.attach`
- `dans.zone_transfer_key.detach`

Key targets use target kind `tsig_key` with target ID `upstream:powerdns_key_id`, matching how `powerdns_zone` targets are formed today.

### D9. Console
- **TSIG keys section.** A new operator-only "TSIG keys" section lists, searches, creates, describes, reveals, deletes, and shows the usage of keys.
- **Transfer keys panel.** The zone detail page gains a "Transfer keys" panel for operators, with a picker backed by the paginated list route.
- **Secrets.** Secrets live only in component state, and the dialogs clear them when they close.
- **Deleting a referenced key.** The "Detach from all and delete" flow detaches the key from each zone in sequence. Each detach is visible and confirmed, the flow stops at the first failure, and it never retries.

### D10. CLI
- `dans tsig-keys list|get|create|describe|reveal|usage|delete`
- `dans zones transfer-keys list|attach|detach ZONE_ID KEY_ID`

`create` accepts `--name`, `--algorithm`, and `--description`, and takes a secret only from `--secret-file` or `DANS_TSIG_SECRET`. These follow the same rules as other secret sources: read once and reject conflicts. `delete` and `detach` require `--confirm`. The commands accept only `--server localhost`, the one server ID the API accepts, and reject a `--name-prefix` over 255 characters or a supplied secret over 1024 characters locally, exiting `2` before any request.

### D11. Documentation and glossary
- `CONTEXT.md` gains the terms **TSIG key**, **Key description**, and **Transfer key**.
- `docs/frontend.md` drops TSIG from its list of future work.
- `docs/api.md` and `docs/cli.md` document the new routes and commands.
- The operations docs state that direct PowerDNS writes bypass the reference guard and the locks, and can race attach and detach.
- ADR-0014 records the TSIG lock exception to ADR-0009.

### D12. Serializing DANS TSIG changes
Attach, detach, and delete each read PowerDNS state and then write it, so two DANS requests could interleave. Two detaches from one zone could each drop the other's removal, and a delete could scan, find no reference, and remove a key that a concurrent attach was about to reference. Description rows are matched by key name, so a delete's outcome could also remove the description of a key recreated between its upstream `DELETE` and its outcome, and an orphan removal could remove a description written for a key recreated after it read the key list. DANS serializes these operations with PostgreSQL session advisory locks, so the guarantee holds across every API instance that shares the database. ADR-0014 records this narrow exception to ADR-0009.

- **Lock keys.** A key lock covers one canonical key name on one upstream, and a zone lock covers one zone on one upstream. The lock key is the first 8 octets of a SHA-256 digest over the lock kind, the upstream, and the lowercased name. The zone name is the zone ID decoded the way PowerDNS decodes it, so every spelling of a zone ID shares a lock. A hash collision only serializes more.
- **Which operations lock.** Attach holds the key lock, then the zone lock. Detach holds the zone lock. Delete holds the key lock from the reference scan through the upstream `DELETE` and its outcome, which removes the description. Creation holds the key lock from its intent through its outcome, and a description change or orphan-description removal holds it from its key-list read through its row write, so a delete's outcome never removes the description of a key recreated or described in between. Every order takes a key before a zone, so the locks cannot deadlock. Reads, usage, and reveal take no lock.
- **One connection.** A change acquires one pooled connection, takes its locks there, and makes every database call of the change on that connection. Its audit transactions still commit independently, before and after the upstream request. A waiting request never needs a second connection, so waiters cannot starve the holder. The locks are released when the change ends. If a release fails, DANS closes the connection, which ends the session and frees its locks.
- **Bounded waits.** A wait ends at the connection's `lock_timeout` (`database_lock_timeout`, 2 seconds by default) or at the request deadline. DANS then returns `503` with `another TSIG change is in progress; retry later` and sends no upstream request.
- **Scope.** The locks cover only the DANS TSIG operations. The PowerDNS-compatible TSIG and metadata routes and direct PowerDNS writes take no lock and can still race these operations.

Alternatives considered:
- **An in-process mutex.** It would not cover a second API instance.
- **Locking the compatibility routes too.** That would change their behavior, which this change keeps as it is, and it still could not cover writes made directly to PowerDNS.
- **Transaction-scoped advisory locks.** These would keep a transaction open across PowerDNS calls, and the audit intent must commit before the upstream request.

## Risks / Trade-offs

- **Direct PowerDNS writes bypass the guard and the locks, and can race attach or detach.** DANS operations are serialized with each other (D12), but a write through the PowerDNS-compatible routes or directly to PowerDNS between a DANS read and write can be overwritten. Mitigation: attachments are always shown live, the docs and console copy state the limitation, and DANS never retries.
- **A locked change holds a database connection** for its whole duration, including its PowerDNS calls and, for delete, the reference scan. Mitigation: waits are bounded by `database_lock_timeout`, and a waiting request fails with `503` instead of queueing.
- **PowerDNS may keep `TSIG-ALLOW-AXFR` references after a key is deleted**, and those references could become active again when the name is recreated. Mitigation: the reference guard, plus a spike (below) that confirms the actual 5.1.3 behavior. The guard is needed either way.
- **Existing gateway digests cover TSIG secrets.** `powerdns.tsig_key.create` and `powerdns.tsig_key.update` passthrough intents store SHA-256 digests of bodies that contain the secret. That digest could confirm an offline guess of a weak secret that the operator supplied. This behavior predates this change. Mitigation: the new DANS routes digest sanitized bodies. Sanitizing the passthrough digests is recorded as a follow-up.
- **Scan cost.** Up to about 400 upstream reads per usage check or delete. Mitigation: bounded concurrency, scans only on demand, and a fail-closed result when the scan is incomplete.
- **Renaming a key through the PowerDNS route orphans its description.** Mitigation: the orphaned status is visible, and the operator can delete the orphan or describe the renamed key.
- **Reveal makes secrets easier to reach.** Mitigation: Reveal is operator-only, explicit, audited before the read, and fails closed when audit is unavailable.

## Migration Plan

1. Ship migration `000004` (additive) and the matching runtime grants. The existing coordinated-upgrade process applies: older binaries refuse the newer schema, and rollback restores the paired backup as the runbook describes.
2. No data backfill is needed. Existing PowerDNS keys appear as `undescribed`.
3. The integration gate adds the TSIG steps from the `cli-configuration-qa` spec changes. The restore rehearsal already checks metadata parity.

## Open Questions

- **Spike (resolved, run on 5.1.4):** Docker Hub is blocked on the development machine, so the spike ran on PowerDNS 5.1.4 from a local substitute image. The integration gate in CI still runs 5.1.3. Steps, using a throwaway container and the PowerDNS API:
  1. `POST /zones` for `spike.example.`, `POST /tsigkeys` with `{"name":"xfr-key","algorithm":"hmac-sha256"}`, then `PUT /zones/spike.example./metadata/TSIG-ALLOW-AXFR` with `["xfr-key","Ghost-Key."]`.
  2. `dig +tcp spike.example. AXFR -y hmac-sha256:xfr-key:<secret>` returned the zone (`XFR size: 3 records`). The same request signed with an unattached key returned `; Transfer failed.`
  3. `DELETE /tsigkeys/xfr-key.` returned `204`. A second `DELETE` and `GET /tsigkeys/xfr-key.` both returned `404`.
  4. `GET /zones/spike.example./metadata/TSIG-ALLOW-AXFR` still returned `["xfr-key","Ghost-Key."]`. **PowerDNS keeps the reference after the key is deleted.**
  5. Recreating `xfr-key` with a new secret and signing the AXFR with it returned the zone again. **A recreated name silently regains transfer access**, which is the case the reference guard exists for.
- **Zone list fields (resolved):** `GET /zones` items contain only `account`, `catalog`, `dnssec`, `edited_serial`, `id`, `kind`, `last_check`, `masters`, `name`, `notified_serial`, `serial`, and `url`, with no `master_tsig_key_ids`. `GET /zones/{id}` does return `master_tsig_key_ids` (here `["xfr-key.","Ghost-Key."]`). The reference scan keeps the per-zone reads from D6.
- **Other observed behavior:** `GET` of a metadata kind that was never set, or was removed with `DELETE`, returns `200` with `"metadata": []`. A duplicate `POST /tsigkeys` returns `409` with `A TSIG key with the name '…' already exists`. A supplied Base64 `key` is stored as given.
- **Key ID case:** PowerDNS matches key IDs case-insensitively, and each response echoes the case of the request. Creating `Mixed.Case` returned `id: "Mixed.Case."`. `GET /tsigkeys/MIXED.CASE.` returned `id: "MIXED.CASE."`. The key list returned `id: "mixed.case."` and `name: "mixed.case"`. `TSIG-ALLOW-AXFR` value `MIXED.CASE` authorized a transfer signed as `Mixed.Case`. Storing the ID verbatim, as D2 says, would mismatch the key list for any name containing uppercase letters.
- **Key ID escaping:** PowerDNS key IDs escape name octets other than letters, digits, and hyphens inside a label as `=XX`. Checked on throwaway 5.1.4 and 5.1.7 containers: creating `my_key` returned `{"id":"my=5Fkey.","name":"my_key"}`, and the key list reported the same. `GET /tsigkeys/` with `my=5Fkey.`, `my_key.`, or `my_key` returned `200`, while `my=5fkey.` (lowercase hex), `my=5`, and `my=ZZkey.` returned `400`. D2 uses the decoded name as the identity for this reason.
- **Cursor encoding and console wording (resolved):** the cursor format is in D3, and the console wording is in `web/src/TSIGKeys.tsx`.
