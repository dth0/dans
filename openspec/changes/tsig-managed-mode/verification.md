# Verification

Verified on 2026-12-28, and again on 2026-12-29 after three rounds of code review fixes and the maintainer's review of [PR #22](https://github.com/ncode/dans/pull/22) (see [Review fixes](#review-fixes)), and on 2026-12-30 after the maintainer's second review and a final review, on macOS (Apple M4 Max) against the uncommitted working tree (on top of `main` at `0a78d82`, then on top of this branch's `803c8ec`). The Docker integration gate ran in the native-Linux Debian 13 (trixie) arm64 `ghbuilder` Lima VM (4 vCPUs, 8 GiB, Docker 26.1.5 with Compose 2.26.1), which mounts the same working tree and pulls the pinned images from their registries.

## Footprint

`scripts/release.sh build ci OUTPUT_DIR` built the release executables with the Dockerfile's flags. "Before" is a clean worktree of `main` at `0a78d82` built the same way on the same machine.

| Linux executable | Before (`0a78d82`) | After | Change | Budget |
| --- | --- | --- | --- | --- |
| amd64 | 24,645,756 | 25,219,196 | +573,440 | 26,214,400 |
| arm64 | 23,003,260 | 23,462,012 | +458,752 | 26,214,400 |

The fixes for the maintainer's first review took the amd64 executable to 25,178,236 bytes, 12,412 bytes over the previous 24 MiB (25,165,824-byte) ceiling, and the second review's fixes add 40,960 bytes (the arm64 executable is unchanged). This change raises the executable ceiling to 25 MiB (26,214,400 bytes) in `scripts/footprint.sh`, its tests, and the `performance-resource-baseline` delta. The 26 MiB root filesystem ceiling is unchanged, so the image allowance beyond the executable ceiling shrinks from 2 MiB to 1 MiB. The amd64 executable now has 995,204 bytes of headroom. The zone-lock store adapters forward only their interfaces' methods; an earlier draft embedded the database store, which made the linker keep wrappers for most of its methods and added 184,320 bytes.

The integration gate measured the arm64 OCI root filesystem at 23,378,661 bytes on both PostgreSQL legs, against the 27,262,976-byte budget. `scripts/oci-smoke.sh` was not run separately for linux/amd64.

Ready-idle VmRSS in the VM, the highest of five samples per instance, against the 65,536 KiB budget:

| Leg | dans-a | dans-b |
| --- | --- | --- |
| pg16 | 30,124 KiB | 32,076 KiB |
| pg18 | 32,108 KiB | 32,332 KiB |

## Review fixes

Three code reviews preceded the final run. The second one led to these changes:

- With the mode on, `PUT /zones/{zone_id}` that names `master_tsig_key_ids` is rejected like the other PowerDNS-compatible TSIG writes, because PowerDNS writes `TSIG-ALLOW-AXFR` from that field.
- `POST /tsig-keys/{tsig_key_id}/rotate` accepts an empty body and generates the secret.
- A connection failure during a managed TSIG write returns `504` (unknown outcome) instead of `502`, so a `502` always means the write was not applied. The console treats `502` and DANS-bodied `503` answers to managed changes as definite, and its delete dialog states which step's outcome is unknown.
- The console's zone transfer-key list ignores reads answered after a newer list and clears its success notice when the list is read again.
- The all-keys drift report reads every current zone, so it lists unmanaged values in zones without a recorded attachment.
- The zone TSIG key specs, the API and CLI documentation, and the audit action list (`dans.zone_transfer_key.record` and `.forget`) now match the behavior.
- Duplicated limits and helpers were consolidated, and the `# syntax=docker/dockerfile:1` line in the Dockerfile was restored.

After the reviews, the per-feature `tsig_managed_mode_allowed` setting was replaced by one shared `feature_mode_allowed` setting (`DANS_FEATURE_MODE_ALLOWED`, `--feature-mode-allowed`) that allows turning on any feature mode. The old names were never released and are removed without an alias: the old flag is an unknown flag, and the old key in a configuration file is an unknown property. Every check below was rerun after this rename.

The third review led to these changes:

- Attach and detach build their response from managed records read before the upstream write, so a failed database read after a successful write can no longer report a definite `503` for a change that was applied.
- When PowerDNS rejects a managed change and DANS cannot store the outcome that undoes its records, the response is `504` telling the operator to inspect drift, instead of a definite `502` over records that no longer match PowerDNS.
- A deletion or resync that stops after partial progress keeps the failing step's meaning: `409` for a conflict and `503` for a failed read or audit record, both with the progress body, besides `502` and `504`. The OpenAPI overlay, the CLI, and the console handle the new responses.
- The all-keys drift report includes the root zone (`.`) instead of failing on it.
- Reveal checks that the key is managed in the same transaction as its audit event, so an unmanaged or unknown key returns `404` without a `dans.tsig_key.reveal` event.
- The console's delete dialog says a key no longer exists after a `404`, and rotation reloads the key list.

The maintainer's first review of PR #22 led to these changes:

- Recorded attachments end with their zone. Deleting a zone through DANS (bound, unbound, or retried) forgets its attachments in the transaction that records the deletion, and creating a zone through DANS forgets attachments left under its name. Both take the zone's TSIG lock for the transaction and record `dans.zone_transfer_key.forget`. Before this, deleting and recreating a zone let a resync push the old zone's keys to the new one. A new application test reproduced that (three metadata `PUT`s from resync) and passes now. Zones deleted and recreated directly in PowerDNS remain a documented limitation.
- A managed change that gets the mode lock after the mode was turned off and on again since its snapshot returns `409` without writing, so a delete that scanned zones before the cycle can no longer detach a same-named key of the new epoch.
- A commit error other than a reported rollback is now `504` ("DANS could not confirm whether it stored this change; nothing was sent to PowerDNS…") instead of a definite `503`. The console shows the server's detail for this case.
- `TSIGKeyDeleteFailed` makes `detached` and `failed` optional, and the new `TSIGResyncFailed` makes `applied` and `failed` optional. Every `409`, `502`, `503`, and `504` of delete and both resyncs uses them, and a contract test validates 21 real handler responses against the embedded OpenAPI document.

The maintainer's second review led to these changes:

- Creating a zone through DANS forgets the attachments left under its name even when the zone's binding is still active. Before, a matching active binding returned before the cleanup, so a zone DANS created, that was then deleted directly in PowerDNS and created again through DANS, kept the old zone's attachments. The zone-lifetime application test and the store test now cover that sequence.
- PowerDNS-compatible zone creation and deletion, and the zone-binding deletion retry, hold the zone's TSIG lock from before the PowerDNS request until DANS records the outcome. A transfer-key change on the zone waits for them, so an attach can no longer land between the PowerDNS create and the binding that clears old attachments, or between a deletion and its record. A lock held past the database lock wait returns `503` ("a transfer-key change on this zone is in progress; retry later"). Application tests hold the PowerDNS create or delete, see the attach wait on that zone's lock in `pg_locks`, and then check that the attach stays recorded on the new zone with empty drift and a resync that writes nothing, or returns `404` for the deleted zone with nothing recorded.
- Key deletion also locks the zones where DANS records an attachment of the key, not only the zones where PowerDNS lists it, because a rejected deletion's undo restores those attachments. It checks both lists again under the locks and returns `409` if the key reached another zone meanwhile. An application test holds a key deletion that PowerDNS rejects on a zone whose upstream value was removed, sees the zone deletion wait, and finds nothing recorded or pushed afterwards. Because an attach that records first now has its zone locked by the delete, a delete racing an attach waits and detaches the key instead of returning `409`; the race tests were updated.
- Each new test fails with its fix disabled, and the 503 mapping and the lock sets are covered by handler and proxy tests.

A final review of the branch led to these changes:

- Zone creation writes its intent and outcome through the store that holds the zone lock, as deletion already did. Before, it took a second request connection while holding the first, so with a one-connection request pool (`database_max_connections=4` with the default reserves) every creation waited until the request timeout. A PostgreSQL application test creates and deletes a zone with a one-connection pool, and a proxy test checks that the unlocked mutation store records nothing.
- The root zone (`=2E`) takes managed transfer keys: attach, detach, zone drift, and zone resync accept it instead of returning `422`, report its name as `.`, and its attachments end with the zone like any other.
- Zone names are read literally and only zone IDs are decoded, in the forget step and the zone locks, so creating `my=5fzone.example.` no longer forgets or locks `my_zone.example.`.
- A zone-create body is decoded once; a body that fails the decode is still rejected with `409` when it sets `master_tsig_key_ids` in managed mode, with the collection as its audit target.
- Each new test fails with its fix disabled. The release executables are unchanged in size.

## Results

| Check | Result |
| --- | --- |
| `go test ./...` | pass |
| `go test -race ./...` | pass; after the third and maintainer reviews, rerun for `./internal/cli`, `./internal/httpserver`, and `./internal/database` after each maintainer review |
| `go vet ./...`, `go vet -tags=integration ./...` | pass |
| `go test -tags=integration ./internal/database ./internal/httpserver ./internal/cli` against PostgreSQL | pass, including the cross-instance TSIG serialization test and the secrets-out-of-logs-and-audit test |
| `make generate-check` | pass |
| `make frontend`, then `git status internal/webconsole/dist` | pass; the committed bundle matches a fresh build |
| `make frontend-test` (unit, typecheck, Playwright) | pass (19 unit tests; 59 browser tests, with the 2 live-stack specs skipped as in CI) |
| `make benchmark-check` | pass |
| `scripts/footprint_test.sh`, `scripts/release.sh build ci`, `scripts/release_test.sh` | pass with the 25 MiB executable ceiling |
| `make integration-contract` | pass |
| `make integration` (`scripts/integration.sh postgres:16.14` and `postgres:18.4`) | pass on both legs, including the managed TSIG gate and the ready-idle VmRSS gate; rerun after each round of review fixes, passing again |
| `openspec validate tsig-managed-mode --strict` | pass |

After the final review fixes, every check above was rerun except `make frontend-test`, which last ran after the maintainer's second review; neither round changed the web console. The footprint and VmRSS figures are from that final run. The zone-lock application tests also passed ten repeated runs.

Under load, `go test ./...` failed twice in timing-sensitive tests that this change does not touch (`TestRedisTLSHandshakeFailsOpenWithinTimeout` and `TestRateLimitAdmittedResponseKeepsUpstreamFidelity`). Both passed three reruns alone, and a later full `go test ./...` passed.

## Integration gate coverage

The TSIG section of `scripts/integration.sh` uses only public interfaces:

- With the mode off, a key created through the PowerDNS-compatible route succeeds and every DANS TSIG command reports `managed TSIG mode is disabled`.
- After `dans tsig mode enable --confirm`, both instances see the mode on, and PowerDNS-compatible key and `TSIG-ALLOW-AXFR` writes return `409` without reaching PowerDNS. The existing key lists as `unmanaged` and cannot be attached.
- A key created and attached through DANS signs an AXFR that `dig` (key file mode 0600) completes, and an unattached key's AXFR is refused.
- After rotation, the new secret works and the old one is refused.
- A direct `pdnsutil` removal of the zone's `TSIG-ALLOW-AXFR` appears as `missing_upstream` in zone and key drift. Zone resync restores it, drift is empty again, and the AXFR works again.
- Deleting the key detaches it from the zone. The key is gone, the zone lists no values, and its AXFR is refused. The escaped-ID key `tsig_gate` (`tsig=5Fgate.`) goes through the same flow.
- After `dans tsig mode disable --confirm`, the DANS routes report disabled again and the PowerDNS-compatible deletion works.
- The audit export contains the mode, rejection, key, rotate, reveal, attach, resync, detach, and delete actions. Neither the audit export nor the DANS logs contain any secret, including the pre-rotation one.

The gate also expects schema version 5 after the coordinated upgrade, and `integration/compose.yaml` sets `DANS_FEATURE_MODE_ALLOWED=true` on every DANS instance; the mode itself starts off.
