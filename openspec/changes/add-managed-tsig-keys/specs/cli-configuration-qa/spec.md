## ADDED Requirements

### Requirement: CLI manages TSIG keys and transfer keys
The CLI SHALL provide `tsig-keys` commands to list, get, create, describe, reveal, show usage, and delete keys, and `zones transfer-keys` commands to list, attach, and detach a zone's transfer keys. Every command SHALL use only the public DANS API and the existing output, exit-status, and no-retry rules. The commands SHALL accept only the server ID `localhost`, and SHALL reject a name prefix over 255 characters or a supplied secret over 1024 characters before sending a request.

#### Scenario: Attach a transfer key from the CLI
- **WHEN** an operator runs the attach command for an existing key and zone with JSON output
- **THEN** stdout contains the resulting transfer-key list and the command exits with code 0

#### Scenario: Referenced key deletion is refused
- **WHEN** an operator runs the delete command with `--confirm` for a key that zones reference
- **THEN** stderr names the referencing zones, no deletion is sent, and the command exits with code 1

#### Scenario: Unsupported server or over-long input
- **WHEN** an operator passes a `--server` other than `localhost`, a name prefix over 255 characters, or a secret over 1024 characters
- **THEN** the command exits with code 2 and sends no request

#### Scenario: Deletion without confirmation
- **WHEN** an operator runs key deletion or transfer-key detach without `--confirm`
- **THEN** the command exits with code 2 and sends no request

### Requirement: CLI TSIG secrets use approved sources
A supplied TSIG secret SHALL be accepted only from `DANS_TSIG_SECRET` or a mutually exclusive `--secret-file`, read under the existing file-secret rules, and MUST NOT be accepted as a literal flag. Generated or revealed secrets SHALL be written only to stdout in the command's result and MUST NOT appear in stderr or logs.

#### Scenario: Literal secret flag
- **WHEN** a caller passes a secret value as a literal command flag
- **THEN** the command rejects the flag with exit code 2 and sends no request

#### Scenario: Secret sources conflict
- **WHEN** both `DANS_TSIG_SECRET` and `--secret-file` are supplied
- **THEN** the command exits with code 2 and sends no request

#### Scenario: Reveal output
- **WHEN** an operator runs the reveal command with JSON output
- **THEN** stdout contains the key and secret, and stderr contains no secret

### Requirement: Integration QA verifies managed TSIG transfers
The required integration gate SHALL use only public interfaces to create a TSIG key with a description, attach it to a zone, and verify with real DNS queries that a signed AXFR using that key succeeds while one signed with an unattached key is refused. It SHALL verify the reference guard, detach, and delete, and that audit export contains no TSIG secret.

#### Scenario: Signed transfer works end to end
- **WHEN** the gate attaches a DANS-created key to a zone and requests an AXFR signed with that key
- **THEN** PowerDNS returns the zone transfer

#### Scenario: Guard and cleanup
- **WHEN** the gate deletes the still-attached key, then detaches it and deletes it again
- **THEN** the first delete is refused with the zone listed and the second succeeds with its description removed

#### Scenario: Keys created through the PowerDNS API
- **WHEN** the gate creates a key through the PowerDNS-compatible route
- **THEN** the DANS key list shows it without a description until one is added

#### Scenario: No secret in evidence
- **WHEN** the gate exports audit history and inspects DANS logs after creating, revealing, and deleting keys
- **THEN** no TSIG secret value appears in either
