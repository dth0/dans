## ADDED Requirements

### Requirement: TSIG mode is deployment-wide and off by default
DANS SHALL keep one TSIG mode, `off` or `on`, shared by every API instance and read in each request's authorization snapshot. A new or upgraded deployment MUST start with the mode off. A request that read the mode before a switch MAY finish under that mode.

#### Scenario: Fresh deployment
- **WHEN** DANS starts against a newly migrated database
- **THEN** the TSIG mode is off on every instance

#### Scenario: Switch seen by every instance
- **WHEN** an operator turns the mode on through one instance
- **THEN** every instance applies the new mode to requests whose authorization snapshot is taken after the switch commits

### Requirement: Operators switch the TSIG mode
DANS SHALL let operators turn the TSIG mode on and off through audited operations. Turning it on MUST be refused with `403 Forbidden` unless the handling instance's configuration allows managed TSIG mode, which it does not by default. Turning it off MUST always be allowed. A switch MUST wait for managed TSIG changes in progress and block new ones until it commits.

#### Scenario: Enable without configuration permission
- **WHEN** an operator turns the mode on through an instance whose configuration does not allow managed TSIG mode
- **THEN** DANS returns `403 Forbidden` and the mode stays off

#### Scenario: Enable with configuration permission
- **WHEN** an operator turns the mode on through an instance that allows it
- **THEN** the mode is on and the audit history records the switch and the operator

#### Scenario: Disable
- **WHEN** an operator turns the mode off
- **THEN** the mode is off regardless of the configuration and the audit history records the switch

#### Scenario: Non-operator switches the mode
- **WHEN** an identity without the DANS operator role turns the mode on or off
- **THEN** DANS returns `403 Forbidden` and the mode is unchanged

### Requirement: Turning the mode on starts empty
Each time the mode is turned on, DANS SHALL start with no managed keys or attachments. Keys and attachments recorded during an earlier period MUST NOT be used again. DANS MUST NOT import keys or secrets from PowerDNS.

#### Scenario: First enable with existing PowerDNS keys
- **WHEN** the mode is turned on while PowerDNS already holds keys attached to zones
- **THEN** DANS lists those keys and values as unmanaged and changes nothing in PowerDNS

#### Scenario: Re-enable after a period off
- **WHEN** the mode is turned off and later on again
- **THEN** no managed key or attachment from the earlier period is listed, pushed, or resynced

### Requirement: DANS TSIG routes are disabled while the mode is off
While the mode is off, every DANS TSIG key, transfer-key, drift, resync, rotate, and reveal operation MUST return `409 Conflict` stating that managed TSIG mode is disabled, and MUST NOT send an upstream request or change DANS state. Reading the mode and switching it remain available to operators.

#### Scenario: List keys while off
- **WHEN** an operator lists TSIG keys while the mode is off
- **THEN** DANS returns `409 Conflict` stating that managed TSIG mode is disabled

#### Scenario: Read the mode while off
- **WHEN** an operator reads the TSIG mode while it is off
- **THEN** DANS returns the mode as off

### Requirement: DANS is the source of truth for managed keys
While the mode is on, DANS SHALL store each managed key's name, algorithm, secret, and description, and each zone's managed `TSIG-ALLOW-AXFR` attachments. These records decide what PowerDNS should hold. Logs, audit records, and audit export MUST NOT contain a TSIG secret.

#### Scenario: Key created through DANS
- **WHEN** an operator creates a key while the mode is on
- **THEN** DANS stores its name, algorithm, secret, and description and lists it as managed

#### Scenario: Secret kept out of evidence
- **WHEN** an operator creates, rotates, or reveals a managed key
- **THEN** logs, audit history, and audit export contain no secret value

### Requirement: Managed key listing
While the mode is on, DANS SHALL list managed keys and the keys present only in PowerDNS, marked `managed` or `unmanaged`, in canonical name order with bounded cursor pagination and an optional literal name-prefix filter. Listing MUST NOT return secrets.

#### Scenario: Unmanaged key listed
- **WHEN** PowerDNS holds a key that DANS does not manage
- **THEN** the list includes it as unmanaged with its name and algorithm

#### Scenario: Find a key beyond the first page
- **WHEN** an operator filters by a name prefix that matches a key beyond the first unfiltered page
- **THEN** DANS returns that key without requiring the client to download every key

### Requirement: Create a managed key
While the mode is on, DANS SHALL create a key from a valid DNS key name, an algorithm from `hmac-sha256`, `hmac-sha384`, or `hmac-sha512` (default `hmac-sha256`), a description of 1 to 1024 characters, and an optional Base64 secret. When the secret is omitted, DANS SHALL generate it. The secret MUST be returned only in the creation response.

#### Scenario: Create with a generated secret
- **WHEN** an operator creates a key without a secret
- **THEN** DANS stores a generated secret, pushes the key to PowerDNS, and returns the secret once

#### Scenario: Unsupported algorithm
- **WHEN** an operator requests an algorithm outside the allowlist
- **THEN** DANS returns `422 Unprocessable Entity`, stores nothing, and sends no upstream request

#### Scenario: Name already used
- **WHEN** a managed or unmanaged key with the requested name already exists
- **THEN** DANS returns `409 Conflict` and changes nothing

### Requirement: Managed changes are pushed once
While the mode is on, DANS SHALL apply each managed change to PowerDNS with audited upstream requests and MUST NOT retry them. After a definite upstream failure, DANS MUST undo the stored change. After an unknown outcome, DANS MUST keep the stored change and report the difference as drift. When DANS cannot confirm whether it stored a change, it MUST send nothing to PowerDNS and report the outcome as unknown with `504 Gateway Timeout`, not as a definite failure.

#### Scenario: Upstream rejects a push
- **WHEN** PowerDNS returns a definite failure for a managed change
- **THEN** DANS reports the failure and its stored state is as it was before the request

#### Scenario: Unknown push outcome
- **WHEN** DANS cannot determine whether PowerDNS applied a managed change
- **THEN** DANS records an `unknown` outcome, keeps the stored change, does not retry, and later drift reports any difference

#### Scenario: Undo cannot be stored
- **WHEN** PowerDNS rejects a managed change and DANS cannot store the outcome that undoes the stored change
- **THEN** DANS reports the outcome as unknown with `504 Gateway Timeout`, not as a definite failure, and tells the operator to inspect drift

#### Scenario: Storing a change is unconfirmed
- **WHEN** the database connection fails while DANS commits a managed change, before any upstream request
- **THEN** DANS returns `504 Gateway Timeout` stating that nothing was sent to PowerDNS and that the operator should check the current state and drift, and sends no upstream request

### Requirement: Describe a managed key
While the mode is on, DANS SHALL let operators change a managed key's description without sending an upstream request. Describing an unmanaged key MUST be refused with `404 Not Found`.

#### Scenario: Change a description
- **WHEN** an operator changes a managed key's description
- **THEN** later lists show the new description and no upstream request is sent

#### Scenario: Describe an unmanaged key
- **WHEN** an operator sets a description on an unmanaged key
- **THEN** DANS returns `404 Not Found`

### Requirement: Rotate a managed key's secret
While the mode is on, DANS SHALL replace a managed key's secret with a supplied Base64 secret or a generated one, push it to PowerDNS once, and return the new secret only in that response. The algorithm and attachments MUST stay the same.

#### Scenario: Rotate with a generated secret
- **WHEN** an operator rotates a managed key without supplying a secret
- **THEN** DANS stores and pushes a new secret, returns it once, and AXFR signed with the old secret is refused afterward

#### Scenario: Rotate an unmanaged key
- **WHEN** an operator rotates a key DANS does not manage
- **THEN** DANS returns `404 Not Found` and sends no upstream request

### Requirement: Managed transfer-key attachments
While the mode is on, DANS SHALL attach a managed key to a zone, or detach it, by recording the attachment and writing the zone's merged `TSIG-ALLOW-AXFR` in one audited upstream request that preserves every other value. Attaching a key DANS does not manage MUST be refused with `409 Conflict`. Requests that do not change the list MUST NOT send a write. The root zone, whose PowerDNS zone ID is `=2E`, MUST take managed attachments like any other zone.

#### Scenario: Attach a managed key
- **WHEN** an operator attaches a managed key to a zone that also lists an unmanaged value
- **THEN** DANS records the attachment and `TSIG-ALLOW-AXFR` contains both values

#### Scenario: Attach an unmanaged key
- **WHEN** an operator attaches a key that exists only in PowerDNS
- **THEN** DANS returns `409 Conflict` and sends no metadata write

#### Scenario: Repeated attach
- **WHEN** an operator attaches a key that is already attached
- **THEN** DANS returns success with the current list and sends no metadata write

#### Scenario: Attach to the root zone
- **WHEN** an operator attaches a managed key to zone `=2E`
- **THEN** DANS records the attachment for zone `.`, `TSIG-ALLOW-AXFR` of the root zone lists the key, and its drift and resync treat it like any other attachment

### Requirement: Zone transfer-key view
While the mode is on, DANS SHALL report a zone's `TSIG-ALLOW-AXFR` values read live from PowerDNS, each marked as a managed attachment, an unmanaged value, or a managed attachment missing upstream. Each value SHALL carry a detach ID that removes exactly that value, or none when the value is not a valid key name. A malformed metadata response MUST be treated as an upstream error.

#### Scenario: Value containing an equals sign
- **WHEN** `TSIG-ALLOW-AXFR` contains the managed key `my_key` and the unmanaged value `my=5Fkey`
- **THEN** detaching with the unmanaged value's detach ID removes only that value

#### Scenario: Managed attachment missing upstream
- **WHEN** DANS records an attachment that the zone's metadata does not list
- **THEN** the view reports that attachment as missing upstream

### Requirement: Unmanaged keys and values can be removed through DANS
While the mode is on, DANS SHALL let operators detach unmanaged `TSIG-ALLOW-AXFR` values and delete unmanaged keys through its routes, with the same audit and serialization rules as managed changes, and without recording them as managed.

#### Scenario: Delete a pre-existing key
- **WHEN** an operator deletes an unmanaged key that no zone references
- **THEN** DANS sends one audited upstream deletion and stores no record of the key

### Requirement: Deleting a managed key detaches it first
While the mode is on, deleting a managed key SHALL detach it from every zone whose `TSIG-ALLOW-AXFR` lists it, one audited write per zone, and then delete it upstream and remove its records. DANS MUST stop at the first failure, report which zones were detached, keep the key, and not retry. The failure's status MUST say whether its write was sent. A failure before any progress MUST be reported with only the error.

#### Scenario: Delete a key attached to two zones
- **WHEN** an operator deletes a managed key attached to two zones and every write succeeds
- **THEN** both zones no longer list the key, the key is gone from PowerDNS, and DANS no longer lists it

#### Scenario: A detach fails during delete
- **WHEN** the second of two detaches fails during a delete
- **THEN** DANS reports the first zone as detached and the second as failed, keeps the key upstream and in its records, and sends no deletion

#### Scenario: A read fails after a detach
- **WHEN** the second zone's metadata cannot be read after the first zone was detached
- **THEN** DANS returns `503 Service Unavailable` with the first zone as detached and the second as failed, and sends nothing to the second zone, because `502` means PowerDNS rejected a sent write and `504` means a sent write's outcome is unknown

### Requirement: Drift report
While the mode is on, DANS SHALL compare its managed records with live PowerDNS on request, for all keys or for one zone, and report managed keys missing upstream, algorithm or secret mismatches, managed attachments missing upstream, and unmanaged keys and values. The report MUST NOT contain secrets. If any required read fails, DANS MUST return `503 Service Unavailable` rather than a clean report.

#### Scenario: Direct metadata change
- **WHEN** a managed attachment is removed from a zone directly in PowerDNS
- **THEN** the drift report lists that attachment as missing upstream

#### Scenario: Secret changed outside DANS
- **WHEN** a managed key's secret in PowerDNS differs from the stored secret
- **THEN** the drift report lists a secret mismatch without either secret value

#### Scenario: Unmanaged value in a zone without attachments
- **WHEN** a zone with no recorded attachment lists a transfer-key value
- **THEN** the drift report for all keys lists that value as unmanaged

#### Scenario: Root zone value
- **WHEN** PowerDNS serves the root zone and its `TSIG-ALLOW-AXFR` lists a value
- **THEN** the drift report for all keys lists that value as unmanaged in zone `.` instead of failing

#### Scenario: Incomplete drift read
- **WHEN** one zone's metadata cannot be read
- **THEN** DANS returns `503 Service Unavailable` and no drift report

### Requirement: Explicit resync
While the mode is on, DANS SHALL let operators resync all managed state or one zone. Resync MUST push only what differs from the managed records, one audited upstream request each, and MUST NOT remove or change unmanaged keys or values. It MUST stop at the first failure, report what was applied, and not retry. The failure's status MUST keep its meaning as for a delete, and a failure before any push MUST be reported with only the error. DANS MUST NOT resync automatically.

#### Scenario: Restore a removed attachment
- **WHEN** an operator resyncs a zone whose managed attachment was removed directly in PowerDNS
- **THEN** `TSIG-ALLOW-AXFR` lists the key again and every unmanaged value is unchanged

#### Scenario: Nothing to resync
- **WHEN** an operator resyncs while there is no drift
- **THEN** DANS sends no upstream mutation and reports that nothing was applied

### Requirement: Managed TSIG changes are serialized
While the mode is on, DANS SHALL serialize its TSIG key create, rotate, description, attach, detach, delete, and resync operations that touch the same zone or key, across every API instance sharing its database. Each SHALL stay serialized from its first upstream request through its outcome, and a delete from its reference scan. When a change cannot be serialized within the database lock wait, DANS MUST return `503 Service Unavailable` and send no upstream request.

#### Scenario: Concurrent detaches from one zone
- **WHEN** two operators detach different keys from one zone at the same time, through the same or different DANS instances
- **THEN** after both succeed, `TSIG-ALLOW-AXFR` contains neither key

#### Scenario: Delete races an attach
- **WHEN** an operator deletes a managed key while another operator attaches it to a zone the delete's reference scan did not find
- **THEN** either the attach is refused because the key is no longer managed, the delete waits for the attach and detaches the key from that zone too, or the delete is refused with `409 Conflict` before any upstream write
- **AND** no DANS attach leaves a deleted key referenced

#### Scenario: Delete races a recreation
- **WHEN** an operator deletes a key while another operator recreates a key with the same name and a new description through DANS
- **THEN** after both succeed, the recreated key keeps its new description

#### Scenario: Description change races a delete
- **WHEN** an operator changes a key's description while another operator deletes that key through DANS
- **THEN** after both succeed, no description remains for the deleted key

#### Scenario: Change already in progress
- **WHEN** a change cannot be serialized before the database lock wait ends
- **THEN** DANS returns `503 Service Unavailable` and sends no upstream request

### Requirement: Mode switches are serialized with managed changes
DANS SHALL serialize mode switches with managed TSIG changes across every API instance. A managed change in progress MUST finish under the mode it started with. When a change or switch cannot be serialized within the database lock wait, DANS MUST return `503 Service Unavailable` and send no upstream request.

#### Scenario: Disable during a create
- **WHEN** an operator turns the mode off while another operator's managed create is in progress
- **THEN** the create completes under the on mode and the switch commits after it

### Requirement: Changes refuse a mode switched during the request
A managed TSIG change that takes its locks after the mode was turned off, or turned off and on again, since its authorization snapshot MUST be refused with `409 Conflict` and MUST NOT send an upstream request.

#### Scenario: Mode cycled during a delete
- **WHEN** an operator's key delete is reading zones while another operator turns the mode off and on again and creates a key with the same name
- **THEN** the delete returns `409 Conflict`, sends no upstream write, and the new key and its attachments are unchanged

### Requirement: Transfer-key attachments end with their zone
DANS SHALL forget a zone's recorded attachments when it deletes the zone, in the same transaction that records the deletion, and when it creates a zone, for attachments still recorded under that name, even when the zone's binding is still active. Forgetting MUST wait for a DANS transfer-key change in progress on the zone and MUST be audited as a management change. DANS MUST read a zone's name literally and decode only its PowerDNS zone ID, so `=XX` in a name never selects another zone.

#### Scenario: Delete and recreate a zone through DANS
- **WHEN** an operator deletes a zone with a managed attachment through DANS, creates a zone with the same name, and resyncs all managed state
- **THEN** the new zone lists no transfer key, the resync sends no write for it, and drift is clean

#### Scenario: Zone deleted outside DANS, created through DANS
- **WHEN** a zone with a managed attachment is deleted directly in PowerDNS and then created through DANS
- **THEN** DANS forgets the attachment when it creates the zone, and a resync does not push it

#### Scenario: Zone created by DANS, deleted outside DANS, created again
- **WHEN** an operator creates a zone through DANS, attaches a managed key, deletes the zone directly in PowerDNS, and creates it again through DANS
- **THEN** DANS forgets the attachment although the zone's binding is still active, and a resync sends no write

#### Scenario: Zone name containing an escape sequence
- **WHEN** DANS creates the zone `my=5fzone.example.` while `my_zone.example.` records an attachment
- **THEN** DANS keeps the attachment of `my_zone.example.`

#### Scenario: Deletion during a transfer-key change
- **WHEN** DANS deletes a zone while a DANS transfer-key change on that zone is in progress
- **THEN** the deletion waits for the change, or fails without retiring the zone when the database lock wait ends

#### Scenario: Rebind a zone that outlived its deletion
- **WHEN** a zone deletion fails, an operator attaches a key to the zone that still exists, and the zone is rebound
- **THEN** DANS keeps that attachment

### Requirement: Zone creation and deletion are serialized with transfer-key changes
DANS SHALL hold a zone's TSIG lock while it creates or deletes the zone, from before the PowerDNS request until the outcome is recorded, so a DANS transfer-key change on the zone waits for it. Every database write of the creation or deletion MUST use the connection holding the lock, so it needs one connection from the pool. When the lock is not free within the database lock wait, DANS MUST return `503 Service Unavailable` and send no PowerDNS request.

#### Scenario: Attach during a zone creation
- **WHEN** an operator attaches a managed key to a zone after PowerDNS created it and before DANS bound it
- **THEN** the attach waits for the binding and the attachment stays managed

#### Scenario: Attach during a zone deletion
- **WHEN** an operator attaches a managed key to a zone while DANS deletes it
- **THEN** the attach waits for the deletion, then fails because the zone is gone, and no attachment is recorded

#### Scenario: Zone held by a transfer-key change
- **WHEN** a zone creation or deletion cannot take the zone's lock within the database lock wait
- **THEN** DANS returns `503 Service Unavailable` and sends nothing to PowerDNS

#### Scenario: One database connection
- **WHEN** the request pool has a single connection
- **THEN** zone creation and deletion complete and record their outcomes

### Requirement: Key deletion holds zones with recorded attachments
Deleting a managed key SHALL also hold every zone that records an attachment of the key, including zones PowerDNS no longer lists it in, until the deletion's outcome is recorded. A zone that starts recording the key before the locks are held MUST refuse the deletion with `409 Conflict` before any upstream write.

#### Scenario: PowerDNS rejects a key deletion during a zone deletion
- **WHEN** a zone records an attachment PowerDNS no longer lists, a key deletion waits on PowerDNS, the zone is deleted through DANS, and PowerDNS rejects the key deletion
- **THEN** the zone deletion waits for the key deletion and then forgets the restored attachment, so a replacement zone gets no write from a resync
### Requirement: Zones changed outside DANS keep their attachments
DANS MUST describe zones deleted or recreated directly in PowerDNS as unseen by DANS: their attachments stay recorded until a detach or a zone creation through DANS.

#### Scenario: Zone recreated outside DANS
- **WHEN** a zone with a managed attachment is deleted and recreated directly in PowerDNS
- **THEN** drift reports the attachment as missing upstream, and a resync restores it to the new zone

## MODIFIED Requirements

### Requirement: Audited secret reveal
While the mode is on, DANS SHALL let operators explicitly reveal the stored secret of a managed key. It MUST durably record the reveal in the audit history, without the secret, before reading the stored secret. If that audit entry cannot be retained, DANS MUST return `503 Service Unavailable` and reveal nothing. Revealing a key DANS does not manage MUST be refused with `404 Not Found` without recording a reveal audit entry.

#### Scenario: Reveal a key secret
- **WHEN** an operator reveals a managed key's secret
- **THEN** DANS appends a sanitized reveal audit entry and returns the stored secret in a no-store response without reading PowerDNS

#### Scenario: Reveal audit unavailable
- **WHEN** the reveal audit entry cannot be retained
- **THEN** DANS returns `503 Service Unavailable` and does not read the stored secret

#### Scenario: Reveal an unmanaged key
- **WHEN** an operator reveals a key that exists only in PowerDNS
- **THEN** DANS returns `404 Not Found`, reveals nothing, and records no reveal audit entry

### Requirement: Transfer-key changes are not atomic with direct PowerDNS writes
DANS MUST describe the read-merge-write of attach, detach, and resync as unable to prevent a concurrent metadata write made directly to PowerDNS, bypassing DANS, from being overwritten. DANS MUST NOT retry a transfer-key write automatically.

#### Scenario: Concurrent direct metadata write
- **WHEN** a metadata write made directly to PowerDNS lands between DANS's read and its write
- **THEN** DANS reports only the outcome it observed and does not retry or reconcile automatically

### Requirement: TSIG mutations follow the DNS mutation audit contract
DANS SHALL record an audit intent before each TSIG mutation it sends to PowerDNS: key creation, rotation, and deletion, transfer-key attach and detach, and each resync push. It SHALL also record exactly one terminal outcome per intent. Mode switches, description changes, reveals, and attachments that DANS records or forgets without an upstream write SHALL be audited as management changes. Audit entries MUST identify the key and zone, and MUST NOT contain secrets.

#### Scenario: Audit an attach
- **WHEN** an operator attaches a transfer key and PowerDNS accepts the metadata write
- **THEN** the audit history contains a sanitized intent and a `succeeded` outcome naming the zone and key

#### Scenario: Record an attachment PowerDNS already lists
- **WHEN** an operator attaches a managed key that the zone's `TSIG-ALLOW-AXFR` already lists
- **THEN** DANS records the attachment, sends no metadata write, and the audit history contains a management event naming the zone and key

#### Scenario: Intent cannot be retained
- **WHEN** DANS cannot retain the audit intent for a TSIG mutation
- **THEN** DANS returns `503 Service Unavailable` and sends no upstream mutation
## REMOVED Requirements

### Requirement: PowerDNS is the source of truth for keys and secrets
**Reason**: In managed mode DANS stores keys, secrets, and attachments; in off mode DANS no longer manages TSIG at all.
**Migration**: See "DANS is the source of truth for managed keys" and "DANS TSIG routes are disabled while the mode is off".

### Requirement: Paginated TSIG key listing
**Reason**: Descriptions without keys (orphans) no longer exist; listing now distinguishes managed and unmanaged keys.
**Migration**: See "Managed key listing".

### Requirement: Create a key with its description
**Reason**: DANS now generates and stores the secret before pushing the key.
**Migration**: See "Create a managed key".

### Requirement: Creation outcomes keep descriptions consistent
**Reason**: Replaced by one push-outcome rule covering every managed change.
**Migration**: See "Managed changes are pushed once".

### Requirement: Describe existing keys
**Reason**: Only managed keys carry descriptions; keys created outside DANS are unmanaged and are not adopted.
**Migration**: See "Describe a managed key". The `tsig_key_descriptions` records are dropped; a paired-backup rollback restores them.

### Requirement: Live outbound transfer-key attachments
**Reason**: Attachments are now recorded by DANS and compared with the live metadata.
**Migration**: See "Zone transfer-key view".

### Requirement: Attach and detach transfer keys
**Reason**: Attach now requires a managed key and records the attachment.
**Migration**: See "Managed transfer-key attachments" and "Unmanaged keys and values can be removed through DANS".

### Requirement: DANS serializes its own TSIG changes
**Reason**: Orphaned descriptions no longer exist, and the serialized changes now include rotate and resync.
**Migration**: See "Managed TSIG changes are serialized".

### Requirement: Reference-guarded key deletion
**Reason**: PowerDNS writes are blocked in managed mode, so deletion detaches the key itself instead of refusing.
**Migration**: See "Deleting a managed key detaches it first".

### Requirement: PowerDNS-compatible TSIG routes remain unchanged
**Reason**: The PowerDNS-compatible TSIG writes are rejected while the mode is on.
**Migration**: See the `powerdns-api-gateway` requirement "TSIG writes are rejected in managed mode". The routes are unchanged while the mode is off.
