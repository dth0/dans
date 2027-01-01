# Spec Delta

## ADDED Requirements

### Requirement: Protect managed AXFR source metadata
While managed AXFR source mode is on, DANS SHALL reject otherwise valid operator writes to `ALLOW-AXFR-FROM` through PowerDNS-compatible routes with `409 Conflict` pointing to the DANS source controls. It MUST audit the refusal as a management event, without a forwarded mutation intent or upstream request.

#### Scenario: Create metadata by body
- **WHEN** an operator posts zone metadata whose body names `ALLOW-AXFR-FROM` while managed AXFR source mode is on
- **THEN** DANS rejects the request even for a zone with no managed attachments

#### Scenario: Replace or clear by path
- **WHEN** an operator sends `PUT` or `DELETE` for a zone's `ALLOW-AXFR-FROM` while managed AXFR source mode is on
- **THEN** DANS records the refusal and returns `409` without forwarding, including when the replacement list is empty

#### Scenario: Non-operator write
- **WHEN** an authenticated non-operator requests a valid metadata mutation
- **THEN** DANS returns `403` in either mode without exposing the mode or sending an upstream request

### Requirement: AXFR source mode leaves other compatibility behavior intact
DANS SHALL preserve authorization, validation, auditing and response fidelity for compatible metadata reads, writes to other kinds, and `ALLOW-AXFR-FROM` writes while source mode is off. TSIG mode alone MUST determine the TSIG-specific restrictions.

#### Scenario: Existing clients while off
- **WHEN** an operator replaces `ALLOW-AXFR-FROM` while source mode is off and TSIG mode is on
- **THEN** DANS forwards the write and returns the upstream result unchanged

#### Scenario: Independent modes
- **WHEN** source mode is on and TSIG mode is off
- **THEN** operator reads of `ALLOW-AXFR-FROM` and valid operator writes to `TSIG-ALLOW-AXFR` and `ALSO-NOTIFY` continue to pass through

#### Scenario: Both modes enabled
- **WHEN** both modes are on and an operator writes either protected metadata kind
- **THEN** the refusal identifies the corresponding DANS management route and neither write is forwarded
