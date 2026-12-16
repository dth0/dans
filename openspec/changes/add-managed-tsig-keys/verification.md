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

## Review fixes

The fixes for the review on ncode/dans#21 (tasks 9.1 to 9.6) were verified on 2026-12-15 in the same VM, with Go 1.26.11 and Node 24.24.0. The checks ran on a copy of the working tree on top of `1b5a4dd`, with every change staged.

CI run `49548977637` on `a70fb65` failed both integration legs at the first signed AXFR. GitHub's `ubuntu-latest` runner now has Ubuntu 26.04, whose AppArmor profile for `dig` reads `-k` key files only from non-hidden paths under `$HOME`, so `dig` could not read the key file in the gate's temporary directory and sent the transfer unsigned. Loading that profile in the VM reproduced the failure. The key file now lives in a private directory under `$HOME`; with that change the gate passes in the VM under the profile, and a CI run on the fork (`49566633598`) passed every Linux job.

Footprint, against `47eb6de` and the first verification at `f87b2f2`:

| Artifact | Before (`47eb6de`) | `f87b2f2` | Review fixes | Change from `f87b2f2` | Budget |
| --- | --- | --- | --- | --- | --- |
| amd64 executable | 23,580,798 | 24,211,582 | 24,305,790 | +94,208 | 25,165,824 |
| arm64 executable | 22,020,222 | 22,675,582 | 22,675,582 | 0 | 25,165,824 |
| linux/amd64 root filesystem | 23,759,589 | 24,390,373 | 24,484,581 | +94,208 | 27,262,976 |
| linux/arm64 root filesystem | 22,199,013 | 22,854,373 | 22,854,373 | 0 | 27,262,976 |

The amd64 executable now has 860,034 bytes (3.4%) of headroom under its budget. The integration gate measured the arm64 root filesystem at 22,854,373 bytes on both PostgreSQL legs.

Ready-idle VmRSS in the VM, as the median of five samples, against the 65,536 KiB budget: 29,124 KiB on pg16 and 28,948 KiB on pg18. The highest single sample across the gate's instances was 31,776 KiB.

| Check | Result |
| --- | --- |
| `go test ./...`, `go test -race ./...` | pass |
| `go test -race -tags=integration ./internal/database ./internal/httpserver` against PostgreSQL 16.14 and 18.4 | pass, including the advisory-lock and cross-instance TSIG tests |
| `make generate-check` | pass |
| `make frontend`, then `git status` | pass; the staged `internal/webconsole/dist` matches a fresh build |
| `make frontend-test` (unit, typecheck, Playwright) | pass (16 unit tests; 41 browser tests, with the 2 live-stack specs skipped as in CI) |
| `make benchmark-check` | pass (49 benchmarks) |
| `scripts/footprint_test.sh`, `scripts/release.sh build ci` | pass |
| `scripts/oci-smoke.sh` for linux/amd64 and linux/arm64 | pass |
| `make integration` (`scripts/integration.sh postgres:16.14` and `postgres:18.4`) | pass on both legs, including the signed AXFR checks through `dig -k` and the ready-idle VmRSS gate |
| `openspec validate add-managed-tsig-keys --strict` | pass |
| `git status` after all checks | clean |

## Second review fixes

The fixes for the second review on ncode/dans#21 (tasks 10.1 and 10.2) were verified on 2026-12-16 in the same VM, with Go 1.26.11 and Node 24.24.0. The checks ran on a copy of the working tree on top of `f175603`, with every change staged.

Footprint, against the first review fixes at `f175603`:

| Artifact | `f175603` | Second review fixes | Change | Budget |
| --- | --- | --- | --- | --- |
| amd64 executable | 24,305,790 | 24,313,982 | +8,192 | 25,165,824 |
| arm64 executable | 22,675,582 | 22,675,582 | 0 | 25,165,824 |
| linux/amd64 root filesystem | 24,484,581 | 24,492,773 | +8,192 | 27,262,976 |
| linux/arm64 root filesystem | 22,854,373 | 22,854,373 | 0 | 27,262,976 |

The amd64 executable now has 851,842 bytes (3.4%) of headroom under its budget. The integration gate measured the arm64 root filesystem at 22,854,373 bytes on both PostgreSQL legs.

Ready-idle VmRSS in the VM, as the median of five samples, against the 65,536 KiB budget: 29,716 KiB on pg16 and 29,412 KiB on pg18. The highest single sample across the gate's instances was 31,964 KiB.

| Check | Result |
| --- | --- |
| `go test ./...`, `go test -race ./...` | pass |
| `go test -race -tags=integration ./internal/database ./internal/httpserver` against PostgreSQL 16.14 and 18.4 | pass, including the cross-instance delete-versus-recreation test, which fails on PostgreSQL 16.14 when creation takes no key lock |
| `make generate-check` | pass |
| `make frontend`, then `git status` | pass; the staged `internal/webconsole/dist` matches a fresh build |
| `make frontend-test` (unit, typecheck, Playwright) | pass (16 unit tests; 41 browser tests, with the 2 live-stack specs skipped as in CI) |
| `make benchmark-check` | pass (49 benchmarks) |
| `scripts/footprint_test.sh`, `scripts/release.sh build ci` | pass |
| `scripts/oci-smoke.sh` for linux/amd64 and linux/arm64 | pass |
| `make integration` (`scripts/integration.sh postgres:16.14` and `postgres:18.4`) | pass on both legs, including the signed AXFR checks and the ready-idle VmRSS gate |
| `openspec validate add-managed-tsig-keys --strict` | pass |
| `git status` after all checks | clean |
