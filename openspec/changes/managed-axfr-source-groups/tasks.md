# Tasks

## 1. Source semantics and durable state

- [x] 1.1 Define AXFR source groups, attachments, owned entries and unmanaged overlap in `CONTEXT.md`. Verify the design's two-group example explains why the original host survives both detaches and why TSIG remains independent.
- [x] 1.2 Add validation and canonical source comparison. Test IPv4, IPv6, host prefixes, equivalent IPv6 spellings, contained networks, host bits, ports, scopes, empty input, `AUTO-NS` alone and mixed groups.
- [x] 1.3 Add the mode, definitions, attachment and ownership migration plus runtime grants. Verify a PostgreSQL upgrade starts off with no source state, keeps TSIG intact and enforces unique names, attachment uniqueness and restricted deletion. Update `docs/operations/database-roles.md` to match the grants.
- [x] 1.4 Add generated queries for revisions, literal prefix pagination, usage, ownership independent of attachments, mode periods and lifetime cleanup. Run `make generate` and `make generate-check`; test stale periods, retained definitions and pending ownership after the last detach against PostgreSQL.
- [x] 1.5 Add the source writer lock and reuse the zone lifetime lock order from the design. Verify cross-pool exclusion, stable multi-zone order, stale epoch refusal, lock timeout and operation through one pooled connection.

## 2. Public contracts, mode and gateway

- [x] 2.1 Define the mode, group, usage, preview, zone source, unmanaged removal, drift and resync operations in the OpenAPI overlay. Include progress and error bodies. Classify every operation as operator-only and assign rate-limit handling. Verify generated contract, authorization and bucket coverage tests and `make generate-check`.
- [x] 2.2 Read the mode in the authorization snapshot and implement audited switches with the existing enable gate. Test both instances, off-mode `409`, non-operator `403`, configuration refusal, no-op enable, re-enable without attachments, disable with gate off and all TSIG mode combinations.
- [x] 2.3 Guard PowerDNS-compatible metadata creation by body kind and replacement/deletion by path kind. Test `409` with route guidance and rejection audit but no intent or forwarding, non-operator denial, unchanged reads, other kinds and off-mode passthrough.
- [x] 2.4 Document independent switches, configuration, gateway refusals and re-enable consequences in `docs/api.md` and deployment guidance. Cross-check examples against actual mode responses and configuration tests.

## 3. Groups, zone ownership and lifetime

- [x] 3.1 Implement audited group creation, listing, get, usage and guarded deletion. Test duplicate names, literal prefix search beyond page one, invalid definitions, referenced delete `409` and unattached CRUD without upstream writes.
- [x] 3.2 Implement strict live metadata reads and a shared contribution and diff calculation. Test the design's ownership table, overlapping `AUTO-NS`, equivalent hosts, preserved unmanaged spelling and duplicates, malformed responses and opaque values.
- [x] 3.3 Implement audited per-zone propagation with ownership recorded before writes and retired after confirmed removal. Verify no-op, merged PUT, empty DELETE, intent failure, definite rejection, uncertain commit, lost response and no replay with handler and database tests.
- [x] 3.4 Implement the zone view, idempotent attach/detach and explicit unmanaged removal. Test two groups plus pre-existing overlaps, duplicate occurrence targeting, stale selection, unmanaged-to-managed handoff, last detach and the root zone.
- [x] 3.5 Forget source state inside existing zone lifetime transactions. Test bound, unbound and retried deletion, same-name creation after direct deletion, rebind without loss, literal names versus encoded IDs and concurrent changes through two instances.
- [x] 3.6 Document group and zone operations in `docs/api.md` with a before/after overlap example. Verify responses against the contract and ensure the docs distinguish source permissions from TSIG and server-wide grants.

## 4. Reviewed rollout and recovery

- [x] 4.1 Implement read-only edit previews with bounded pages and a stable identifier covering policy, proposal, usage, ownership and live state. Test additions, retained overlaps, no-op zones, incomplete reads and consistent pagination.
- [x] 4.2 Recheck confirmation under locks before committing the new group revision. Test that changed definitions, concurrent attachments, different proposals, mode cycles and intervening live changes invalidate the old preview without a write.
- [x] 4.3 Propagate confirmed edits in stable order and expose progress. Verify a three-zone rollout with a middle rejection and a timeout separately, including saved desired policy, per-write audit, pending removals, unattempted zones and no retries.
- [x] 4.4 Implement zone and deployment drift and explicit resync. Test missing sources, unmanaged-only zones, incomplete reads, stale owned values after final detach, restart after partial rollout, failure during resync and a second clean resync sending no writes.
- [x] 4.5 Add preview, progress and drift examples to `docs/api.md` and recovery steps to `docs/operations/runbooks.md`. Check them against the partial-rollout tests, including how to verify a failed revocation and the limits of direct PowerDNS edits.

## 5. CLI and console

- [x] 5.1 Implement `axfr mode`, `axfr-groups` and `zones axfr-sources` in the public API client and CLI. Test `AUTO-NS` alone, mixed sources, server restrictions, pagination, reviewed update, missing confirmations with no request, JSON output, partial failure diagnostics and no retries. Verify `docs/cli.md` examples against registered help.
- [x] 5.2 Add typed console API calls and operator-only mode controls. Verify path and error handling, gate refusal, independent TSIG visibility, disabled state and switch confirmations in frontend tests.
- [x] 5.3 Build group search, creation, usage, deletion and the edit preview flow. Test an `AUTO-NS`-only group, retained overlaps, guarded delete, multi-page review and stale previews requiring fresh confirmation.
- [x] 5.4 Add the zone picker, source provenance, detach and unmanaged removal confirmations, progress, drift and resync views. Verify shared sources remain visible, unknown outcomes are not retried and incomplete drift is not presented as clean.
- [x] 5.5 Update `docs/frontend.md`, run `make frontend-test` and `make frontend`, and exercise the embedded console as operator and non-operator. Verify keyboard navigation, narrow layouts and 200 percent zoom for preview and recovery.

## 6. Real-system verification

- [x] 6.1 Extend the isolated integration fixtures with controlled transfer sources and no matching global grant. Verify actual unsigned AXFR refusal, grant, overlap and final revocation plus independent signed AXFR, and check literal `AUTO-NS` on real PowerDNS separately from IP-only tests.
- [x] 6.2 Exercise mode changes across instances, existing unmanaged access, blocked compatible writes, two-zone edits, direct drift, explicit repair and same-name recreation through the public interfaces. Verify the existing paired backup and restore fixture still passes and retained source ownership survives restore.
- [x] 6.3 Run `make integration-contract` and `make integration` on both supported PostgreSQL legs. Check the existing TSIG path and sanitized audit outcomes alongside the new source workflows.
- [x] 6.4 Run the shared regression gates (`go test ./...`, `go test -race ./...`, `make generate-check`, `make frontend-test`, `make benchmark-check`), existing release footprint and ready-idle checks, and `openspec validate managed-axfr-source-groups --strict`. Record failures or measurements without relaxing existing limits.
