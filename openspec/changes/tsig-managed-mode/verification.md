# Verification

Verified on 2026-12-28, and again on 2026-12-29 after three rounds of code review fixes (see [Review fixes](#review-fixes)), on macOS (Apple M4 Max) against the uncommitted working tree on top of `main` at `0a78d82`. The Docker integration gate ran in the native-Linux Debian 13 (trixie) arm64 `ghbuilder` Lima VM (4 vCPUs, 8 GiB, Docker 26.1.5 with Compose 2.26.1), which mounts the same working tree and pulls the pinned images from their registries.

## Footprint

`scripts/release.sh build ci OUTPUT_DIR` built the release executables with the Dockerfile's flags. "Before" is a clean worktree of `main` at `0a78d82` built the same way on the same machine.

| Linux executable | Before (`0a78d82`) | After | Change | Budget |
| --- | --- | --- | --- | --- |
| amd64 | 24,645,756 | 25,161,852 | +516,096 | 25,165,824 |
| arm64 | 23,003,260 | 23,462,012 | +458,752 | 25,165,824 |

The amd64 executable now has 3,972 bytes (0.016%) of headroom under its budget. Almost any change that adds code will exceed it, so the budget or the binary size needs attention before the next one.

The integration gate measured the arm64 OCI root filesystem at 23,378,661 bytes on both PostgreSQL legs, against the 27,262,976-byte budget. `scripts/oci-smoke.sh` was not run separately for linux/amd64.

Ready-idle VmRSS in the VM, the highest of five samples per instance, against the 65,536 KiB budget:

| Leg | dans-a | dans-b |
| --- | --- | --- |
| pg16 | 31,740 KiB | 32,112 KiB |
| pg18 | 32,024 KiB | 32,048 KiB |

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

## Results

| Check | Result |
| --- | --- |
| `go test ./...` | pass |
| `go test -race ./...` | pass; after the third review, rerun for `./internal/cli`, `./internal/httpserver`, and `./internal/database` |
| `go vet ./...`, `go vet -tags=integration ./...` | pass |
| `go test -tags=integration ./internal/database ./internal/httpserver ./internal/cli` against PostgreSQL | pass, including the cross-instance TSIG serialization test and the secrets-out-of-logs-and-audit test |
| `make generate-check` | pass |
| `make frontend`, then `git status internal/webconsole/dist` | pass; the committed bundle matches a fresh build |
| `make frontend-test` (unit, typecheck, Playwright) | pass (19 unit tests; 59 browser tests, with the 2 live-stack specs skipped as in CI) |
| `make benchmark-check` | pass |
| `scripts/footprint_test.sh`, `scripts/release.sh build ci` | pass |
| `make integration-contract` | pass |
| `make integration` (`scripts/integration.sh postgres:16.14` and `postgres:18.4`) | pass on both legs, including the managed TSIG gate and the ready-idle VmRSS gate; rerun after each round of review fixes, passing again |
| `openspec validate tsig-managed-mode --strict` | pass |

After the third round of review fixes, every check above was rerun except `make benchmark-check`; the footprint and VmRSS figures are from that final run.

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
