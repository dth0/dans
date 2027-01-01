## Purpose

Defines reproducible performance and resource measurements that keep DANS release artifacts and its steady-state control-plane runtime within explicit, evidence-backed budgets.

## Requirements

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

### Requirement: Ready-idle runtime resources are bounded
A disposable production DANS instance SHALL be measured with healthy pinned PostgreSQL and PowerDNS after readiness but before workload. Each of at least five DANS process samples MUST be at most 64 MiB VmRSS. Measurements MUST exclude PostgreSQL, PowerDNS, network-fault tools, and measurement-sidecar resources. Measurements SHALL record goroutine, OS thread and file descriptor counts for diagnostics without requiring a production introspection endpoint or destructive CI probe.

#### Scenario: Ready instance remains lightweight
- **WHEN** a production instance reaches readiness and at least five ready-idle samples are collected before workload
- **THEN** each DANS process sample uses no more than 64 MiB VmRSS and diagnostic concurrency counts are recorded separately

#### Scenario: Dependency resources are measured separately
- **WHEN** the runtime baseline is collected from the real-system stack
- **THEN** the reported DANS totals exclude every dependency and measurement process

#### Scenario: Idle resource budget is exceeded
- **WHEN** a measured ready-idle DANS process exceeds 64 MiB VmRSS
- **THEN** the baseline fails and the release cannot claim the verified lightweight footprint

### Requirement: Startup and readiness have repeated budgets
The canonical offline `version` command SHALL be measured after warmup for at least 50 executions and MUST have a median wall time no greater than 10 ms, a p95 wall time no greater than 15 ms, and a p95 maximum resident set no greater than 24 MiB on the pinned baseline runner. With PostgreSQL and PowerDNS already healthy, at least 15 fresh DANS starts MUST have p95 time-to-liveness and p95 time-to-readiness no greater than 500 ms.

#### Scenario: Offline startup is measured
- **WHEN** the release executable completes five warmups followed by 50 measured `version` invocations
- **THEN** the recorded median, p95, range, and maximum-RSS p95 satisfy the offline budgets

#### Scenario: Warm-dependency startup is measured
- **WHEN** PostgreSQL and PowerDNS are already healthy and 15 fresh DANS containers are started and polled without fixed sleeps
- **THEN** the recorded liveness and readiness p95 values are each no greater than 500 ms

### Requirement: Startup comparisons use a pinned runner
Startup and readiness budgets MUST be evaluated on a pinned runner using the same source, toolchain, inputs, and measurement harness. Shared-runner timing MUST NOT be used as a single-sample hard gate.

#### Scenario: Noisy timing sample changes
- **WHEN** timing is compared across source revisions
- **THEN** both revisions are measured on the same pinned runner with the same harness and repeated sample counts rather than compared as isolated CI observations

### Requirement: Benchmarks exercise real supported paths
The service SHALL benchmark token validation and digesting, DNS owner canonicalization, strict zone-patch decoding, authentication middleware, zone deletion and PostgreSQL-backed RRset batch authorization. It SHALL also measure complete authenticated reads and RRset writes, per-request database authentication and compatibility checks, durable intent and outcome recording, response forwarding and bounded concurrent requests.

#### Scenario: Portable benchmark smoke runs
- **WHEN** the normal benchmark check runs without external services
- **THEN** token, DNS, strict-JSON, middleware, deletion, forwarding, and portable complete-request cases compile, execute their declared paths, report allocations, and validate their results using only local fixtures and loopback HTTP where required

### Requirement: Benchmarks cover supported inputs and authorization variants
Batch-sensitive benchmarks MUST cover one item and the supported maximum of 100. Inputs MUST cover Unicode and escaped DNS owners, larger record arrays, late JSON rejection, small and large response bodies, successes and denials. Authorization cases MUST cover direct and group grants, exact and glob selectors, overlapping grants, nonmatching candidates and increasing grant populations.

#### Scenario: Authorization benchmark runs
- **WHEN** the integration benchmark is given a fresh supported PostgreSQL database
- **THEN** it measures the production authorization statement for one and 100 RRset tuples against seeded relational state
- **AND** selected variants exercise grant types, grant populations, overlapping matches, and partially and fully denied batches

### Requirement: Database benchmarks use persisted fixtures
Database benchmarks MUST use a real supported PostgreSQL instance with representative persisted identity, token, zone-binding, delegation, selector, and relevant audit state rather than a mock.

#### Scenario: Shared database checks are measured
- **WHEN** database dependency benchmarks run
- **THEN** credential lookup and runtime compatibility are measured against persisted state, including accepted and rejected credentials
- **AND** accepted credentials return the expected actor while rejected credentials produce the expected authentication failure

#### Scenario: Mutation persistence is measured
- **WHEN** audit or real-database write benchmarks run
- **THEN** measurements include durable intent and outcome commits or a committed authorization denial as appropriate
- **AND** the benchmark verifies the expected event counts and relationships

### Requirement: Benchmark timing excludes setup and verifies outcomes
Every benchmark MUST use fixed workload inputs prepared outside measurement, report allocations, exclude fixture setup and cleanup from reported timing and allocation measurements, and validate the result after measured work completes. Serial and concurrent benchmark runners are both permitted. Transient unexpected errors MUST fail a benchmark even when a later operation succeeds. Workload sizes MUST be independent of automatically selected iteration counts.

#### Scenario: A benchmark input becomes invalid
- **WHEN** a benchmark no longer produces the expected canonical value, decoded batch, authenticated response, authorization decision, forwarded response, or audit side effect
- **THEN** the benchmark fails instead of publishing misleading timing data

### Requirement: Benchmark evidence is statistically reproducible
The expanded baseline SHALL retain raw output from at least ten runs per benchmark, allocation reports and a statistical summary. Read-only and resettable portable samples MUST measure at least three seconds each. Durable appends MUST use a fixed operation count chosen by a recorded pilot, held constant across compared revisions. Each such sample MUST start from the same fixture state and record measured duration and final row counts.

#### Scenario: Baseline is captured
- **WHEN** an expanded performance baseline is accepted
- **THEN** repeated benchmark output and its statistical summary are retained with the reproduction command, environment, measurement boundary, and workload dimensions
- **AND** duration-based and fixed-work samples follow their respective repetition and fixture rules

### Requirement: Performance comparisons use equivalent conditions
Performance comparisons MUST use the same host, toolchain, build flags, input sizes, dependency versions, benchmark command, warmup policy, and connection and concurrency limits for both revisions. A statistically supported regression MUST be investigated and documented before replacing the accepted baseline. Historical evidence collected under different conditions MUST NOT be treated as a comparable before measurement.

#### Scenario: Optimization is proposed
- **WHEN** a code change claims lower latency, CPU use, or allocations
- **THEN** the claim is supported by same-host before-and-after repeated measurements rather than a single run
- **AND** correctness and relevant race checks pass independently of timing measurements

### Requirement: CI checks benchmark correctness and footprint
Absolute `ns/op` or allocation values from a shared runner MUST NOT become hard CI limits. CI SHALL instead run short portable and real-PostgreSQL benchmark correctness smokes and enforce the artifact and root-filesystem ceilings; repeated timing and allocation comparisons remain evidence-driven. The PostgreSQL smoke entry point MUST fail clearly when no disposable test database is configured, rather than report success with all integration benchmarks skipped.

#### Scenario: Shared CI timing varies
- **WHEN** a shared CI runner reports different absolute benchmark timings while correctness and deterministic footprint budgets still pass
- **THEN** CI does not reject the change solely because of that isolated timing value

#### Scenario: Integration smoke lacks its dependency
- **WHEN** the PostgreSQL benchmark smoke entry point runs without a configured disposable test database
- **THEN** it exits unsuccessfully with a configuration diagnostic that does not disclose credentials

### Requirement: Shared benchmark evidence protects private data
Raw operational evidence MUST remain private. Shared evidence MUST use synthetic identifiers and sanitized environment descriptions and reproduction commands, with redactions labeled and any published hashes computed from the published bytes. Credentials, private machine identifiers, connection strings, and diagnostic machine paths MUST NOT be included in shared artifacts.

#### Scenario: Evidence is shared
- **WHEN** benchmark evidence is prepared for a repository, report, or upload
- **THEN** only sanitized evidence is included, any redaction is labeled, and the private original is retained separately

### Requirement: Measurement remains outside the production API
The baseline SHALL record the source revision, UTC date, host and container platform, Go and generator versions, exact commands, sample counts, medians, p95 values, ranges, artifact hashes, and dependency image digests needed to reproduce it. Measurement tooling MUST operate through release artifacts, operating-system process data, public health endpoints, and disposable test infrastructure; it MUST NOT add a production metrics, profiling, test-control, or introspection endpoint.

#### Scenario: Baseline can be audited
- **WHEN** an operator reads the checked-in performance evidence
- **THEN** the environment, inputs, commands, raw samples, summaries, budgets, and artifact identities are available without relying on an unrecorded local state

#### Scenario: Production routes are inspected
- **WHEN** the production OpenAPI and HTTP route set are compared before and after adding the baseline
- **THEN** no metrics, profiling, benchmark, or test-only introspection route has been added

### Requirement: Measurement boundaries are explicit
Each benchmark result MUST identify whether it measures isolated Go work, real database operations, or a complete request. Complete-request benchmarks MUST execute production middleware and routing, including request limits, contract validation, authentication, compatibility checks, authorization, and log formatting as applicable. Stubbed dependencies and loopback upstreams MUST be identified so their measurements cannot be mistaken for deployed-system capacity.

#### Scenario: Portable complete request runs
- **WHEN** a complete request is benchmarked with controlled database dependencies
- **THEN** the production HTTP path executes, dependency stubs are identified, and expected response and forwarding behavior are verified

### Requirement: Complete-request and forwarding variants
Complete-request variants MUST include both controlled database dependencies and real PostgreSQL, with an authenticated read and allowed and denied RRset writes. Forwarding benchmarks MUST verify complete response bytes, status, credential/header filtering, and response-body closure, and SHALL include a warm-connection transport case. Byte-throughput results MUST state the payload size. Reported Go allocations MUST NOT be described as database-server memory usage.

#### Scenario: PostgreSQL complete request runs
- **WHEN** a complete request is benchmarked with PostgreSQL
- **THEN** authentication, compatibility, authorization, and applicable audit persistence use real database operations
- **AND** a denied write is verified not to reach the upstream

#### Scenario: Large response is relayed
- **WHEN** a forwarding benchmark uses a large success or error response
- **THEN** it verifies all expected bytes and headers, consumes and closes the response, and records connection reuse for the transport case

### Requirement: Stateful and concurrent benchmarks preserve workload integrity
State-mutating comparison samples MUST start from a fresh disposable fixture for each leaf benchmark sample, retain real commits, and verify initial and final state. Fixture cleanup MUST run outside measurement and MUST NOT affect any non-test schema. Rolling back all measured writes in an outer transaction MUST NOT substitute for measuring committed persistence. Duration-only runs of these cases SHALL serve as correctness smokes rather than accepted comparison evidence.

#### Scenario: Durable samples are repeated
- **WHEN** a state-mutating benchmark is repeated or compared across revisions
- **THEN** each sample begins with the same seed population, executes the same selected operation count, and validates the expected state delta independently of earlier samples

### Requirement: Concurrent workloads are bounded and comparable
Concurrent cases MUST use bounded shared database connections and independent request bodies and response state per worker. They SHALL cover reads, writes and a declared fixed mix. Comparisons MUST use identical settings and report worker count, effective mix, connection and request limits. Bounded cleanup MUST finish all workers and close owned resources before completion. Throughput MUST NOT be presented as per-request latency percentiles.

#### Scenario: Concurrent requests finish
- **WHEN** a concurrent benchmark finishes or a request encounters an error or timeout
- **THEN** every worker returns, owned resources are closed, and any unexpected operation failure makes the benchmark fail
- **AND** a short race-enabled execution checks the concurrent benchmark path separately from performance timing

#### Scenario: Mixed workloads are compared
- **WHEN** concurrent mixed-traffic results are compared
- **THEN** both revisions use the same declared sequence and concurrency limits, report actual read/write counts, and are accepted for comparison only when their effective workloads are comparable
