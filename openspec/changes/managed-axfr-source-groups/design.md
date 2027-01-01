# Design

## Context

See `proposal.md` for motivation. DANS already proxies operator-only metadata writes. The completed `tsig-managed-mode` change supplies the shared enable gate, authorization snapshot, PostgreSQL advisory locks, audit conventions and zone lifetime handling. Use the implemented behavior as the reference; the archived baseline still describes an earlier TSIG model.

[PowerDNS domain metadata](https://doc.powerdns.com/authoritative/domainmetadata.html#allow-axfr-from) represents `ALLOW-AXFR-FROM` as individual values, not group references. `AUTO-NS` belongs in that list, not in a DNS resolver or a background job in DANS. [TSIG authorization](https://doc.powerdns.com/authoritative/tsig.html) and the server-wide `allow-axfr-ips` list can allow transfers independently. The zone list is not a complete inventory of authorized clients.

## Goals / Non-Goals

**Goals:** Keep group membership live, make the impact reviewable and know which entries DANS may remove even after a partial failure or process restart.

**Non-Goals:** Manage global PowerDNS settings, require both IP and TSIG, resolve hostnames, change `ALSO-NOTIFY`, implement nested or IAM groups, or run an automatic reconciler. No attempt to infer which external system wrote a value.

## Decisions

### 1. Independent mode, reusable definitions

Store a singleton mode and epoch with actor and timestamp alongside, not inside, TSIG mode. Read both in the authorization snapshot. Use the existing gate only for an off-to-on transition. Disable leaves upstream state alone. On a new enable, increment the epoch and discard all prior attachment and ownership state in one audited transaction. Retain unattached group definitions: unlike TSIG keys they have no representation in PowerDNS from which to reconstruct them. Show this distinction before switching. A no-op switch does not reset anything.

Rather than tying both modes to one switch, allow an operator to keep using a PowerDNS TSIG client while managing IP sources through DANS, or vice versa. Guard the decoded `createMetadata` body kind and `modifyMetadata` / `deleteMetadata` path kind before mutation intent, using the TSIG rejection pattern and an AXFR-specific audit action. Do not block reads or unrelated metadata.

### 2. Store contributions separately from ownership

Use a migration, runtime grants and generated queries for these records:

- **Group**: stable UUID, upstream, unique trimmed nonempty name, description, canonical address/prefix set, `auto_ns`, revision and actor/timestamps. Use stable ordering, literal prefix filtering and bounded cursor pages. Index usage in both directions.
- **Attachment**: unique by epoch, upstream, canonical zone name and group ID, with actor and time. Reference the group with restricted deletion. Use the same zone ID decoding as transfer keys, including `=2E` for the root. Do not require a zone binding.
- **Owned source**: unique by epoch, upstream, zone and canonical source, with the value DANS is responsible for. Keep this independently of attachments until removal is confirmed. It records permission to remove, not every entry DANS wants present.

Use Go's `net/netip` for literals and prefixes. Reject scoped addresses, malformed input and non-network CIDRs rather than broadening a grant by masking host bits. Compare `/32` and `/128` with their host forms. Do not combine contained prefixes. Represent `AUTO-NS` as a separate flag contributing one literal. Preserve unrecognized live strings verbatim; malformed metadata envelopes, null elements or the wrong kind are errors, never an empty list.

For each zone derive the desired union and the groups behind each entry. Compare it with live metadata and the ownership records:

| Live | Wanted | Owned | Action |
| --- | --- | --- | --- |
| yes | yes | no | Show both unmanaged and group origins. Keep the original. |
| yes | yes | yes | Keep the entry once for all contributing groups. |
| yes | no | no | Leave unmanaged entry untouched. |
| yes | no | yes | Remove obsolete owned entry; retain ownership until success. |
| no | yes | either | Add once, recording ownership with the intent. |
| no | no | yes | Retire obsolete ownership without an upstream write. |

Preserve unmanaged spelling, order and multiplicity, append missing values in stable order, and never introduce duplicates. Use the recorded occurrence for removal, not every equivalent live string. An explicit removal targets a specific unmanaged occurrence using its observed value and occurrence identifier; refuse a stale selection. If it is the last matching unmanaged occurrence and the group still needs it, transfer responsibility to DANS without changing the live list. With no group need, remove only that occurrence in an audited write; do not automatically repeat an uncertain unmanaged deletion.

Example: a zone already has `192.0.2.10`; A adds that host and `AUTO-NS`, B adds `AUTO-NS` and `2001:db8::/48`. DANS owns only the last two sources. Detaching A changes no metadata. Detaching B leaves the original host. A reference count alone would lose that distinction. Never restore a vanished unmanaged-only value from a historical snapshot.

### 3. Public API and reviewed edits

Add operator-only routes to the DANS overlay, authorization classes and rate-limit mapping. Use `/api/v1/dans/axfr-mode` with `enable` and `disable` actions. Under `/api/v1/dans/servers/localhost` use:

- `/axfr-groups` and `/{id}` for create, list, get, update and delete; `/{id}/usage` and `/{id}/preview` for affected zones and a non-mutating edit preview.
- `/zones/{zone_id}/axfr-sources` for the source view, `/groups/{id}` for idempotent attachment PUT/DELETE and `/unmanaged/{id}` for explicit removal.
- `/drift` (GET) and `/resync` (POST) below the group collection and zone source paths for deployment and zone scope.

Preview the complete proposed group definition. Include all affected zones, even those whose list stays unchanged, the per-zone changes, and retained overlaps. Use a deterministic preview ID over the epoch, group ID and revision, normalized proposal, sorted affected zone set, contributions, ownership and observed metadata. Recompute under locks on update. Refuse missing or mismatched confirmation before any mutation; do not refresh consent on the caller's behalf. Fail an incomplete preview rather than presenting a subset. Use bounded result pages tied to the same preview ID for large reviews.

Do not implement preview as a series of client-side writes: a stale browser cannot safely infer changes from paginated usage. Require explicit detaches before deleting a group rather than hiding a multi-zone revocation inside delete.

### 4. Serialize writes and protect zone lifetimes

Use a database-backed AXFR source write lock across instances for the first version. Hold it exclusively for mode switches, group mutations, attachment changes, unmanaged removals and resync. Recheck mode and epoch after acquiring it. Acquire affected zone lifetime locks in canonical order on the same connection, re-read the affected set and reject changes to the reviewed plan. Use the existing shared zone lock key used by TSIG and zone creation/deletion; never acquire a TSIG mode or key lock from an AXFR source operation. A lock timeout returns `503` before any mutation.

Zone lifecycle operations need only their existing zone lock. Forget source attachments, ownership and pending removals with binding retirement or deletion intent and successful creation, including unbound and retry paths. Audit the reason and counts. A rebind alone is not a new zone. Keep the lock through the outcome, using its connection for the transactions. This avoids a second lock order and works with a one-connection pool.

A single source writer is simpler than locking and rediscovering every overlapping group's membership. Keep reads independent. Bound the synchronous work by the request deadline and report partial progress. Revisit finer-grained locks only if operational measurements warrant it.

### 5. Commit one desired policy, reconcile one zone at a time

Commit the confirmed group revision or attachment change and its management audit event before propagation. A failed or uncertain policy commit sends nothing upstream; report uncertainty if the commit cannot be verified. Do not roll a shared policy back after partial success. Clients must distinguish a rejected edit from a saved policy whose propagation failed.

Process affected zones in stable order. Use the reviewed live list and check it again before writing; stop on observed changes instead of applying a different diff. Write the entire merged kind once with PUT, or DELETE when empty. Skip unchanged lists. Record one durable intent per write with the necessary new ownership records and then one outcome. A definite rejection undoes provisional ownership for failed additions, not the desired policy or outstanding removals. An unknown outcome retains provisional ownership for comparison. Retire completed removals with the outcome. Never replay automatically. Return the failed step and distinguish applied, unchanged, failed, unknown and unattempted zones.

For example, replacing X with Y succeeds on zone A, fails on B and never reaches C. The group now wants Y everywhere. B and C still have ownership records for X, so drift identifies X as obsolete rather than unmanaged. Explicit resync reads the current lists and completes only remaining differences. A failed final detach works the same way even with no attachment left.

Deployment drift inspects live zones plus recorded zone state. Resync targets attachment and ownership zones, not just current group usage. Missing zones and failed reads are not clean results; never create a zone to repair drift. Use the repository's sanitized audit and no-replay conventions for mode, management, gateway refusals and DNS outcomes.

## Risks / Trade-offs

- [A direct writer can race DANS or replace an entry with an identical one] → PowerDNS has no per-entry provenance or conditional metadata write here. Preserve unknown entries, document this limit and inspect drift before resync. A delete and recreation entirely outside DANS is similarly invisible.
- [A failed rollout can leave access that the operator intended to remove] → Show outstanding removals distinctly and provide explicit zone and deployment resync. Never label a saved policy as fully applied on failure.
- [Mode cycling releases ownership while permissions remain live] → Explain that old entries become unmanaged and require explicit removal. Disable is not a mass revocation.
- [AUTO-NS access changes as DNS changes] → Display the literal and explain its dynamic meaning. Do not claim a static address list or that detaching a group revokes independent TSIG or global access.

## Migration Plan

1. Use the coordinated upgrade procedure: quiesce instances, take paired backups, migrate and apply runtime grants, then start the matching binaries. The mode starts off without rewriting metadata.
2. Configure the shared gate consistently and enable deliberately. Review unmanaged entries, create groups and attach them. Verify actual transfers and inspect drift.
3. Disable to return to compatibility writes without altering current values. For binary rollback, use the matching pre-upgrade database and PowerDNS backup pair, not an older binary against the new schema.
