# Spec Delta

## Purpose

Let operators reuse named sets of AXFR sources across zones without taking ownership of existing PowerDNS permissions.

## ADDED Requirements

### Requirement: Independent operator-only AXFR source mode
DANS SHALL keep a deployment-wide AXFR source mode, initially off, independent of TSIG mode. Only operators may read or change this mode or use any AXFR source operation. Enabling MUST require `feature_mode_allowed`; disabling MUST NOT. While off, only the source mode routes remain available among these DANS operations.

#### Scenario: Non-operator request
- **WHEN** a non-operator requests source mode, group data or a zone's sources in either mode
- **THEN** DANS returns `403` without disclosing data or sending an upstream request

#### Scenario: Default installation
- **WHEN** an operator tries enabling without permission in configuration, then requests the group list
- **THEN** enabling returns `403` and listing returns `409` stating that managed AXFR source mode is disabled

#### Scenario: Switch across instances
- **WHEN** an operator enables the mode on an allowed instance
- **THEN** every instance observes it in subsequent authorization snapshots, regardless of its local gate, and TSIG mode is unchanged

### Requirement: Mode changes do not change PowerDNS
Switching the mode MUST NOT change upstream metadata. Re-enabling SHALL retain reusable definitions but start without attachments or ownership from previous periods. Existing values SHALL be unmanaged. Repeating the current mode MUST NOT reset state.

#### Scenario: Disable and re-enable
- **WHEN** an operator disables management, edits metadata while off and enables again
- **THEN** groups are available to attach, no earlier attachment is active, and resync neither restores nor removes any previous entry

### Requirement: Reusable source groups
Operators SHALL be able to create, inspect, list, edit and delete uniquely named groups, search by literal name prefix and list attached zones with bounded pagination. DANS MUST refuse deletion of an attached group with `409` and identify its usage. Group definitions alone MUST NOT grant access.

#### Scenario: Shared group in use
- **WHEN** an operator tries to delete a group attached to two zones
- **THEN** both attachments and the group remain, the usage view identifies both zones, and no upstream write occurs

#### Scenario: Unattached group
- **WHEN** an operator creates a group, finds it by prefix, edits it and deletes it without attaching it
- **THEN** no PowerDNS mutation occurs

### Requirement: Source validation and equality
A group SHALL contain IPv4 or IPv6 addresses or network prefixes, an optional `auto_ns` flag defaulting to false, or both. At least one source is required. DANS SHALL normalize equivalent addresses and host prefixes, deduplicate exact sources, and never collapse distinct overlapping networks. Invalid input MUST return `422` before any mutation.

#### Scenario: Mixed sources
- **WHEN** a group contains `192.0.2.10`, `192.0.2.10/32`, `192.0.2.0/24`, `2001:db8::1` and `2001:db8::/48`
- **THEN** the host appears once and the distinct host and network entries are all retained

#### Scenario: AUTO-NS alone
- **WHEN** a group with no addresses and `auto_ns` enabled is attached
- **THEN** its only contribution is the literal `AUTO-NS`, evaluated by PowerDNS for that zone, not a list of addresses resolved by DANS

#### Scenario: Invalid sources
- **WHEN** a group is empty with `auto_ns` off, or includes a hostname, address with port, scoped IPv6 address, malformed prefix or prefix with host bits set
- **THEN** DANS rejects the entire definition and preserves all previous state

### Requirement: Source contributions by zone
DANS SHALL support multiple group attachments per zone and multiple zones per group. The zone view MUST show attached groups, live entries, every group contributing each source, unrelated and overlapping unmanaged entries, and missing managed sources. Attach and detach SHALL be idempotent. No upstream write may be sent for an unchanged list.

#### Scenario: Groups overlap
- **WHEN** two groups supply `192.0.2.10` and `AUTO-NS` to one zone and the first is detached
- **THEN** each shared value remains once, its view names the second group, and only sources unique to the first group and owned by DANS are removed

#### Scenario: Last managed source
- **WHEN** the last group is detached and only its DANS-owned values remain
- **THEN** DANS clears `ALLOW-AXFR-FROM` for that zone, and repeating the detach sends no write

### Requirement: Preserve unmanaged entries including exact matches
DANS MUST NOT adopt a pre-existing entry on attach, edit or resync, even if it equals a group source. DANS MUST preserve unrelated values as received. Operators SHALL be able to remove an unmanaged contribution explicitly without removing any group's contribution.

#### Scenario: Existing address and AUTO-NS
- **WHEN** a zone already allows `192.0.2.10` and `AUTO-NS`, and a group supplying both and `198.51.100.8` is attached then detached
- **THEN** the overlapping values show both origins while attached and both remain afterward, but `198.51.100.8` is removed

#### Scenario: Remove only the unmanaged contribution
- **WHEN** an operator explicitly removes an unmanaged contribution also supplied by a group
- **THEN** the source remains listed for that group and is removed on final detach unless another contributor still needs it

### Requirement: Preview and confirm live group edits
DANS SHALL preview a group's proposed change without mutation, showing each attached zone and the actual metadata additions, removals and retained overlaps. A confirmed edit MUST correspond to that preview. DANS MUST refuse a stale preview with `409` before committing the edit or sending any write.

#### Scenario: Shared rollout
- **WHEN** an operator previews replacing an address for two zones where the old address is unmanaged on only the second, then confirms
- **THEN** both zones receive the new address, only the first loses the old one, and both attachments refer to the updated group

#### Scenario: Preview is stale
- **WHEN** a group, its affected zones, contributing sources or relevant live metadata change between preview and confirmation
- **THEN** confirmation requires a fresh preview and no mutation is made

### Requirement: Audited propagation and partial results
DANS SHALL commit confirmed desired state before propagation, audit management changes and retain an intent before each upstream mutation with a terminal outcome. DANS MUST stop on the first failure or unknown outcome, distinguish applied, failed or uncertain, and unattempted zones, and never automatically retry. Stored intent to remove obsolete managed sources MUST survive incomplete propagation.

#### Scenario: Failure during removal
- **WHEN** an edit removes a managed prefix from three zones and PowerDNS rejects the second update
- **THEN** the result identifies the first as applied, the second as failed and the third as unattempted, and the group stays edited so explicit resync can finish both removals

#### Scenario: Unknown result
- **WHEN** the connection fails after a metadata write was sent
- **THEN** DANS reports an unknown outcome without replay and retains enough information to compare the intended result with live metadata

#### Scenario: Audit unavailable
- **WHEN** an intent cannot be durably retained
- **THEN** no corresponding PowerDNS mutation is sent

### Requirement: Drift and explicit recovery
DANS SHALL compare desired contributions and ownership with live metadata on request for one zone or deployment-wide. It MUST distinguish missing sources, obsolete owned values and unmanaged entries. An incomplete read MUST NOT be reported as clean. Explicit resync SHALL reconcile only managed differences, including pending removals after the last detach.

#### Scenario: Upstream changes outside DANS
- **WHEN** a managed address disappears and a different unmanaged address is added directly in PowerDNS
- **THEN** drift identifies both changes, and resync restores the first and preserves the second

#### Scenario: Incomplete read
- **WHEN** a required metadata read fails or returns a malformed response
- **THEN** drift is reported as unknown, and no replacement list is derived from the failed read

#### Scenario: Recovery after last detach
- **WHEN** a timed-out final detach left an obsolete owned value upstream
- **THEN** resync removes it without disturbing unrelated values and another resync sends no write

### Requirement: Serialize changes across instances and zone lifetimes
DANS SHALL serialize overlapping source changes, mode switches and zone lifetime operations across instances. Stale mode periods MUST NOT write into new ones. DANS SHALL forget zone-specific attachments, ownership and pending changes on deletion or recreation through DANS without deleting group definitions or affecting other zones.

#### Scenario: Concurrent changes
- **WHEN** operators on two instances attach different groups to the same zone concurrently and both succeed
- **THEN** the zone contains both contributions and any original unmanaged entries

#### Scenario: Reused zone name
- **WHEN** a zone is deleted and recreated under the same name through DANS and sources are resynced
- **THEN** the new zone inherits no previous contribution or pending removal, including for an unbound zone or the root zone
