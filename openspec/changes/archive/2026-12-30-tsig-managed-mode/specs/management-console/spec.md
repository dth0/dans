## ADDED Requirements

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

## MODIFIED Requirements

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
## REMOVED Requirements

### Requirement: Operator TSIG key workflows
**Reason**: Key workflows now depend on the TSIG mode and distinguish managed and unmanaged keys instead of described, undescribed, and orphaned ones.
**Migration**: See "Managed TSIG key workflows" and "Console TSIG views are disabled while the mode is off".

### Requirement: Reference-guarded key deletion in the console
**Reason**: Deleting a managed key now detaches it from its zones as part of the delete.
**Migration**: See "Deleting a key in the console shows each detach".
