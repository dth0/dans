# Spec Delta

## ADDED Requirements

### Requirement: Shared enable permission for AXFR sources
The existing `feature_mode_allowed` serve setting SHALL gate enabling managed AXFR sources independently from switching TSIG mode. Its default, precedence and validation MUST NOT change. Setting it alone MUST NOT enable source management.

#### Scenario: Configuration is not a switch
- **WHEN** a new installation starts with `DANS_FEATURE_MODE_ALLOWED=true`
- **THEN** both modes remain off until explicitly enabled, and enabling AXFR sources leaves TSIG mode off

### Requirement: Public CLI for AXFR sources
The CLI SHALL use the public DANS API for `axfr mode` show, enable and disable, `axfr-groups` list, get, create, usage, preview, update, delete, drift and resync, and `zones axfr-sources` list, attach, detach, remove-unmanaged, drift and resync. It MUST support addresses, CIDRs and independent `AUTO-NS` selection and follow the existing output, server, exit-code and no-retry conventions.

#### Scenario: Inspect a zone
- **WHEN** an operator lists zone sources in JSON after attaching an `AUTO-NS`-only group
- **THEN** stdout identifies the group and the literal source, stderr is empty and the exit code is 0

#### Scenario: Partial failure
- **WHEN** a confirmed group edit stops partway
- **THEN** the command exits 1 with progress and the failed or uncertain zone on stderr, identifies unattempted work and does not retry

### Requirement: Confirm source policy changes
The CLI MUST require `--confirm` for mode switches, group update and deletion, detach, unmanaged removal and resync. Update MUST also require the preview identifier returned for that exact proposed edit. Missing arguments MUST fail before any request.

#### Scenario: Missing preview
- **WHEN** an operator attempts an update with `--confirm` but no preview identifier
- **THEN** the command exits 2 and sends no request

#### Scenario: Apply a reviewed edit
- **WHEN** the operator supplies the reviewed definition, its preview identifier and `--confirm`
- **THEN** the CLI submits one update without silently obtaining a newer preview

### Requirement: Integration QA verifies managed AXFR source access
The real-system gate SHALL exercise both source modes through public interfaces across two DANS instances against PowerDNS 5.1.3. It MUST verify actual unsigned AXFR grants and refusals from controlled sources without an independent global grant, literal `AUTO-NS`, overlap, propagation, drift, explicit recovery, and coexistence with signed transfer access.

#### Scenario: Transfer authorization follows group membership
- **WHEN** an initially refused source gains access through two groups, loses one and then loses its last contribution
- **THEN** unsigned transfer succeeds with both groups and with just one, then fails after the final removal, while an independently authorized signed transfer still works

#### Scenario: Existing access survives
- **WHEN** the gate writes an unmanaged source while off, enables management and attaches then detaches a matching group
- **THEN** the unmanaged source remains, a compatible write to that kind is rejected while on, and the off-mode passthrough works again after disable

#### Scenario: Shared groups and repair
- **WHEN** one instance applies a reviewed edit to a group on two zones, and an out-of-band fixture removes a required entry from one zone
- **THEN** both zones first reflect the edit, the other instance detects the subsequent drift, and explicit resync restores the missing value without dropping unrelated metadata
