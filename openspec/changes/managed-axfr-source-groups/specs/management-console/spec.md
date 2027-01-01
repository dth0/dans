# Spec Delta

## ADDED Requirements

### Requirement: Operator AXFR source controls
The console SHALL expose the AXFR source mode and its confirmed switches to operators only. It MUST explain that re-enabling keeps group definitions but starts with no attachments, and that mode switches leave PowerDNS entries untouched. While off, group and zone source controls MUST be unavailable.

#### Scenario: Enabling is not permitted
- **WHEN** an operator cannot enable the mode because of deployment configuration
- **THEN** the console identifies the configuration restriction without implying that TSIG must be enabled

#### Scenario: Non-operator visits a zone
- **WHEN** a non-operator opens zone details in either mode
- **THEN** no AXFR source data, controls or navigation appear

### Requirement: Manage source groups and review edits
The console SHALL let operators search, create, inspect, edit and delete groups through the public API, browse attached zones and choose `AUTO-NS` separately from addresses and CIDRs. Before applying an edit it MUST display the proposed per-zone changes, including retained overlaps, and require explicit confirmation.

#### Scenario: AUTO-NS without addresses
- **WHEN** an operator enables `AUTO-NS` with the address list empty
- **THEN** the console accepts the group and explains that PowerDNS evaluates the zone's nameservers

#### Scenario: Another operator changes usage
- **WHEN** the API refuses an outdated preview
- **THEN** the console requires a new preview and confirmation rather than resubmitting

#### Scenario: Group still attached
- **WHEN** deletion is refused because a group is in use
- **THEN** the console offers its usage view and does not automatically detach any zone

### Requirement: Explain AXFR sources on the zone
The zone page SHALL let operators attach groups through a searchable paginated picker, confirm detach and explicitly remove unmanaged contributions. It MUST show every source's contributors and missing or obsolete entries, and explain that TSIG and server-wide IP allowances can independently authorize transfers.

#### Scenario: Overlap survives detach
- **WHEN** an operator detaches one of two groups supplying a pre-existing `AUTO-NS`
- **THEN** the refreshed view shows the remaining group and the unmanaged contribution for `AUTO-NS`

#### Scenario: Source group beyond the first page
- **WHEN** an operator searches for a group outside the loaded page
- **THEN** the operator can select it by prefix and explicitly save the attachment

### Requirement: AXFR source progress and recovery
The console SHALL show applied, failed, uncertain and unattempted zones after a partial operation. Operators SHALL be able to inspect drift and confirm explicit resync for one zone or all managed zones. The console MUST NOT retry mutations automatically.

#### Scenario: Uncertain rollout
- **WHEN** the second zone of a three-zone rollout has an unknown outcome
- **THEN** the first is shown as applied, the second as uncertain and the third as unattempted, with drift inspection available

#### Scenario: Incomplete drift
- **WHEN** the API cannot complete the comparison
- **THEN** the console reports unknown drift rather than an empty or clean result
