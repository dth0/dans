## Purpose

Let DANS operators and authenticated identities complete access management, credential, recovery, and audit workflows through the embedded console.

## Requirements

### Requirement: Operator identity and group workflows
The console SHALL let DANS operators list, create, inspect, and update identities and groups and manage direct group membership through the public API. Identity kind and handle and group handle SHALL remain immutable; lifecycle controls SHALL disable or re-enable resources rather than delete them. The console SHALL preserve current server authorization and last-enabled-operator protection.

#### Scenario: Administer an identity and its memberships
- **WHEN** a DANS operator creates a user or service identity and assigns it to a group
- **THEN** the identity, group membership, profile, and token metadata are inspectable in the console
- **AND** token creation requires a separate explicit action

#### Scenario: Reject stale operator authority
- **WHEN** the caller loses operator authority while an administration page is open
- **THEN** subsequent operator-only actions are rejected by the API and the console explains the loss of access
- **AND** the console does not retry mutations or imply that disabled controls enforce authorization

### Requirement: Current authority and retained assignments
Identity details SHALL distinguish effective authority now from retained assignments, including direct and group provenance, and SHALL display operator authority explicitly. Disabled identities SHALL have no usable authority. Disabled groups SHALL contribute no effective authority while retaining visible membership and assignments. Re-enable confirmations SHALL explain that retained access can become usable again; retired zone-lifetime grants SHALL never be represented as recoverable authority.

#### Scenario: Inspect and re-enable a disabled identity
- **WHEN** an operator inspects a disabled identity that retains memberships, tokens, and delegations
- **THEN** the console shows no usable authority and separately exposes retained assignments and token metadata
- **AND** re-enabling requires confirmation explaining restoration of eligible access

#### Scenario: Explain group and operator authority
- **WHEN** an operator inspects access contributed by an enabled group or the DANS operator role
- **THEN** the console identifies the source rather than presenting an unexplained flat delegation list
- **AND** disabled-group assignments remain inspectable without counting as effective authority

### Requirement: Self-service and token interaction
Every enabled identity SHALL have console access to its own read-only profile, memberships, effective authority, and token list/create/revoke operations. Token creation SHALL accept a label and optional expiry and reveal the returned secret once with a Copy action. Token secrets SHALL NOT enter browser persistent storage, logs, URLs, or subsequent metadata views. The token backing the current sign-in SHALL be marked. Self-revocation, self-disablement, and self-demotion SHALL require explicit consequence confirmation, subject to existing API permissions and operator protection.

#### Scenario: Issue a token without implicit credentials
- **WHEN** an authorized caller explicitly creates a token
- **THEN** the console displays its secret once and offers Copy
- **AND** dismissing the secret view leaves only metadata available
- **AND** uncertain issuance is not automatically resubmitted

#### Scenario: Revoke the token backing the browser session
- **WHEN** the caller confirms revocation of the marked sign-in token
- **THEN** the console explains that sessions backed by that token end and transitions to sign-in when authentication is no longer valid
- **AND** unrelated tokens are not revoked

### Requirement: Bounded management browsing and selection
Every management list and identity/group selector SHALL use bounded server-side pagination, including collections used to assign memberships and delegations. Identity and group search SHALL support literal handle prefixes across the complete matching collection, not only loaded rows. Changing filters SHALL reset pagination. Loading, empty, error, disabled, and permission-limited states SHALL remain usable with keyboard navigation and at narrow widths and 200 percent zoom.

#### Scenario: Select a match beyond the first page
- **WHEN** an operator searches for an identity or group whose match is beyond the initially loaded page
- **THEN** server-side search and pagination make that resource selectable without downloading the entire collection

#### Scenario: Validate synthetic management capacity
- **WHEN** the console is exercised with 1,000 identities, 100 groups, 1,000 members in a group, 100 tokens per identity, and 100,000 audit events
- **THEN** lists, relationship views, and selectors remain paginated and audit export retains bounded memory
- **AND** these validation targets are not enforced as product limits

### Requirement: Guided zone binding recovery
The console SHALL let operators list and inspect bindings, bind eligible current zones, explicitly observe upstream state, and perform eligible confirm-absent, retry-delete, and rebind operations. It SHALL explain action consequences and require confirmation for mutations. Observation SHALL NOT silently perform recovery. Unknown outcomes SHALL remain distinguishable from success and failure, with no automatic mutation retries.

#### Scenario: Recover a retired lifetime
- **WHEN** an operator inspects a retired binding after failed or uncertain deletion
- **THEN** the console shows its known state and an explicit upstream observation action
- **AND** eligible recovery actions explain that the old binding remains retired and old delegations are not restored
- **AND** choosing retry-delete submits one new explicitly confirmed mutation

### Requirement: Filtered audit download
The console SHALL expose existing actor, action, target type, target ID, and result filters and offer all matching audit events as a streamed NDJSON download. It SHALL identify the export as a traversal of live history, not a cross-page snapshot. The browser SHALL NOT accumulate the entire export in application memory or report a download complete merely because it has started. Interrupted transfers SHALL fail visibly.

#### Scenario: Download filtered history
- **WHEN** a DANS operator exports the current filters
- **THEN** the download includes matching pages without a hidden page or row cap
- **AND** the download uses ordinary browser completion/failure handling or an equally explicit verified completion mechanism

### Requirement: TSIG secrets stay out of browser persistence
The console MUST NOT write TSIG secrets to browser persistent storage, logs, URLs, history state, or later metadata views. Secret input and display fields SHALL be cleared when their dialog closes.

#### Scenario: Navigate away after reveal
- **WHEN** an operator reveals a secret and then navigates to another page
- **THEN** returning to the key shows no secret until another explicit reveal

### Requirement: Zone transfer-key attachment
While the TSIG mode is on, the zone detail page SHALL show its live transfer keys with descriptions, marking managed attachments, unmanaged values, and managed attachments missing upstream. It SHALL let operators attach a managed key chosen from a searchable, paginated key picker or detach a value, each with explicit Save and confirmation for detach. The page MUST explain that direct PowerDNS changes appear as drift.

#### Scenario: Attach a key from the picker
- **WHEN** an operator searches the picker, selects a managed key beyond the first page, and saves
- **THEN** the console submits one attach request and shows the observed result and refreshed live list

#### Scenario: Unresolved value is present
- **WHEN** the zone's metadata contains a value that DANS does not manage
- **THEN** the console shows it as unmanaged and does not remove it when attaching or detaching another key

#### Scenario: Non-operator views a zone
- **WHEN** a non-operator opens zone detail
- **THEN** the console shows no transfer-key panel or TSIG data

### Requirement: Transfer-key detach targets the stored value
While the TSIG mode is on, the console SHALL detach a transfer-key value only through its detach ID, and the detach confirmation SHALL list every value it removes. A value without a detach ID SHALL be shown as not a valid key name and MUST NOT offer detach.

#### Scenario: Detach a value containing an equals sign
- **WHEN** an operator detaches the unmanaged value `my=5Fkey` from a zone that also lists `my_key`
- **THEN** the console sends that value's detach ID and the key `my_key` stays attached

#### Scenario: Value that is not a valid key name
- **WHEN** the zone's metadata contains a value that is not a valid key name
- **THEN** the console shows it as unmanaged and not a valid key name, and offers no detach for it

### Requirement: Console shows and switches the TSIG mode
The console SHALL show DANS operators the current TSIG mode and let them turn it on or off with explicit confirmation. The enable confirmation MUST explain that managed keys start empty and PowerDNS TSIG writes will be rejected. A refusal because configuration does not allow the mode SHALL be shown as such.

#### Scenario: Enable from the console
- **WHEN** an operator confirms turning the mode on and the API accepts it
- **THEN** the console shows the mode as on and the TSIG key section becomes available

#### Scenario: Enable refused by configuration
- **WHEN** the API refuses to turn the mode on because configuration does not allow it
- **THEN** the console reports that the deployment configuration does not allow managed TSIG mode

### Requirement: Console TSIG views are disabled while the mode is off
While the TSIG mode is off, the console SHALL hide the TSIG key section and the zone transfer-key panel, and SHALL show operators that managed TSIG mode is disabled. Non-operators MUST NOT see TSIG navigation or data in either mode.

#### Scenario: Operator opens TSIG keys while off
- **WHEN** an operator opens the TSIG area while the mode is off
- **THEN** the console shows that managed TSIG mode is disabled and offers the mode switch, and lists no keys

### Requirement: Managed TSIG key workflows
While the mode is on, the console SHALL let operators list and search managed and unmanaged keys, create a key with a supplied or generated secret, edit a managed key's description, reveal a secret on request, view zones using a key, and delete a key, all through the public API. Managed and unmanaged keys SHALL be distinguishable.

#### Scenario: Create a key and copy its generated secret
- **WHEN** an operator creates a key without supplying a secret
- **THEN** the console shows the returned secret once with a Copy action, and dismissing that view leaves only key metadata and description visible

#### Scenario: Unmanaged key
- **WHEN** the key list contains a key that DANS does not manage
- **THEN** the console marks it unmanaged and offers delete but not describe, rotate, or attach

### Requirement: Rotate a key from the console
While the mode is on, the console SHALL let operators rotate a managed key's secret after a confirmation explaining that secondaries using the key lose transfer access until they receive the new secret. The new secret SHALL be shown once with a Copy action.

#### Scenario: Rotate a key
- **WHEN** an operator confirms rotation of a managed key
- **THEN** the console submits one rotate request, shows the new secret once, reloads the key list, and does not keep it after the view closes

### Requirement: Deleting a key in the console shows each detach
While the mode is on, deleting a managed key SHALL require confirmation listing the zones it will be detached from. The console SHALL show which zones were detached and, on failure, which failed, and MUST NOT retry automatically.

#### Scenario: Delete fails partway
- **WHEN** a delete detaches the key from one zone and fails on the next
- **THEN** the console shows the detached zone, the failed zone, and that the key still exists

#### Scenario: Deleted key is already gone
- **WHEN** a delete is answered with `404 Not Found`
- **THEN** the console says the key no longer exists instead of saying it still exists

### Requirement: Drift and resync in the console
While the mode is on, the console SHALL show the drift report for all keys and for each zone, and let operators start a resync after confirmation. The result SHALL show what was applied and any failure, and the console MUST NOT resync automatically.

#### Scenario: Resync a zone
- **WHEN** an operator views a zone with a managed attachment missing upstream and confirms resync
- **THEN** the console shows the attachment applied and the refreshed transfer-key list

#### Scenario: Drift read incomplete
- **WHEN** the drift report cannot be completed
- **THEN** the console reports that drift is unknown rather than showing no drift
