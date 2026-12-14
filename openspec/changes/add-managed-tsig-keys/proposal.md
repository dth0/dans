## Why

Operators who provision secondaries need TSIG keys and per-zone transfer permissions. Today, DANS reaches these only through raw, operator-only PowerDNS routes, and PowerDNS cannot record why a key exists. DANS should let operators create, describe, and attach transfer keys from the console, the CLI, and a DANS API. PowerDNS stays the single source of truth for secrets and zone metadata, and PowerDNS clients keep working.

## What Changes

- Add an operator-only DANS key record. It stores a mutable description with creator and updater attribution, matched to a PowerDNS TSIG key by its PowerDNS key ID, which PowerDNS derives from the key name. DANS never stores or logs TSIG secret material.
- Add operator-only `/api/v1/dans/servers/{server_id}/tsig-keys` operations:
  - list PowerDNS keys joined with their descriptions, flagging keys without a description and orphaned descriptions;
  - create a key upstream together with its description, accepting a supplied Base64 secret or letting PowerDNS generate one and returning it once;
  - add or edit the description of any existing key, including keys created through the PowerDNS API;
  - reveal an existing key's secret through an explicit, audited operator action that records no secret;
  - delete a key after a reference check.
- Add operator-only zone transfer-key operations that attach a key to, or detach it from, a zone's `TSIG-ALLOW-AXFR` metadata. Each operation reads the current values, merges the change, and writes the result in a single audited PowerDNS write. Attachments are always read live from PowerDNS and are never stored by DANS.
- Before deleting a key, scan every zone's `TSIG-ALLOW-AXFR` for references. If any zone still references the key, refuse the delete and list the referencing zones, so a later key with the same name cannot silently regain transfer access.
- Expose a "used by" view built from the same reference scan.
- Follow the existing mutation rules: each mutation sends one upstream request with an audit intent and an audit outcome; unknown outcomes are never replayed; nothing is rolled back automatically.
- Restrict algorithms to an allowlist of `hmac-sha256`, `hmac-sha384`, and `hmac-sha512`, defaulting to `hmac-sha256`.
- Add a console TSIG key section, a transfer-key picker on the zone page, and CLI commands covering every new workflow.
- Leave the PowerDNS TSIG key and zone metadata routes unchanged and available, so they and the DANS operations produce the same PowerDNS state.

### Non-goals

- Inbound transfer keys for secondary zones (`AXFR-MASTER-TSIG`) and DNS UPDATE keys (`TSIG-ALLOW-DNSUPDATE`). DNS UPDATE would bypass DANS authorization and audit.
- TSIG access for non-operators, or a new delegation-like grant.
- Storing, encrypting, fingerprinting, or reconciling TSIG secrets in DANS, or running a background process that keeps PowerDNS in sync.
- Secret rotation, key renaming through DANS, or a general zone settings framework.
- Blocking or changing the PowerDNS-compatible TSIG and metadata routes.

## Capabilities

### New Capabilities

- `zone-tsig-keys`: Operator-only TSIG key descriptions, key creation and deletion through DANS, live zone transfer-key attachment through `TSIG-ALLOW-AXFR`, the reference-checked delete, secret handling, audit, and coexistence with the PowerDNS-compatible routes.

### Modified Capabilities

- `management-console`: Add operator workflows for TSIG keys (list, create with one-time secret display, describe, audited reveal, delete with reference guard) and for attaching transfer keys on the zone page.
- `cli-configuration-qa`: Add CLI commands for TSIG keys and zone transfer keys, and require the integration gate to verify TSIG-signed zone transfers and the reference guard against real PowerDNS.

## Impact

- **Database:** one new migration adds a TSIG key description table; runtime grants are updated.
- **API:** new `/api/v1/dans` operations in `api/openapi/dans-overlay.yaml`, classed operator-only in `access-classes.json`; the generated client is regenerated. Rate-limit operation buckets apply to the new operation IDs with built-in defaults.
- **Server code:** new handlers in `internal/httpserver` and queries in `internal/database`, reusing the existing mutation audit path in `proxy.go` for upstream writes. The reference scan reads zone metadata upstream on demand only.
- **Console and CLI:** new console views in `web/src`, rebuilt embedded assets, and new `internal/cli` commands.
- **Documentation:** `CONTEXT.md` gains the terms "TSIG key", "Key description", and "Transfer key". `docs/frontend.md` drops TSIG from its list of future work. `docs/api.md` and `docs/cli.md` document the new operations, and the operations docs explain that direct PowerDNS writes bypass the reference guard.
- **QA:** new integration steps verify signed AXFR with real DNS queries.
