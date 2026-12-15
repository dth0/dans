# Verification

Verified on 2026-12-15 in a native-Linux Debian 13 (trixie) arm64 Lima VM: 4 vCPUs, 8 GiB, Docker 26.1.5 with Compose 2.26.1, Go 1.26.11, and Node 24.24.0. The checks ran on a fresh clone of the committed branch at `f87b2f2`. A second clone of `main` at `47eb6de` gives the "before" figures. The pinned images were pulled from their registries. CI run `49329139979` on ncode/dans#21 passed every job on the same commit.

## Footprint

`scripts/release.sh build ci` built the release executables with the Dockerfile's flags (`CGO_ENABLED=0 -trimpath -buildvcs=false -ldflags "-s -w -buildid= -X main.version=ci"`).

| Linux executable | Before (`47eb6de`) | After (`f87b2f2`) | Change | Budget |
| --- | --- | --- | --- | --- |
| amd64 | 23,580,798 | 24,211,582 | +630,784 | 25,165,824 |
| arm64 | 22,020,222 | 22,675,582 | +655,360 | 25,165,824 |

The amd64 executable now has 954,242 bytes (3.8%) of headroom under its budget.

`scripts/oci-smoke.sh` measured the OCI root filesystem:

| Image | Before (`47eb6de`) | After (`f87b2f2`) | Change | Budget |
| --- | --- | --- | --- | --- |
| linux/amd64 | 23,759,589 | 24,390,373 | +630,784 | 27,262,976 |
| linux/arm64 | 22,199,013 | 22,854,373 | +655,360 | 27,262,976 |

The integration gate measured the arm64 root filesystem at 22,854,373 bytes on both PostgreSQL legs.

Ready-idle VmRSS, as the median of five samples, against the 65,536 KiB budget. The CI figures come from the `dans-performance` artifacts of the last `main` run (`47374898843`) and of this change's run (`49329139979`):

| Leg | CI before (`47eb6de`) | CI after (`f87b2f2`) | Change | VM after |
| --- | --- | --- | --- | --- |
| pg16 | 26,380 KiB | 26,740 KiB | +360 KiB | 28,560 KiB |
| pg18 | 26,840 KiB | 27,248 KiB | +408 KiB | 26,336 KiB |

In the VM, the highest single sample across the gate's instances was 30,980 KiB.

## Results

| Check | Result |
| --- | --- |
| `go test ./...`, `go test -race ./...` | pass |
| `make generate-check` | pass |
| `make frontend`, then `git status` | pass; the committed `internal/webconsole/dist` matches a fresh build |
| `make frontend-test` (unit, typecheck, Playwright) | pass (16 unit tests; 40 browser tests, with the 2 live-stack specs skipped as in CI) |
| `make benchmark-check` | pass (49 benchmarks) |
| `scripts/footprint_test.sh`, `scripts/release.sh build ci` | pass |
| `scripts/oci-smoke.sh` for linux/amd64 and linux/arm64 | pass |
| `make integration` (`scripts/integration.sh postgres:16.14` and `postgres:18.4`) | pass on both legs, including the TSIG gate and the ready-idle VmRSS gate |
| `openspec validate add-managed-tsig-keys --strict` | pass |
| `git status` after all checks | clean |
