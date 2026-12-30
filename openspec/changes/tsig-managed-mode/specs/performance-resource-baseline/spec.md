## MODIFIED Requirements

### Requirement: Release artifact footprint is bounded
DANS SHALL build its canonical CGO-free, stripped Linux amd64 and arm64 release executables from the pinned toolchain, and each executable MUST be no larger than 25 MiB (26,214,400 bytes). A stopped container created from each final OCI image MUST report an unpacked `SizeRootFs` no larger than 26 MiB (27,262,976 bytes), allowing at most 1 MiB beyond the executable ceiling for certificates and image files. Release and continuous-integration verification MUST fail when either ceiling is exceeded.

#### Scenario: Release artifacts remain within budget
- **WHEN** the canonical release recipe builds both supported architectures and their OCI images
- **THEN** each executable and unpacked container root filesystem is measured in bytes and passes its respective 25 MiB and 26 MiB ceiling

#### Scenario: Executable footprint regresses
- **WHEN** either canonical release executable exceeds 26,214,400 bytes
- **THEN** release verification fails before the artifact can be accepted

#### Scenario: Image footprint regresses
- **WHEN** a stopped container from either canonical OCI image reports a `SizeRootFs` greater than 27,262,976 bytes
- **THEN** image verification fails before the image can be accepted
