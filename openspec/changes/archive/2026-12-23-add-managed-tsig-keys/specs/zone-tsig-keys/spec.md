## Purpose

Lets DANS operators create, describe, reveal, and delete PowerDNS TSIG keys, and authorize them for outbound zone transfers, while PowerDNS remains the only store of TSIG secrets and zone metadata.

## ADDED Requirements

### Requirement: Operator-only TSIG key management
Every DANS TSIG key and transfer-key operation SHALL be operator-only. A non-operator MUST receive `403 Forbidden`, MUST NOT receive key names, descriptions, attachments, or secrets, and MUST NOT cause an upstream request.

#### Scenario: Non-operator lists TSIG keys
- **WHEN** an enabled identity without the DANS operator role lists TSIG keys or a zone's transfer keys
- **THEN** DANS returns `403 Forbidden` and sends no upstream request

#### Scenario: Operator manages TSIG keys
- **WHEN** an enabled DANS operator calls a TSIG key or transfer-key operation
- **THEN** DANS evaluates the request under the rules in this capability

### Requirement: PowerDNS is the source of truth for keys and secrets
DANS SHALL read the existence, name, and algorithm of TSIG keys from PowerDNS on every request. It SHALL store only a description record per key, identified by PowerDNS key ID and containing the key name, description, and creator and updater attribution with times. For the operations in this capability, DANS MUST NOT persist, log, or derive data from TSIG secret material.

#### Scenario: Key exists only in PowerDNS
- **WHEN** a TSIG key exists upstream with no DANS description record
- **THEN** the DANS key list includes it with its name and algorithm and marks it as having no description

#### Scenario: Description outlives its key
- **WHEN** a DANS description record matches no current upstream key
- **THEN** the DANS key list reports that record as an orphaned description

#### Scenario: Secret never stored
- **WHEN** any TSIG key operation completes
- **THEN** DANS storage, logs, and audit history contain no TSIG secret value

### Requirement: Paginated TSIG key listing
DANS SHALL list the upstream TSIG keys joined with their description records in canonical name order, using bounded cursor pagination and an optional literal name-prefix filter. Orphaned descriptions MUST be included in the list and marked as orphaned.

#### Scenario: Find a key beyond the first page
- **WHEN** an operator filters by a name prefix that matches a key beyond the first unfiltered page
- **THEN** DANS returns that key without requiring the client to download every key

#### Scenario: Page past the longest key IDs
- **WHEN** a page ends with a key whose escaped ID has the maximum length
- **THEN** the next-page cursor is accepted by the API and continues after that key
- **AND** the same cursor is rejected under a different name-prefix filter

### Requirement: Create a key with its description
DANS SHALL create a TSIG key from a valid DNS key name, an algorithm from `hmac-sha256`, `hmac-sha384`, or `hmac-sha512` (default `hmac-sha256`), a description of 1 to 1024 characters, and an optional Base64 secret. When the secret is omitted, PowerDNS SHALL generate it. DANS MUST return the secret only in the successful creation response.

#### Scenario: Create with a generated secret
- **WHEN** an operator creates a key with a valid name and description and no secret
- **THEN** DANS returns the created key, its description, and the PowerDNS-generated secret once

#### Scenario: Create with a supplied secret
- **WHEN** an operator creates a key with a valid Base64 secret
- **THEN** PowerDNS stores that secret and DANS records only the description record

#### Scenario: Unsupported algorithm
- **WHEN** an operator requests `hmac-md5`, `hmac-sha1`, `hmac-sha224`, or any other algorithm outside the allowlist
- **THEN** DANS returns `422 Unprocessable Entity` and sends no upstream request

#### Scenario: Name already used upstream
- **WHEN** PowerDNS reports that a key with the requested name already exists
- **THEN** DANS returns the conflict, keeps any existing description record unchanged, and does not retry

### Requirement: Creation outcomes keep descriptions consistent
After a definite upstream failure, DANS MUST leave no new or changed description. After success, the requested description SHALL replace any orphaned description for that key ID. After an unknown outcome, DANS MUST NOT replay or roll back the request.

#### Scenario: Upstream rejects creation
- **WHEN** PowerDNS returns a definite failure for a key creation
- **THEN** no description for the requested key is added or changed

#### Scenario: Recreate a name with an orphaned description
- **WHEN** an operator creates a key whose PowerDNS key ID matches an orphaned description
- **THEN** the new description replaces the orphaned one

#### Scenario: Unknown creation outcome
- **WHEN** DANS cannot determine whether PowerDNS created the key
- **THEN** DANS records an `unknown` outcome, writes no new description, and does not replay the request
- **AND** later lists show either no such key or the key without the requested description

### Requirement: Describe existing keys
DANS SHALL let operators set or change the description of any current upstream TSIG key, including keys created through the PowerDNS-compatible API, and remove an orphaned description. Changing a description MUST NOT send an upstream mutation.

#### Scenario: Describe a key created outside DANS
- **WHEN** an operator sets a description on a key that has no description record
- **THEN** DANS creates the record attributed to that operator and later lists show the description

#### Scenario: Describe a missing key
- **WHEN** an operator sets a description for a key ID that does not exist upstream
- **THEN** DANS returns `404 Not Found` and creates no record

#### Scenario: Remove an orphaned description
- **WHEN** an operator deletes a description whose key no longer exists upstream
- **THEN** DANS removes the record without an upstream mutation

### Requirement: Audited secret reveal
DANS SHALL let operators explicitly reveal the secret of a current key. It MUST durably record the reveal in the audit history, without the secret, before reading the secret upstream. If that audit entry cannot be retained, DANS MUST return `503 Service Unavailable` and reveal nothing.

#### Scenario: Reveal a key secret
- **WHEN** an operator reveals an existing key's secret
- **THEN** DANS appends a sanitized reveal audit entry and returns the secret in a no-store response

#### Scenario: Reveal audit unavailable
- **WHEN** the reveal audit entry cannot be retained
- **THEN** DANS returns `503 Service Unavailable` and sends no upstream read for the secret

### Requirement: Live outbound transfer-key attachments
DANS SHALL report a zone's transfer keys from its current `TSIG-ALLOW-AXFR` metadata. Each value SHALL be matched to a current upstream key and its description. Values naming no current key MUST be reported as unresolved. Each value SHALL carry a detach ID that removes exactly that value, or none when the value is not a valid key name. A metadata response that does not name `TSIG-ALLOW-AXFR` with an array of values MUST be treated as an upstream error. DANS MUST NOT store attachments.

#### Scenario: Attachment made through the PowerDNS API
- **WHEN** an operator adds a key to `TSIG-ALLOW-AXFR` through the PowerDNS-compatible metadata route
- **THEN** the DANS transfer-key list for that zone includes the key

#### Scenario: Unresolved metadata value
- **WHEN** `TSIG-ALLOW-AXFR` contains a name matching no current upstream key
- **THEN** DANS lists the value as unresolved without changing it

#### Scenario: Value containing an equals sign
- **WHEN** `TSIG-ALLOW-AXFR` contains `my_key` and the unresolved value `my=5Fkey`, and key `my_key` exists
- **THEN** detaching with the unresolved value's detach ID removes only that value and keeps `my_key`

#### Scenario: Malformed metadata response
- **WHEN** PowerDNS answers a metadata read without the `TSIG-ALLOW-AXFR` kind, with `null` values, or with a `null` element among the values
- **THEN** DANS returns an upstream error and changes nothing

### Requirement: Attach and detach transfer keys
DANS SHALL attach a current key to, or detach a key from, a zone by re-reading `TSIG-ALLOW-AXFR` and writing the merged list in one audited upstream request. The write MUST preserve every other value. Attaching a key that is not current MUST be refused. Requests that do not change the list MUST NOT send a write.

#### Scenario: Attach a second key
- **WHEN** an operator attaches a key to a zone that already has a different transfer key
- **THEN** after success `TSIG-ALLOW-AXFR` contains both keys

#### Scenario: Attach a missing key
- **WHEN** an operator attaches a key ID that does not exist upstream
- **THEN** DANS returns `409 Conflict` and sends no metadata write

#### Scenario: Detach preserves unmanaged values
- **WHEN** an operator detaches one key from a zone whose metadata also contains an unresolved value
- **THEN** after success the metadata retains the unresolved value and every other key

#### Scenario: Repeated attach
- **WHEN** an operator attaches a key that is already attached
- **THEN** DANS returns success with the current list and sends no metadata write

### Requirement: DANS serializes its own TSIG changes
DANS SHALL serialize its TSIG key, description, attach, detach, and delete operations that touch the same zone or key, across every API instance sharing its database. Each SHALL stay serialized from its first upstream request through its outcome, and a delete from its reference scan. When a change cannot be serialized within the database lock wait, DANS MUST return `503 Service Unavailable` and send no upstream request.

#### Scenario: Concurrent detaches from one zone
- **WHEN** two operators detach different keys from one zone at the same time, through the same or different DANS instances
- **THEN** after both succeed, `TSIG-ALLOW-AXFR` contains neither key

#### Scenario: Delete races an attach
- **WHEN** an operator deletes a key while another operator attaches it to a zone through DANS
- **THEN** either the attach is refused because the key no longer exists, or the delete is refused with that zone listed
- **AND** no DANS attach leaves a deleted key referenced

#### Scenario: Delete races a recreation
- **WHEN** an operator deletes a key while another operator recreates a key with the same name and a new description through DANS
- **THEN** after both succeed, the recreated key keeps its new description

#### Scenario: Orphan removal races a recreation
- **WHEN** an operator removes an orphaned description while another operator recreates that key with a new description through DANS
- **THEN** after both succeed, the recreated key keeps its new description

#### Scenario: Description change races a delete
- **WHEN** an operator changes a key's description while another operator deletes that key through DANS
- **THEN** after both succeed, no description remains for the deleted key

#### Scenario: Change already in progress
- **WHEN** a change cannot be serialized before the database lock wait ends
- **THEN** DANS returns `503 Service Unavailable` and sends no upstream request

### Requirement: Transfer-key changes are not atomic with direct PowerDNS writes
DANS MUST describe the read-merge-write of attach and detach as unable to prevent a concurrent metadata write made directly to PowerDNS or through the PowerDNS-compatible routes from being overwritten. DANS MUST NOT retry a transfer-key write automatically.

#### Scenario: Concurrent direct metadata write
- **WHEN** a direct PowerDNS metadata write lands between DANS's read and its write
- **THEN** DANS reports only the outcome it observed and does not retry or reconcile automatically

### Requirement: Reference usage view
DANS SHALL report the zones whose current `TSIG-ALLOW-AXFR` references a given key name by reading every current zone's metadata on demand. If any required read fails or returns a malformed response, including a key or zone list that is not an array or contains `null` and a metadata value that is `null`, DANS MUST report the result as incomplete rather than as unreferenced.

#### Scenario: Key used by two zones
- **WHEN** an operator requests usage for a key attached to two zones
- **THEN** DANS returns both zones

#### Scenario: Usage scan fails partway
- **WHEN** one zone's metadata cannot be read during the scan
- **THEN** DANS returns an error and does not report the key as unreferenced

#### Scenario: Malformed scan response
- **WHEN** PowerDNS answers the key or zone list with `null` or a `null` entry, or a zone's metadata read without the `TSIG-ALLOW-AXFR` kind or with a `null` value
- **THEN** DANS reports the scan as incomplete, and a delete sends no upstream deletion

### Requirement: Reference-guarded key deletion
Before deleting a key, DANS SHALL perform the reference scan. If any zone references the key or the scan is incomplete, DANS MUST refuse the delete and send no deletion. A 2xx or 404 upstream deletion result SHALL count as completed and SHALL remove the description record.

#### Scenario: Delete a referenced key
- **WHEN** an operator deletes a key that one or more zones still list in `TSIG-ALLOW-AXFR`
- **THEN** DANS returns `409 Conflict` listing those zones and sends no upstream deletion

#### Scenario: Delete an unreferenced key
- **WHEN** an operator deletes a key that no zone references
- **THEN** DANS records an audit intent, sends one upstream deletion, and on success removes its description record

#### Scenario: Upstream deletion fails or is unknown
- **WHEN** the upstream deletion returns a definite failure or its outcome is unknown
- **THEN** DANS keeps the description record and does not retry the deletion

#### Scenario: Deletion through the PowerDNS API
- **WHEN** an operator deletes a key through the PowerDNS-compatible route
- **THEN** the gateway applies no reference guard and the DANS key list later reports the orphaned description

### Requirement: TSIG mutations follow the DNS mutation audit contract
DANS SHALL record an audit intent before each TSIG mutation it forwards: key creation, key deletion, and transfer-key attach and detach. It SHALL also record exactly one terminal outcome per intent. Description changes SHALL be audited as management changes. Audit entries MUST identify the key and zone, and MUST NOT contain secrets.

#### Scenario: Audit an attach
- **WHEN** an operator attaches a transfer key and PowerDNS accepts the metadata write
- **THEN** the audit history contains a sanitized intent and a `succeeded` outcome naming the zone and key

#### Scenario: Intent cannot be retained
- **WHEN** DANS cannot retain the audit intent for a TSIG mutation
- **THEN** DANS returns `503 Service Unavailable` and sends no upstream mutation

### Requirement: PowerDNS-compatible TSIG routes remain unchanged
DANS MUST keep the PowerDNS TSIG key and zone metadata routes available to operators with their existing classification, validation, audit, and response fidelity. The DANS operations in this capability MUST NOT change how those routes behave.

#### Scenario: PowerDNS client manages TSIG keys
- **WHEN** an operator's PowerDNS client creates a key and sets `TSIG-ALLOW-AXFR` through the compatibility routes
- **THEN** the requests behave as before and the DANS views show the resulting key and attachment
