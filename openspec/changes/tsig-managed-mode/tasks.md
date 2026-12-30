# Tasks

## 1. Glossary, ADR, and storage

- [x] 1.1 Update `CONTEXT.md`: redefine **TSIG key** for managed mode, retire **Key description**, and add **TSIG mode**, **Managed key**, and **Unmanaged key**; verify each definition matches the wording in the `zone-tsig-keys` delta spec.
- [x] 1.2 Write `docs/adr/0015-store-tsig-secrets-in-managed-mode.md` recording plaintext secret storage, the reversal of the previous design's D1, the database-held mode with its config gate, and the shared mode lock added to ADR-0014; verify it links ADR-0006, ADR-0009, and ADR-0014 and matches design D1, D2, and D4.
- [x] 1.3 Add the next migration in `internal/database/migrations/`: the single-row mode table (`off`, epoch 0), `tsig_managed_keys` and `tsig_managed_attachments` from D4, and dropping `tsig_key_descriptions`; update `internal/database/privileges/runtime.sql`; verify `go test ./internal/database/...` passes, including the migration tests showing older binaries refuse the newer schema.
- [x] 1.4 Add queries for reading the mode in the request snapshot, switching it (incrementing the epoch and clearing earlier-epoch rows in one transaction), and managed key and attachment CRUD filtered by the current epoch; run `make generate` and add the generated files to `generate-check`; verify `make generate-check` passes and PostgreSQL integration tests show that re-enabling hides earlier-epoch rows and that a description of 0 or 1025 characters is rejected.
- [x] 1.5 Add the shared mode lock to the TSIG lock helpers: managed changes take it in shared form before key and zone locks, and switches take it exclusively; verify with PostgreSQL tests across two pools showing a switch waits for an in-flight change, blocks new ones, and returns `ErrTSIGLockUnavailable` at `lock_timeout`.

## 2. Configuration gate

- [x] 2.1 Add the boolean `serve` setting `feature_mode_allowed` (default `false`), shared by every feature mode, with its environment variable `DANS_FEATURE_MODE_ALLOWED`, following the existing precedence and strict-validation rules; verify with config tests for the default, each precedence layer, and a non-boolean value failing with exit code 2.
- [x] 2.2 Document the setting in `docs/cli.md` and the deployment docs, stating that it only allows enabling and should be set the same on every instance; verify the documented key and environment variable match a config test fixture.

## 3. API contract

- [x] 3.1 Update `api/openapi/dans-overlay.yaml`: add the mode read, enable, and disable routes, rotate, key and zone drift, and key and zone resync; change key and transfer-key schemas to `managed|unmanaged` (and `missing_upstream` for attachments); drop the description-only fields and orphan status; add the delete-with-detach result; class every route operator-only in `access-classes.json`; and regenerate. Verify `make generate-check` passes and contract tests show every new operation ID is classified operator-only and resolves to a rate-limit bucket.

## 4. Server: mode (`internal/httpserver`)

- [x] 4.1 Read the TSIG mode in each request's authorization snapshot and expose it to the TSIG handler and the passthrough; verify with tests that a switch committed before a request's snapshot applies to it and one committed after does not.
- [x] 4.2 Implement the mode read, enable, and disable routes (D2): enable returns `403` unless the instance's gate allows it, and both record `dans.tsig_mode.enable` or `.disable`; verify with handler tests for gate off, gate on, disable with gate off, a non-operator receiving `403`, epoch increment and earlier-row clearing on enable, and `503` when the mode lock wait ends.
- [x] 4.3 Return `409` "managed TSIG mode is disabled" from every DANS TSIG route except the mode routes while the mode is off (D3); verify with a table-driven test over every TSIG operation ID showing `409`, no upstream request, and no state change.

## 5. Server: managed keys (`internal/httpserver`)

- [x] 5.1 Implement managed key listing (D4, D7 categories): merge current-epoch rows with the live PowerDNS key list, mark `managed` or `unmanaged`, keep the canonical-name cursor and prefix filter, and return no secrets; verify with handler tests for each status, a prefix match beyond the first page, and cursor continuation.
- [x] 5.2 Implement create (D5): validate, generate the secret when absent (32, 48, or 64 random bytes by algorithm), store the row with the intent, push `POST /tsigkeys` once, undo the row on a definite failure, and keep it on an unknown outcome; verify with tests for a generated secret returned once, a supplied secret, `422` for disallowed algorithms with no upstream request, `409` when a managed or unmanaged key has the name, row undo after a definite failure, row kept and no replay after an unknown outcome, and a digest that is identical for two secrets.
- [x] 5.3 Implement describe for managed keys with no upstream request and `404` for unmanaged keys; verify with handler tests for both cases and the `dans.tsig_key_description.update` audit event.
- [x] 5.4 Implement rotate (D5): optional supplied secret, `PUT /tsigkeys/{id}` once, `dans.tsig_key.rotate` with a secret-free digest, and the new secret returned once; verify with tests for generated and supplied secrets, `404` for an unmanaged key, row revert on a definite failure, and row kept on an unknown outcome.
- [x] 5.5 Serve reveal from the managed row while keeping the audit-before-read rule; verify with tests that the audit event commits before the secret is returned, audit failure returns `503`, and the response carries `Cache-Control: no-store`.

## 6. Server: attachments, delete, drift, and resync (`internal/httpserver`)

- [x] 6.1 Implement the zone transfer-key view (live values marked managed, unmanaged, or missing upstream, with `detach_id`) and managed attach and detach (record the attachment, merge one value, one audited `PUT` or emptying `DELETE`, preserving other values); verify with tests for attaching beside an unmanaged value, `409` for attaching an unmanaged key, a repeated attach with no write, the `=` detach ID case, and a malformed metadata response returning `502`.
- [x] 6.2 Allow detach and delete of unmanaged values and keys without recording them (D8); verify with tests that detach preserves other values, an unmanaged delete sends one audited deletion, and no managed row appears.
- [x] 6.3 Implement delete with detach (D5): one audited metadata write per zone listing the key, then `DELETE /tsigkeys/{id}` and row removal, stopping at the first failure; verify with tests for a two-zone success, a second-zone failure that keeps the key and reports the detached zone, and no retry.
- [x] 6.4 Implement key and zone drift reports (D7) with no secrets and `503` on any failed read; verify with tests for a missing upstream key, an algorithm mismatch, a secret mismatch reported without values, an attachment missing upstream, unmanaged items, and an incomplete read.
- [x] 6.5 Implement key and zone resync (D7): push only differences, one audited request each, never touch unmanaged items, and stop at the first failure; verify with tests for restoring a removed attachment with unmanaged values unchanged, re-creating a missing key with the stored secret, nothing to apply, and a partial failure report.
- [x] 6.6 Add an application test that enables the mode, then creates, rotates, reveals, attaches, resyncs, and deletes a key with a known secret, asserting that the secret appears in no log line, audit record, or audit export; verify it passes under `go test ./internal/httpserver/...` and the PostgreSQL integration tag.
- [x] 6.7 Document both modes, every new and changed route, status codes, and the drift layout in `docs/api.md`; verify the documented examples match handler test fixtures.

## 7. Gateway rejection (`internal/httpserver`)

- [x] 7.1 Reject PowerDNS-compatible TSIG writes while the mode is on (D6): `/tsigkeys` writes, metadata writes of kind `TSIG-ALLOW-AXFR` (including the kind inside a `POST /zones/{z}/metadata` body), and `POST /zones` with non-empty `master_tsig_key_ids` and `PUT /zones/{z}` with non-null `master_tsig_key_ids`, returning `409` naming the DANS route, recording `dans.powerdns_tsig_write.rejected`, and recording no intent; verify with proxy tests for each case, no upstream request, and the audit event.
- [x] 7.2 Verify pass-through behavior with regression tests: with the mode off, every TSIG route behaves as before; with the mode on, reads (including `GET /tsigkeys/{id}`), other metadata kinds, `AXFR-MASTER-TSIG`, and `slave_tsig_key_ids` are forwarded with their existing audit; verify the existing `proxy_test.go` and compatibility cases pass unchanged.

## 8. CLI (`internal/cli`)

- [x] 8.1 Add `dans tsig mode show|enable|disable`, `dans tsig-keys drift|resync|rotate`, and `dans zones transfer-keys drift|resync`, with `--confirm` required for enable, disable, resync, and rotate and secrets from `DANS_TSIG_SECRET` or `--secret-file` only; verify with CLI tests for missing `--confirm` (exit 2, no request), rotate JSON output with no secret on stderr, and an incomplete drift read (exit 1).
- [x] 8.2 Update existing `tsig-keys` and `zones transfer-keys` commands for managed mode: the mode-off message with exit 1, and delete reporting detached and failed zones on stderr; verify with CLI tests for each.
- [x] 8.3 Document the new and changed commands, flags, and exit codes in `docs/cli.md`; verify every documented command matches the registered command tree in a CLI help test.

## 9. Web console (`web/src`)

- [x] 9.1 Update `web/src/api.ts` with the mode, rotate, drift, and resync operations and the new statuses; verify with `web/src/api.test.ts` cases for request paths and error mapping.
- [x] 9.2 Add the mode view and switch with confirmations, the gate-refusal message, and the disabled state that hides the TSIG section and transfer-key panel; verify with frontend tests under `make frontend-test`, including that non-operators see no TSIG navigation in either mode.
- [x] 9.3 Update the TSIG keys section for managed and unmanaged keys, add rotation with its warning, and replace reference-guarded deletion with delete-with-detach progress; verify with frontend tests for an unmanaged key offering only delete, a rotated secret shown once and cleared on close, and a partial delete failure.
- [x] 9.4 Update the Transfer keys panel (managed, unmanaged, and missing-upstream values; picker limited to managed keys) and add drift and resync views; verify with frontend tests for a resync that restores a missing attachment and an incomplete drift read shown as unknown.
- [x] 9.5 Update `docs/frontend.md` and rebuild with `make frontend`; verify `make frontend-test` passes and the committed `internal/webconsole/dist` matches a fresh build.

## 10. Operations docs

- [x] 10.1 Update `docs/operations/runbooks.md` and `docs/operations/database-roles.md`: backups and restore copies hold live TSIG secrets while the mode is on, the upgrade drops key descriptions (restored only by paired rollback), and how to enable the mode, read drift, and resync; verify each runbook step names a command that exists in the CLI help test.

## 11. Integration gate

- [x] 11.1 Extend `scripts/integration.sh` to use only public interfaces: with the mode off, create a key through the PowerDNS route and confirm the DANS TSIG routes report disabled. Then enable the mode and confirm a PowerDNS key write is rejected; create and attach a key through DANS; confirm with `dig` (key file mode 0600) that a signed AXFR succeeds and one signed with an unattached key is refused; rotate and confirm the old secret is refused; remove the attachment directly, confirm drift lists it, resync, and confirm the AXFR works again; delete with detach; and confirm audit export and DANS logs contain no secret. Verify `make integration` passes on both PostgreSQL legs and `make integration-contract` passes.

## 12. Final verification

- [x] 12.1 Run `go test ./...`, `go test -race ./...`, `make generate-check`, `make frontend-test`, `make benchmark-check`, the footprint and ready-idle checks, `make integration`, and `openspec validate tsig-managed-mode --strict`; verify everything passes and record results and any footprint change in `verification.md`.

## 13. Maintainer review (PR #22)

- [x] 13.1 Forget a zone's attachments when DANS deletes it (bound, unbound, and retried deletions) and when DANS creates a zone, under the zone's TSIG lock taken for the transaction, auditing `dans.zone_transfer_key.forget`; verify with PostgreSQL tests for each path, a rebind that keeps attachments, a deletion that times out while a transfer-key change holds the zone, and an application test that attaches, deletes, recreates, and resyncs with no write and clean drift.
- [x] 13.2 Refuse a managed change whose mode epoch changed after its snapshot, once it holds the mode lock; verify with a handler test that cycles the mode during a delete's zone scan and a table test over every changing operation.
- [x] 13.3 Report a commit DANS cannot confirm as `504` before any upstream request, keeping a reported rollback as `503`; verify with a classification unit test and handler tests for create, rotate, attach, delete, mode switch, and inside delete and resync progress, plus a console test for the message.
- [x] 13.4 Make the progress fields of `TSIGKeyDeleteFailed` and the new `TSIGResyncFailed` optional and use them for every `409`, `502`, `503`, and `504` of delete and both resyncs; verify with a contract test validating real handler responses against the embedded OpenAPI document.
- [x] 13.5 Update `docs/api.md` and rerun the final verification; record results in `verification.md`.

## 14. Maintainer's second review (PR #22)

- [x] 14.1 Forget a created zone's recorded attachments even when one matching active binding already exists; verify with a PostgreSQL test and an application test that creates a zone through DANS, attaches a key, removes the zone directly upstream, creates it again through DANS, and resyncs with no write.
- [x] 14.2 Hold the zone's TSIG lock, without the mode lock, around PowerDNS-compatible zone creation and deletion and the deletion retry, through the outcome, with `503` and nothing sent when the lock wait ends; verify with application tests for an attach during a creation and during a deletion, a PostgreSQL lock-scope test, and unit tests for the lock keys and the `503`.
- [x] 14.3 Make a key deletion lock every zone that records an attachment of the key and refuse with `409` when one appears before its locks are held; verify with a handler test for both cases and an application test where PowerDNS rejects a key deletion while a zone deletion waits.
- [x] 14.4 Update the spec delta, `docs/api.md`, and `verification.md`, and rerun the final verification.

## 15. Final review

- [x] 15.1 Make zone creation write its intent and outcome through the store holding the zone lock; verify with a proxy test that the unlocked mutation store records nothing and a PostgreSQL application test that creates and deletes a zone with a one-connection request pool.
- [x] 15.2 Accept the root zone (`=2E`) on the zone transfer-key routes and report its name as `.`; verify with `tsigkey` tests and a handler test that attaches, reads drift, resyncs, and detaches on the root zone.
- [x] 15.3 Read zone names literally and decode only zone IDs in the forget step and the zone locks; verify with a PostgreSQL test where creating `my=5fzone` keeps `my_zone`'s attachment and deleting `=2E` forgets the root zone's, and a lock-name unit test.
- [x] 15.4 Decode a zone-create body once, keeping the `409` rejection for a body that fails the decode; update the spec delta, `docs/api.md`, and `verification.md`, and rerun the final verification.

## Workflow follow-up

- Archive the change after the project's review requirements are satisfied.
- Confirm the gate setting name and the drift report layout listed under Open Questions in `design.md` before the API contract task is merged.
