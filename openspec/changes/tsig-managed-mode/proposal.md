# Proposal

## Why

TSIG keys and zone transfer access can be changed both through the PowerDNS-compatible routes and through the DANS TSIG routes, and PowerDNS is the only record of either. DANS therefore cannot guarantee which keys may transfer its zones. Some deployments want DANS to own TSIG completely; others want to keep using plain PowerDNS clients. An opt-in managed mode lets each deployment choose.

## What Changes

- Add a deployment-wide **TSIG mode**, stored in the database and off by default. Operators switch it with an audited `enable` or `disable` operation. A configuration gate, off by default, must allow turning it on. The gate is one setting, `feature_mode_allowed`, shared by every feature mode, so later modes need no new setting.
- **Mode off:** the PowerDNS-compatible TSIG and metadata routes behave exactly as they do today. **BREAKING**: the DANS TSIG routes, console section, and CLI commands answer "feature disabled" instead of the description-only behavior shipped by `add-managed-tsig-keys`.
- **Mode on:** DANS is the source of truth for TSIG keys (name, algorithm, secret, description) and for each zone's `TSIG-ALLOW-AXFR` attachments, stored in its database.
  - Every DANS change is pushed to PowerDNS once, with an audit intent and outcome, and never retried.
  - PowerDNS-compatible reads stay open, including the secret-returning key read.
  - PowerDNS-compatible writes to TSIG keys, writes to `TSIG-ALLOW-AXFR` metadata, and zone creation or update with `master_tsig_key_ids` are rejected with a pointer to the DANS routes.
  - DANS reports drift between its database and PowerDNS. An explicit, audited resync restores what the database holds and leaves keys and values DANS does not manage untouched.
  - A rotate operation replaces a key's secret.
- **Turning the mode on** starts empty and clears rows left from any earlier period. Keys already in PowerDNS show as unmanaged, and DANS can detach or delete them.
- **BREAKING**: DANS stores TSIG secrets in its database in plaintext, reversing the rule that PowerDNS is the only store of TSIG secrets. Existing description rows are not carried over.
- The secondary side (`AXFR-MASTER-TSIG`, `slave_tsig_key_ids`) stays outside DANS management.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `zone-tsig-keys`: replaces the description-only model with the off/on mode, database-owned keys and attachments, push, drift, resync, rotation, and mode switching.
- `powerdns-api-gateway`: the PowerDNS-compatible TSIG key, `TSIG-ALLOW-AXFR` metadata, and zone-creation routes reject TSIG writes while the mode is on.
- `management-console`: the TSIG section and transfer-key panel follow the mode, adding mode switching, drift, resync, and rotation, and showing "feature disabled" while off.
- `cli-configuration-qa`: adds mode, resync, and rotate commands and the shared feature-mode configuration gate, and the integration gate verifies both modes.
- `performance-resource-baseline`: the release executable ceiling rises from 24 MiB to 25 MiB, because the managed mode leaves the amd64 executable about 12 KB over 24 MiB. The 26 MiB image ceiling is unchanged.

## Impact

- **Code:** `internal/httpserver` (TSIG handler, passthrough classification for the PowerDNS routes), `internal/database` (new tables and migration, runtime grants), `internal/cli`, `web/src` (TSIG views), and the OpenAPI overlay and access classes.
- **API:** new mode, resync, drift, and rotate routes under `/api/v1/dans/servers/{server_id}`. Existing DANS TSIG routes change behavior by mode. PowerDNS-compatible writes gain a mode-dependent rejection. PowerDNS-compatible zone creation and deletion wait for a DANS transfer-key change on the zone, and return `503` when it holds the zone past the database lock wait.
- **Data:** a new migration for the mode, keys with secrets, and attachments. `tsig_key_descriptions` is retired.
- **Security and operations:** database backups and the restore rehearsal will hold live TSIG secrets. Logs, audit records, and audit export must still exclude them.
- **Docs:** `CONTEXT.md`, a new ADR on the secret-storage reversal, `docs/api.md`, `docs/cli.md`, `docs/frontend.md`, and the operations runbooks.
