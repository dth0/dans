## ADDED Requirements

### Requirement: Feature mode configuration gate
The `serve` configuration SHALL accept one boolean, `feature_mode_allowed` (`DANS_FEATURE_MODE_ALLOWED`, `--feature-mode-allowed`), that allows turning on every feature mode, including managed TSIG mode, defaulting to false and following the existing precedence and strict-validation rules. The setting MUST only allow enabling; it MUST NOT turn a mode on or off by itself.

#### Scenario: Default configuration
- **WHEN** DANS serves with no feature mode setting
- **THEN** a request to turn the mode on through that instance is refused and the mode is unchanged

#### Scenario: Invalid value
- **WHEN** the setting holds a non-boolean value
- **THEN** configuration loading fails with exit code 2

#### Scenario: Setting allows enabling
- **WHEN** DANS serves with `feature_mode_allowed` set to true
- **THEN** an operator can turn managed TSIG mode on through that instance

### Requirement: CLI switches and resyncs managed TSIG
The CLI SHALL provide commands to show, enable, and disable the TSIG mode, to show drift for all keys or one zone, to resync all keys or one zone, and to rotate a key. Enable, disable, resync, and rotate MUST require `--confirm`. A rotated secret SHALL be read and written under the same rules as created secrets.

#### Scenario: Enable without confirmation
- **WHEN** an operator runs the enable command without `--confirm`
- **THEN** the command exits with code 2 and sends no request

#### Scenario: Rotate a key from the CLI
- **WHEN** an operator rotates a managed key with `--confirm` and JSON output
- **THEN** stdout contains the new secret, stderr contains no secret, and the command exits with code 0

#### Scenario: Drift unknown
- **WHEN** the API reports that the drift read was incomplete
- **THEN** the command exits with code 1 and does not report the state as in sync

### Requirement: Integration QA verifies both TSIG modes
The required integration gate SHALL use only public interfaces to verify that with the mode off the PowerDNS TSIG routes work and the DANS TSIG routes report disabled. With the mode on, it SHALL verify PowerDNS TSIG writes are rejected, a DANS-created attached key signs a working AXFR while an unattached key is refused, rotation, drift after a direct metadata change, resync, delete with detach, and no secret in audit export or logs.

#### Scenario: Mode off
- **WHEN** the gate creates a key through the PowerDNS route with the mode off
- **THEN** the request succeeds and the DANS key list reports managed TSIG mode disabled

#### Scenario: Signed transfer in managed mode
- **WHEN** the gate turns the mode on, creates and attaches a key through DANS, and requests an AXFR signed with it
- **THEN** PowerDNS returns the zone transfer, and the same request signed with an unattached key is refused

#### Scenario: Drift and resync
- **WHEN** the gate removes the attachment directly in PowerDNS, reads drift, and resyncs the zone
- **THEN** drift lists the missing attachment and, after resync, the signed AXFR succeeds again

#### Scenario: No secret in evidence
- **WHEN** the gate exports audit history and inspects DANS logs after creating, rotating, revealing, and deleting keys
- **THEN** no TSIG secret value appears in either

### Requirement: CLI manages TSIG keys and transfer keys in managed mode
The CLI SHALL provide `tsig-keys` commands to list, get, create, describe, reveal, show usage, and delete keys, and `zones transfer-keys` commands to list, attach, and detach a zone's transfer keys, using only the public DANS API and the existing output, exit-status, and no-retry rules. They SHALL accept only the server ID `localhost` and reject a name prefix over 255 characters or a secret over 1024 characters before sending a request.

#### Scenario: Attach a transfer key from the CLI
- **WHEN** an operator runs the attach command for a managed key and zone with JSON output while the mode is on
- **THEN** stdout contains the resulting transfer-key list and the command exits with code 0

#### Scenario: Delete reports partial detach
- **WHEN** an operator runs the delete command with `--confirm` for a managed key and one of its detaches fails
- **THEN** stderr names the detached and failed zones, no key deletion is sent, and the command exits with code 1

#### Scenario: Mode off
- **WHEN** an operator runs any `tsig-keys` or `zones transfer-keys` command while the mode is off
- **THEN** stderr states that managed TSIG mode is disabled and the command exits with code 1

#### Scenario: Unsupported server or over-long input
- **WHEN** an operator passes a `--server` other than `localhost`, a name prefix over 255 characters, or a secret over 1024 characters
- **THEN** the command exits with code 2 and sends no request

#### Scenario: Deletion without confirmation
- **WHEN** an operator runs key deletion or transfer-key detach without `--confirm`
- **THEN** the command exits with code 2 and sends no request

## REMOVED Requirements

### Requirement: CLI manages TSIG keys and transfer keys
**Reason**: Deleting a referenced key no longer fails; it detaches the key first, and the commands now depend on the TSIG mode.
**Migration**: See "CLI manages TSIG keys and transfer keys in managed mode".


### Requirement: Integration QA verifies managed TSIG transfers
**Reason**: The gate now covers both TSIG modes, and the reference-guard refusal it checked no longer exists.
**Migration**: See "Integration QA verifies both TSIG modes".
