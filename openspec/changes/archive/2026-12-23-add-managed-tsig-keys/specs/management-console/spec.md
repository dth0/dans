## ADDED Requirements

### Requirement: Operator TSIG key workflows
The console SHALL let DANS operators list and search TSIG keys with their descriptions, create a key with a supplied or generated secret, edit descriptions, explicitly reveal a secret, view zones using a key, and delete a key, all through the public API. Keys without descriptions and orphaned descriptions SHALL be distinguishable. Non-operators MUST NOT see TSIG navigation or data.

#### Scenario: Create a key and copy its generated secret
- **WHEN** an operator creates a key without supplying a secret
- **THEN** the console shows the returned secret once with a Copy action
- **AND** dismissing that view leaves only key metadata and description visible
- **AND** uncertain creation is reported without automatic resubmission

#### Scenario: Describe a key created outside DANS
- **WHEN** an operator opens a key listed as having no description and saves one
- **THEN** the console submits the description through the public API and shows it in the key list

#### Scenario: Reveal a secret on request
- **WHEN** an operator chooses Reveal on an existing key and confirms
- **THEN** the console shows the secret with a Copy action, explains that the reveal is audited, and does not keep the secret after the view closes

### Requirement: TSIG secrets stay out of browser persistence
The console MUST NOT write TSIG secrets to browser persistent storage, logs, URLs, history state, or later metadata views. Secret input and display fields SHALL be cleared when their dialog closes.

#### Scenario: Navigate away after reveal
- **WHEN** an operator reveals a secret and then navigates to another page
- **THEN** returning to the key shows no secret until another explicit reveal

### Requirement: Reference-guarded key deletion in the console
Deleting a key SHALL require explicit confirmation explaining that secondaries using the key will lose transfer access. When the API refuses because zones reference the key, the console SHALL list those zones and offer to detach the key from each zone. Each detach MUST be confirmed and its progress and result MUST remain visible before the delete is retried. The console MUST NOT perform hidden cascading writes.

#### Scenario: Delete a referenced key
- **WHEN** an operator confirms deletion of a key that two zones reference
- **THEN** the console shows the refusal and both zones, and sends no further mutation without new confirmation

#### Scenario: Detach from all, then delete
- **WHEN** an operator confirms detaching the key from each listed zone and one detach fails
- **THEN** the console reports which zones were detached and which failed, does not delete the key, and does not retry automatically

### Requirement: Zone transfer-key attachment
The zone detail page SHALL show its live transfer keys with descriptions and unresolved values, and SHALL let operators attach a key chosen from a searchable, paginated key picker or detach a key, each with explicit Save and confirmation for detach. The page MUST explain that the change is not atomic with direct PowerDNS metadata writes.

#### Scenario: Attach a key from the picker
- **WHEN** an operator searches the picker, selects a key beyond the first page, and saves
- **THEN** the console submits one attach request and shows the observed result and refreshed live list

#### Scenario: Unresolved value is present
- **WHEN** the zone's metadata contains a value matching no current key
- **THEN** the console shows it as unresolved and does not remove it when attaching or detaching another key

#### Scenario: Non-operator views a zone
- **WHEN** a non-operator opens zone detail
- **THEN** the console shows no transfer-key panel or TSIG data

### Requirement: Transfer-key detach targets the stored value
The console SHALL detach a transfer-key value only through its detach ID, and the detach confirmation SHALL list every value it removes. A value without a detach ID SHALL be shown as not a valid key name and MUST NOT offer detach.

#### Scenario: Detach a value containing an equals sign
- **WHEN** an operator detaches the unresolved value `my=5Fkey` from a zone that also lists `my_key`
- **THEN** the console sends that value's detach ID and the key `my_key` stays attached

#### Scenario: Value that is not a valid key name
- **WHEN** the zone's metadata contains a value that is not a valid key name
- **THEN** the console shows it as unresolved and not a valid key name, and offers no detach for it
