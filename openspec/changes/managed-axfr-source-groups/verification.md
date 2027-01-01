# Managed AXFR source groups verification

## Pinned integration gate: passed on 2027-01-01

The Linux arm64 `ghbuilder` VM ran `make integration-contract` and `make integration` against PowerDNS Authoritative 5.1.3 with `POSTGRES_IMAGE=postgres:16.14` and `POSTGRES_IMAGE=postgres:18.4`. Both runs passed after the final detach fix, including upgrade, paired rollback and restore, TSIG coexistence and the OCI root filesystem gate. No image pins or budgets changed.

After a direct PowerDNS removal, an unrelated attachment was rejected, the missing source stayed missing and the unmanaged network remained intact. Explicit zone resync then restored only the managed source. The highest ready-idle VmRSS across five samples for each instance was 34,304 and 32,400 KiB on PostgreSQL 16.14 and 32,392 and 34,408 KiB on PostgreSQL 18.4, below the 65,536 KiB limit.

## Final detach and upgrade checks

The integration-tagged database and HTTP server suites passed on PostgreSQL 16.14 and 18.4. The upgrade test confirmed that both versions reject deleting an attached group. With the PowerDNS HTTP fixture, detaching after a direct revocation or rejected attach cleared the saved link without an upstream write. A missing shared source still blocked detach. AXFR race tests passed on PostgreSQL 18.4.

`make generate-check` passed, and a clean console build matched the embedded files byte for byte.

## Review regressions

- PostgreSQL-backed AXFR, TSIG and zone-lifetime tests passed. The added cases cover both attachment directions on drift, vanished zones after a failed final detach, cursor errors, root-zone audit IDs and epoch cleanup counts.
- The uncached Go suite, race checks for the HTTP server, CLI, database and AXFR packages, `go vet ./...`, `make generate-check`, `make integration-contract` and `openspec validate --all --strict` passed.
- `make frontend-test` passed 20 unit tests and 80 browser tests. The two opt-in live cases were not rerun in this review pass. Browser regressions covered AXFR and TSIG confirmations after failed readback, failed resync refresh and usage pagination recovery. Chromium also exercised the rebuilt embedded console against a simulated lost switch response and failed read, with one write and no reopened confirmation.

## Isolated pilot, not a matrix result

Two Linux arm64 DANS release processes used PostgreSQL 16.11 and PowerDNS Authoritative 5.1.4 from available images on a private Docker network. The pilot used the release CLI and HTTP API, the new integration assertions and a separate restored instance. PowerDNS's `saxfr` client used a non-loopback address for unsigned and signed checks.

- Without a group, the server refused an unsigned transfer. With one group, both groups, and only the second group, complete transfers each returned two SOAs. The last detach restored refusal. A separately authorized TSIG transfer still succeeded.
- An existing `192.0.2.0/24` survived attachment and detachment of a matching group. A separate group stored literal `AUTO-NS`. Mode changes propagated between instances and compatible writes were refused only while enabled.
- A reviewed two-zone change reached both zones. A direct PowerDNS change produced missing-source drift. Explicit resync restored the source without dropping unrelated metadata. The audit export contained successful rollout and resync outcomes, not the test address.
- A recreated zone had neither the old groups nor their sources. After stopping the two DANS processes, a PostgreSQL dump and a quiesced PowerDNS SQLite snapshot were restored separately. Following `restore finalize`, the restored group retained its ID and managed contribution. Detaching it left only `192.0.2.0/24` on the restored DNS server. The original server kept both entries.

## Earlier regression and pilot resource checks

- `go test ./...` passed with package parallelism limited to two. An initial concurrent race build coincided with loopback timeouts in the Redis TLS and upstream tests. Those cases passed in isolation and the full non-race gate then passed. `go test -race ./...` passed.
- PostgreSQL integration tests for source management, zone lifetime and TSIG passed with the HTTP fixture. The docs-based TSIG test needed `docs/api.md` copied into its expected relative location in the disposable container.
- `make generate-check`, `make benchmark-check`, `make frontend`, `make frontend-test` (19 unit and 68 browser tests), `scripts/footprint_test.sh`, and strict OpenSpec validation passed.
- Chromium exercised the embedded production assets with fixture API responses, including operator and non-operator navigation, keyboard preview and resync, 375 px width and 200% zoom.
- `scripts/release.sh build ci` with Go 1.26.11 verified Linux amd64 at 25,743,486 bytes and arm64 at 23,920,766 bytes against the 26,214,400-byte limit. Five Linux pilot VmRSS samples per ready, idle process peaked at 38,336 and 39,644 KiB, below the 65,536 KiB limit in `scripts/footprint.sh`.
