# Proposal

## Why

Operators who share secondaries across many zones have to repeat the same `ALLOW-AXFR-FROM` edits for every zone. PowerDNS stores a flat list, so it cannot tell an operator whether removing an address would also remove access needed by another group or an existing entry.

## What Changes

- Add an operator-only, deployment-wide managed AXFR source mode, off by default and independent of TSIG mode. Reuse `feature_mode_allowed` to gate enabling it.
- Define reusable named groups of IPv4 and IPv6 addresses and CIDRs. Each group can include PowerDNS's literal `AUTO-NS`, including as its only source.
- Attach multiple groups to a zone. Write their deduplicated union alongside existing unmanaged entries. Show every contributor, including unmanaged overlap. Detach only removes entries no longer needed by anyone.
- Preview the zones and metadata changes before confirming a group edit. Push the edit to all attached zones, report partial progress, and support explicit drift checks and resync without automatic retries.
- While enabled, reject PowerDNS-compatible writes to `ALLOW-AXFR-FROM` through DANS. Keep reads, unrelated metadata, and TSIG policy independent. Audit changes and forget zone-specific state when the zone is deleted or recreated through DANS.
- Expose these workflows through the public DANS API, CLI, and console. Explain that these are additional ways to allow transfers, not an IP restriction on signed transfers.

## Capabilities

### New Capabilities

- `axfr-source-groups`: Mode, reusable groups, live attachments, source ownership, preview and propagation, audit, drift, resync, and zone lifetime.

### Modified Capabilities

- `powerdns-api-gateway`: Guard writes to the managed metadata kind only while AXFR source mode is enabled.
- `management-console`: Operator mode control, source group management, impact preview, zone contributions, and recovery.
- `cli-configuration-qa`: Public API commands, confirmations, shared gate, and real PowerDNS transfer checks.

## Impact

- PostgreSQL migration and runtime grants for mode, groups, attachments, and per-zone ownership. No import or upstream change on upgrade.
- DANS OpenAPI overlay, access classes, rate-limit classification, database and HTTP services, CLI, embedded console, operating guides, and integration fixtures.
- No change to PowerDNS itself, its server-wide `allow-axfr-ips` setting, IAM groups, or managed TSIG state. Existing clients keep their current behavior unless an operator enables the new mode.
