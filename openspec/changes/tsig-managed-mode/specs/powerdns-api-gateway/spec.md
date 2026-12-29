## ADDED Requirements

### Requirement: TSIG writes are rejected in managed mode
While the TSIG mode is on, the gateway MUST reject PowerDNS-compatible writes to TSIG keys, writes to zone metadata of kind `TSIG-ALLOW-AXFR`, zone creation with a non-empty `master_tsig_key_ids`, and zone updates whose `master_tsig_key_ids` is present and not `null`, with `409 Conflict` naming the DANS route to use. It MUST NOT forward them or record an audit intent, and SHALL record the rejection as a management audit event.

#### Scenario: Create a key through the PowerDNS route
- **WHEN** an operator sends `POST /api/v1/servers/localhost/tsigkeys` while the mode is on
- **THEN** DANS returns `409 Conflict` naming the DANS TSIG key route, sends no upstream request, and records the rejection

#### Scenario: Set TSIG-ALLOW-AXFR through the metadata route
- **WHEN** an operator writes `TSIG-ALLOW-AXFR` metadata for a zone through the PowerDNS route while the mode is on
- **THEN** DANS returns `409 Conflict` naming the DANS transfer-key route and the metadata is unchanged

#### Scenario: Create a zone with master TSIG keys
- **WHEN** an operator creates a zone with `master_tsig_key_ids` set while the mode is on
- **THEN** DANS returns `409 Conflict` and no zone is created

#### Scenario: Update a zone's master TSIG keys
- **WHEN** an operator sends `PUT /api/v1/servers/localhost/zones/{id}` with `master_tsig_key_ids` set, even to an empty list, while the mode is on
- **THEN** DANS returns `409 Conflict` naming the DANS transfer-key route, sends no upstream request, and the zone's `TSIG-ALLOW-AXFR` is unchanged

#### Scenario: Write another metadata kind
- **WHEN** an operator writes a metadata kind other than `TSIG-ALLOW-AXFR` while the mode is on
- **THEN** the request is forwarded as before

### Requirement: TSIG reads and secondary-side TSIG stay open in managed mode
While the TSIG mode is on, the gateway SHALL forward PowerDNS-compatible TSIG key and metadata reads, including reads that return secrets, and writes that set `slave_tsig_key_ids` or `AXFR-MASTER-TSIG`, with their existing classification and audit.

#### Scenario: Read a key secret through the PowerDNS route
- **WHEN** an operator sends `GET /api/v1/servers/localhost/tsigkeys/{id}` while the mode is on
- **THEN** the request is forwarded and the PowerDNS response is returned as before

#### Scenario: Set a secondary zone's TSIG key
- **WHEN** an operator writes `AXFR-MASTER-TSIG` metadata while the mode is on
- **THEN** the request is forwarded as before

### Requirement: TSIG routes are unchanged while managed mode is off
While the TSIG mode is off, the PowerDNS-compatible TSIG key and zone metadata routes SHALL keep their existing classification, validation, audit, and response fidelity.

#### Scenario: PowerDNS client manages TSIG keys while off
- **WHEN** an operator's PowerDNS client creates a key and sets `TSIG-ALLOW-AXFR` through the compatibility routes while the mode is off
- **THEN** the requests are forwarded and behave as they do without DANS TSIG management
