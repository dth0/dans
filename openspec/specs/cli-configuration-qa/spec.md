## Purpose

Defines the stable command, configuration, secret-handling, release, and real-system verification contracts used to operate and test DANS.

## Requirements

### Requirement: One executable covers supported workflows
DANS SHALL distribute one executable whose command surface covers serving the API, database migration and status, bootstrap and recovery, restore finalization, DANS resource management, audit export, health, version, shell completion, and common zone and RRset workflows. Help, version, and completion MUST run without configuration, credentials, network access, or other side effects.

#### Scenario: Offline informational command
- **WHEN** a caller requests help, version, or shell completion with no configuration file or credentials
- **THEN** the command succeeds without contacting DANS, PostgreSQL, or PowerDNS

#### Scenario: Maintenance command uses the release artifact
- **WHEN** an operator invokes migration, bootstrap, recovery, or restore finalization from the distributed executable
- **THEN** the selected maintenance workflow runs without requiring a separate administrative binary

### Requirement: Configuration file selection is explicit
Each invocation SHALL optionally read one JSON configuration file selected by `--config` or `DANS_CONFIG`, with `--config` taking precedence when both are present. DANS MUST NOT search implicit locations or load an alternate configuration format, and an explicitly named file that is missing, unreadable, malformed, or not JSON MUST cause a configuration failure.

#### Scenario: No file is named
- **WHEN** neither `--config` nor `DANS_CONFIG` is set
- **THEN** the command resolves configuration from built-in defaults, documented environment variables, and flags without searching the filesystem

#### Scenario: Flag selects the file
- **WHEN** `DANS_CONFIG` names one file and `--config` names another
- **THEN** only the file named by `--config` is loaded

#### Scenario: Named file cannot be loaded
- **WHEN** the selected file is absent, unreadable, malformed, or uses a non-JSON format
- **THEN** the command performs no requested operation and exits with code 2

### Requirement: Configuration precedence is deterministic
For every non-secret setting, DANS SHALL resolve values in ascending precedence from built-in defaults, the selected JSON file, a documented explicitly bound `DANS_*` environment variable, and a command flag. Only documented environment names MUST affect configuration, and an empty environment value SHALL be treated as unset.

#### Scenario: Every source defines one setting
- **WHEN** a setting has a built-in default and is also present in the file, its bound environment variable, and a flag
- **THEN** the flag value is used

#### Scenario: Environment overrides the file
- **WHEN** a setting is present in the selected file and its bound environment variable but not a flag
- **THEN** the environment value is used

#### Scenario: Unknown environment name is present
- **WHEN** the process environment contains an undocumented `DANS_*` name
- **THEN** that name does not create or change a configuration setting

### Requirement: Configuration is strict, command-scoped, and immutable
DANS SHALL reject unknown JSON properties and values of the wrong type, then MUST validate the required settings for only the selected command. A long-running command SHALL freeze its resolved configuration at startup and MUST NOT apply later file or environment changes until it is restarted.

#### Scenario: Unknown configuration property
- **WHEN** the selected JSON file contains an unknown property
- **THEN** the command performs no requested operation and exits with code 2

#### Scenario: Online command has only client settings
- **WHEN** an online management command has valid client configuration but no server, database, or PowerDNS settings
- **THEN** it can run without reporting unrelated missing settings

#### Scenario: Configuration changes after startup
- **WHEN** an operator changes the selected file or process environment after `serve` has completed startup
- **THEN** the running server retains its original resolved settings until restart

### Requirement: Secrets use only approved sources
DANS SHALL accept secrets only via a dedicated environment variable or mutually exclusive `*_file`, never literal flags or JSON values. For the PowerDNS key, DANS SHALL also accept one explicitly named rendered fragment with exactly one plaintext `api-key` assignment and MUST NOT search general PowerDNS config paths. DANS MUST read each secret file once, support mounts and symlinks, strip one final LF or CRLF, reject empty or malformed secrets and redact them from output and logs.

#### Scenario: Environment secret is supplied
- **WHEN** a required secret has a non-empty value in its dedicated environment variable and no competing file source
- **THEN** the command uses that value without printing it

#### Scenario: File secret is supplied
- **WHEN** a required secret is in a configured regular or symlinked secret file ending in one newline
- **THEN** the command removes that terminal newline and uses the remaining non-empty value

#### Scenario: Secret sources conflict
- **WHEN** both the dedicated environment value and `*_file` source are configured for the same secret
- **THEN** the command performs no requested operation and exits with code 2

#### Scenario: Literal secret is attempted
- **WHEN** a caller places a secret value in a JSON property or literal command flag
- **THEN** configuration is rejected or the unsupported flag is rejected with exit code 2

#### Scenario: Rendered PowerDNS fragment is ambiguous
- **WHEN** the explicitly named rendered fragment has zero or multiple plaintext `api-key` assignments or otherwise cannot yield one key
- **THEN** DANS rejects the source as a configuration failure

### Requirement: CLI output is deterministic and stream-safe
Supported commands SHALL offer deterministic `text` and `json` output, with JSON as the stable automation contract. Successful data MUST be written only to stdout, diagnostics and failures MUST be written only to stderr, and audit streaming export SHALL use one complete JSON object per NDJSON line. A runtime or API failure MUST NOT append command usage to the diagnostic.

#### Scenario: JSON success
- **WHEN** a command succeeds with JSON output selected
- **THEN** stdout contains the documented deterministic JSON result and stderr is empty

#### Scenario: Runtime failure
- **WHEN** a syntactically valid command fails because of a runtime or API error
- **THEN** stderr contains one diagnostic, stdout contains no success payload, and command usage is not appended

#### Scenario: Audit export streams records
- **WHEN** an operator exports more than one audit record as NDJSON
- **THEN** stdout contains one complete JSON audit object per line without surrounding array syntax

### Requirement: Exit statuses have stable meanings
The CLI SHALL exit with code 0 for success, 1 for runtime or API failure, 2 for invocation or configuration failure, and 130 when interrupted. Commands MUST NOT prompt interactively, and an operation requiring explicit destructive confirmation SHALL make no change when that confirmation is absent.

#### Scenario: Successful command
- **WHEN** a command completes its requested operation successfully
- **THEN** it exits with code 0

#### Scenario: API failure
- **WHEN** a valid online command receives an API or transport failure
- **THEN** it exits with code 1

#### Scenario: Invocation failure
- **WHEN** arguments or configuration are invalid
- **THEN** the command exits with code 2

#### Scenario: Interrupted command
- **WHEN** the caller interrupts a running command
- **THEN** it stops through cancellation and exits with code 130

#### Scenario: Destructive confirmation is absent
- **WHEN** a destructive offline command is invoked without its required explicit confirmation
- **THEN** it exits with code 2 without changing durable state and without prompting

### Requirement: Online commands dogfood the public API
Every online CLI workflow SHALL communicate only through DANS's documented public API and MUST NOT access server handlers, PostgreSQL, or the PowerDNS listener directly. The CLI SHALL cover every DANS management workflow and common zone and RRset operations, while the full PowerDNS compatibility surface remains available through HTTP and the published client rather than a handwritten clone or generic raw-request command.

#### Scenario: Online management from a separate host
- **WHEN** a caller runs a configured online management command on a host with access only to the public DANS endpoint
- **THEN** the workflow succeeds without database or direct PowerDNS connectivity

#### Scenario: Unsupported rare PowerDNS operation
- **WHEN** a caller needs a compatibility operation without a dedicated CLI command
- **THEN** the operation remains available through the documented HTTP API and published client, and no raw-request escape command is required

### Requirement: Every change passes real-system integration QA
Every change MUST pass a required Linux integration gate that builds the release executable and starts fresh real PostgreSQL, two same-version DANS instances, and PowerDNS 5.1.3 services. The gate SHALL exercise the current minor releases of the oldest and newest supported PostgreSQL majors, run migration and bootstrap through the compiled CLI, drive management and DNS workflows only through public interfaces, and verify results with actual DNS queries and upstream state.

#### Scenario: Public behavior passes on the support matrix
- **WHEN** a proposed change passes all required workflows against current-minor PostgreSQL 16 and 18 with two DANS instances and PowerDNS 5.1.3
- **THEN** the real-system integration gate succeeds

### Requirement: Required integration workflows
The real-system integration gate MUST cover direct and group grants, forward and PTR RRsets, apex and literal-wildcard protection, whole-batch denial, cross-instance revocation, sensitive-route denial, audit outcomes, dependency outages, schema mismatch, and ambiguous upstream results.

#### Scenario: Cross-instance security regresses
- **WHEN** a revocation committed through one instance is not enforced by the other instance in the integration environment
- **THEN** the required gate fails and the change cannot be accepted

#### Scenario: Dependency outage behavior regresses
- **WHEN** an injected PostgreSQL or PowerDNS outage causes authorization bypass, mutation replay, or an incorrect readiness signal
- **THEN** the required gate fails and the change cannot be accepted

### Requirement: CI rehearses restore finalization against a real database copy
For each supported PostgreSQL major, the required integration gate SHALL back up a populated disposable installation after pausing management writes and restore its DANS database and authoritative PowerDNS state into isolated copies. DANS MUST NOT serve the copies until the offline finalization command succeeds and CI checks restored PowerDNS zones, metadata, and representative forward and PTR answers against the fixture. Restored DANS MUST use only restored PowerDNS.

#### Scenario: Restore and finalize a populated installation
- **WHEN** the gate restores paired backups containing an operator, another active token, authorization and audit history, and authoritative zones with records and metadata, then finalizes the DANS copy offline for the existing operator
- **THEN** the restored installation becomes ready with the same operator identity and preserved data, the replacement credential can use the public API, and the restored authoritative server answers the expected forward and PTR queries

### Requirement: CI verifies restored data and access
For each supported PostgreSQL major, the restore gate SHALL verify that existing identity, authorization, and audit data survive; every pre-restore credential captured by the rehearsal is rejected afterward; one replacement credential authenticates as the same enabled operator; and the finalized installation becomes ready for public API access. CI-visible output and artifacts MUST NOT contain backup bytes, credential values, or raw restore diagnostics.

#### Scenario: Restored credentials are invalidated
- **WHEN** the finalized installation receives any pre-restore credential captured by the rehearsal
- **THEN** it rejects that credential and does not restore its authority

#### Scenario: Restored management uses only restored DNS state
- **WHEN** an authorized write is made through the finalized restored DANS service
- **THEN** the restored authoritative server reflects the write and the original authoritative server does not

#### Scenario: Authoritative restore is missing or mismatched
- **WHEN** a required restored zone, record, or metadata item does not match the pre-backup fixture
- **THEN** the gate fails without starting a DANS instance against that restored copy or publishing confidential diagnostics

#### Scenario: Finalization does not complete
- **WHEN** offline finalization fails during the rehearsal
- **THEN** the gate fails without starting a DANS instance against that restored copy or publishing confidential diagnostics

### Requirement: Fault controls remain outside production
Integration QA SHALL inject outages and ambiguous results only through test-environment process, container, or network controls. Production artifacts MUST NOT expose seed, reset, introspection, or fault-injection endpoints used solely by tests.

#### Scenario: Integration fault is injected
- **WHEN** the required gate simulates a dependency outage or ambiguous upstream result
- **THEN** the fault is produced outside the production API surface

#### Scenario: Production routes are enumerated
- **WHEN** the production OpenAPI contract and executable are inspected
- **THEN** they contain no test-only seed, reset, introspection, or fault route

### Requirement: Release artifacts support the documented deployment targets
Each release SHALL publish checksummed Linux amd64 and arm64 executables and a non-root OCI image containing the same command surface for serving and maintenance. DANS MUST provide minimal Docker-compatible and Kubernetes deployment examples that keep PostgreSQL and PowerDNS as external dependencies rather than bundling them.

#### Scenario: OCI image runs without root
- **WHEN** an operator starts the published OCI image with its default runtime identity
- **THEN** the DANS command surface runs as a non-root user

#### Scenario: Maintenance runs from the image
- **WHEN** an operator invokes a migration or recovery subcommand from the published image
- **THEN** the same image executes that workflow without a second artifact

#### Scenario: Published binary integrity is checked
- **WHEN** an operator verifies a Linux amd64 or arm64 executable against the release checksum
- **THEN** the checksum identifies the published artifact exactly

### Requirement: Development smoke offers explicit host access verification
The development workflow SHALL provide `make smoke-host` on macOS and Linux to verify published loopback HTTP and authoritative DNS access using a unique smoke fixture. The command SHALL include the existing delegated-write, denial, and audit checks, preserve their retained-fixture behavior, and report failure if any required check fails. Ordinary startup and `make smoke` MUST retain their Docker Compose v2 and Make prerequisite contract.

#### Scenario: Host tools are installed
- **WHEN** the stack is running and the caller runs `make smoke-host` with the required host tools
- **THEN** the command exercises one unique smoke fixture and reports success only after internal authorization/audit checks and all host probes succeed

#### Scenario: Host tools are unavailable
- **WHEN** a host verification prerequisite is missing
- **THEN** the command fails with a specific prerequisite diagnostic before creating a smoke fixture, while the ordinary Docker-only smoke workflow remains available

### Requirement: Host smoke verifies published HTTP and both DNS transports
Host smoke SHALL verify the expected readiness response and console shell through the published loopback HTTP port and the fixture's exact authoritative DNS answer through the published DNS port over both UDP and TCP. Requests MUST originate from the developer or CI host, honor the existing HTTP/DNS port overrides, bypass HTTP proxies for loopback probes, and use bounded request times. DNS UDP checks MUST NOT fall back to TCP.

#### Scenario: Default ports are reachable
- **WHEN** HTTP and both DNS transports are published on their documented default ports
- **THEN** host smoke verifies HTTP readiness and console delivery plus a successful authoritative DNS response containing the fixture's owner, type, and value over each transport

#### Scenario: Ports are overridden
- **WHEN** the caller uses the existing HTTP and DNS port overrides consistently for startup and smoke
- **THEN** all host probes use the overridden ports and do not probe the defaults

#### Scenario: A published path fails while internal services remain healthy
- **WHEN** the HTTP, UDP DNS, or TCP DNS host publication is independently unavailable while internal smoke still works
- **THEN** host smoke fails within its bounded probe time and identifies the failing protocol and effective port

#### Scenario: An endpoint returns the wrong content
- **WHEN** HTTP returns a generic page instead of the expected readiness/console content or DNS returns a wrong owner, type, value, non-authoritative response, or error status
- **THEN** host smoke fails even if the underlying connection succeeded

#### Scenario: Loopback requests would otherwise use a proxy
- **WHEN** the host has HTTP proxy environment settings
- **THEN** the HTTP probes still contact the published loopback listener directly

### Requirement: Host verification preserves the local exposure boundary
Host verification MUST NOT require publishing the database or upstream management API, broadening listener bindings, reading operator credentials for public HTTP probes, or adding production test endpoints. Diagnostics SHALL identify failed checks without printing credentials or authentication headers.

#### Scenario: A host access check fails
- **WHEN** host smoke reports a failed HTTP or DNS probe
- **THEN** its diagnostic contains only the relevant check and nonsecret result, and the command does not alter network exposure to repair the failure

### Requirement: CI verifies the development quickstart lifecycle
For pull requests and pushes, CI SHALL run the development documentation contract and the root development-stack workflow on Linux with failure propagation and an explicit execution timeout. The check SHALL exercise the documented Make commands against a fresh disposable installation in addition to the existing real-system integration gate.

#### Scenario: First startup and smoke succeed
- **WHEN** the check starts from a fresh checkout without local development state
- **THEN** startup produces a ready installation and usable local operator access, and both delegated-write smoke and host HTTP/DNS verification succeed

#### Scenario: Repeated startup preserves a working installation
- **WHEN** startup is repeated on the same healthy installation
- **THEN** the check verifies unchanged operator credentials and identity, preserved fixture data, and successful readiness without duplicate initialization

#### Scenario: Stop and start preserve both data stores
- **WHEN** the check stops the stack and starts it again
- **THEN** the original database fixture, audit history, authoritative DNS record, and local credential remain usable

### Requirement: CI verifies development credential recovery and reset boundaries
The development lifecycle check SHALL verify missing and rejected credential recovery, explicit reset confirmation, removal of the entire disposable installation on confirmed reset, and successful initialization afterward.

#### Scenario: Missing credential is recovered without resetting data
- **WHEN** the check removes its own local operator token file and starts the initialized stack
- **THEN** a usable replacement is installed while the existing operator identity and fixture data are preserved

#### Scenario: Revoked credential is replaced without reactivation
- **WHEN** the check revokes its local operator token and repeats startup
- **THEN** a new credential works, the revoked credential remains rejected, and existing fixtures persist

#### Scenario: Reset without confirmation changes nothing
- **WHEN** the check requests reset without confirmation
- **THEN** reset fails and leaves project metadata, credential bytes, volumes, and fixtures unchanged

#### Scenario: Confirmed reset is complete
- **WHEN** the check confirms reset of its disposable installation
- **THEN** its containers, data volumes, credential, and project metadata are removed, and the next startup creates a usable new installation without the old database or DNS fixtures

### Requirement: Development lifecycle verification is isolated and produces sanitized evidence
The lifecycle check SHALL refuse pre-existing local development state, operate only on resources owned by its disposable run, and attempt scoped cleanup on success and failure without hiding a failing result. Published output and artifacts MUST exclude credential values, secret files, raw startup output, private machine paths, and unrelated operational identifiers.

#### Scenario: A checkout already has development state
- **WHEN** the check is invoked in a checkout containing an existing local project identity or credential
- **THEN** it fails before mutating that installation and identifies the need for a disposable checkout

#### Scenario: Verification fails after startup
- **WHEN** a lifecycle assertion fails after test resources have been created
- **THEN** the check remains failed, attempts to remove only its owned resources, and emits a sanitized phase/result diagnostic

#### Scenario: Startup emits a sign-in secret
- **WHEN** the lifecycle check captures startup output containing the generated operator token
- **THEN** the token and raw output are withheld from CI logs and uploaded artifacts on both success and failure

### Requirement: Successful development startup verifies operator access
Development startup SHALL report success only after the service is ready and its chosen local credential authenticates as the expected enabled development operator through the public self-identity API. A valid cached credential SHALL be reused without issuing a replacement and SHALL retain restrictive file permissions.

#### Scenario: Cached token is valid for the expected operator
- **WHEN** startup finds a valid local credential for the expected enabled operator
- **THEN** it verifies that identity and operator role, preserves the credential bytes, enforces mode 0600, and completes without issuing another token

#### Scenario: Cached token authenticates as an unexpected identity
- **WHEN** the credential authenticates successfully as a different identity or without the operator role
- **THEN** startup fails with a nonsecret diagnostic and does not promote the identity or replace the credential with privileged access

#### Scenario: Old local credentials remain beside a new empty database
- **WHEN** startup encounters an empty migrated database while an old local token file still exists
- **THEN** it initializes the installation through bootstrap before requiring readiness and replaces the old file only after validating the new operator credential

### Requirement: Automatic development recovery is bounded and preserves authority
For an initialized ready development installation, startup SHALL attempt recovery of a missing/empty local credential or a well-formed credential rejected with HTTP 401 using the existing offline recovery command for the expected development operator. It MUST NOT create, enable, or promote identities during recovery, reactivate revoked tokens, reset data, or finalize a restore. Each invocation SHALL make at most one bootstrap attempt and one recovery attempt.

#### Scenario: Local token file is absent
- **WHEN** an initialized ready installation has no usable token file
- **THEN** startup obtains and validates one replacement for the existing enabled development operator while preserving database and DNS data

#### Scenario: Token is revoked, expired, or unknown
- **WHEN** an initialized ready installation rejects a well-formed cached token with HTTP 401 and the expected development operator remains enabled
- **THEN** startup obtains and validates a replacement, preserves existing data and identity, and leaves the old token rejected

#### Scenario: Expected operator is disabled, demoted, or absent
- **WHEN** offline recovery cannot issue a credential for an existing enabled development operator
- **THEN** startup fails without modifying identity authority or deleting the cached token and does not retry issuance indefinitely

#### Scenario: Dependency or configuration failure occurs
- **WHEN** validation fails because of a malformed cached token in an initialized installation, transport error, server error, unexpected HTTP status, or malformed success response
- **THEN** startup fails without invoking credential recovery or replacing the cached file

#### Scenario: Installation requires restore finalization
- **WHEN** readiness fails because the installation requires an explicit restore workflow
- **THEN** startup reports failure and does not finalize the restore, reset the stack, or treat the readiness failure as token rejection

### Requirement: Development credential replacement is validated and atomic
Startup SHALL validate a newly issued credential before atomically installing it in the local token file. Temporary credential files MUST have mode 0600 in a mode-0700 directory, and unsuccessful validation or replacement MUST preserve any pre-existing token file. Credential-validation diagnostics MUST NOT expose secrets; the existing local console sign-in presentation SHALL occur only after complete startup success.

#### Scenario: Replacement succeeds
- **WHEN** a bootstrap or recovery candidate authenticates as the expected enabled operator and the local file can be replaced
- **THEN** the token file is replaced atomically with mode 0600 and startup reports success

#### Scenario: Candidate validation or file publication fails
- **WHEN** the replacement cannot be validated or installed
- **THEN** startup fails, preserves any prior token file, removes its own temporary credential files where cleanup can run, and does not print the candidate secret

#### Scenario: Issuance is interrupted
- **WHEN** execution stops after database issuance but before local replacement
- **THEN** the previous local file remains intact and the next invocation remains subject to the same bounded recovery rules without revoking unrelated credentials

### Requirement: Integration CI failure evidence is privacy-safe
The real-system integration gate SHALL retain its nonzero result on failure and publish only an allowlisted summary of the matrix leg, execution phase, and outcome. Its CI-visible output and uploaded failure artifact MUST NOT contain raw container logs, process listings, response bodies, credentials, private paths, or unrelated operational identifiers. Raw diagnostics MAY remain in runner-local temporary storage but MUST NOT be uploaded.

#### Scenario: Failure after services start
- **WHEN** an integration assertion fails after test services have started
- **THEN** the job fails and its published summary identifies the matrix leg and last known phase without copying raw diagnostics

#### Scenario: Raw diagnostics contain confidential values
- **WHEN** captured diagnostics include a synthetic credential, machine path, or operational identifier
- **THEN** none of those values appears in the integration gate's CI-visible output or uploaded failure artifact

#### Scenario: Failure before a phase is recorded
- **WHEN** the integration command exits before a phase marker is available
- **THEN** the job still fails and publishes a fixed, nonsecret unknown-phase summary

#### Scenario: Successful integration
- **WHEN** the integration gate succeeds
- **THEN** no failure-diagnostics artifact is uploaded and the existing performance measurements remain available

### Requirement: Development shell CI failures remain diagnosable and bounded
The macOS development-shell contract SHALL emit only fixed, nonsecret phase markers as it advances. Its launcher-supervisor scenario SHALL fail within a test-local bound if the watchdog does not release its readers. Published diagnostics MUST NOT include raw process output, credentials, private paths, or unrelated operational identifiers.

#### Scenario: Watchdog cancellation does not depend on process lookup
- **WHEN** a foreground operation has exited and its streams have drained while process lookup is unavailable or delayed
- **THEN** the supervisor cancels its watchdog within the regression check's local bound without requiring a timer PID or process identity lookup
- **AND** a launcher that leaves its streams open still fails closed after the watchdog deadline

#### Scenario: Independent macOS shell checks
- **WHEN** required CI runs the mocked stack behavior and host-probe checks
- **THEN** they run in separate jobs without waiting for the unit gate or each other
- **AND** each job has a twelve-minute limit, each complete shell suite has a ten-minute step limit, and the focused cancellation regression has a one-minute step limit

### Requirement: CI rehearses coordinated upgrades and paired rollback
For each supported PostgreSQL integration major, the required CI gate SHALL populate a pinned older revision on its original schema, quiesce all source instances and back up the database and authoritative state as a pair. CI MUST run the target binary's forward migration, apply runtime grants, verify preserved identities, groups, delegations, audit history, credentials and representative DNS data, then test allowed and denied operations on the target version.

#### Scenario: A populated installation upgrades successfully
- **WHEN** all older instances are stopped and the target binary migrates the database with DDL credentials before target runtime grants are applied
- **THEN** both target instances become ready with preserved policy, credential and audit data, representative DNS answers remain correct, and delegated authorization works across instances

#### Scenario: Incompatible binaries fail closed
- **WHEN** the target binary starts before migration or the older binary starts against the migrated schema
- **THEN** neither incompatible instance becomes ready or admits authenticated management requests

### Requirement: CI verifies rollback and confines upgrade rehearsal data
For each supported PostgreSQL integration major, the required CI gate MUST restore the pre-upgrade pair into isolated stores, finalize with the matching older binary, and verify recovered operator access, invalidation of captured old credentials, preserved policy and DNS, and an authorized write affecting only restored DNS. Backups and raw diagnostics MUST remain private and cleanup MUST be restricted to the disposable run.

#### Scenario: Rollback restores the matching version and backup pair
- **WHEN** the pre-upgrade database and authoritative state are restored, checked, and finalized offline with the matching older binary
- **THEN** the older service becomes ready with preserved identity and policy data, captured pre-restore credentials are rejected, and an authorized test write affects only restored DNS

#### Scenario: Upgrade or rollback verification fails
- **WHEN** any required migration, preservation, compatibility, or restored-state assertion fails
- **THEN** the integration gate fails, publishes only a fixed privacy-safe phase summary, and attempts scoped cleanup without admitting an unverified restored service

### Requirement: CI exercises the documented TLS deployment
Required CI SHALL run the documented Compose deployment with real disposable dependencies, the production binary, file-based secrets and TLS ingress. CI MUST verify certificates without bypasses, readiness, console delivery, default secure cookie authentication, an authorized DNS mutation, rejection of cross-origin writes without side effects, and logout invalidating the session but not the original API token.

#### Scenario: A client uses the supported deployment path
- **WHEN** a client trusts the fixture certificate and connects through TLS ingress
- **THEN** readiness and the embedded console are available, sign-in issues a host-scoped Secure HttpOnly SameSite=Strict cookie, and an authenticated DNS change is observable through authoritative DNS

#### Scenario: A forged write or revoked browser credential is used
- **WHEN** an authenticated cookie accompanies a cross-origin write, or a logged-out cookie is replayed
- **THEN** the request is rejected without changing managed state, and logout leaves the original API token usable

### Requirement: TLS deployment tests isolate private services and evidence
Only ingress and authoritative DNS test sockets MAY be published; DANS, PostgreSQL, and the PowerDNS management API MUST remain private. Raw output and credentials MUST remain private, and cleanup MUST affect only the disposable run.

#### Scenario: A private management listener is exposed
- **WHEN** the deployment publishes a private listener or lets the ingress reach the upstream management API directly
- **THEN** the gate fails rather than treating successful TLS requests as sufficient deployment verification

#### Scenario: Runtime verification fails
- **WHEN** a required deployment assertion fails
- **THEN** CI receives only a fixed safe phase summary, raw evidence stays private, and run-owned resources are cleaned up

### Requirement: Rate-limit settings are serve-scoped
`serve` SHALL accept `rate_limit_enabled` (default `false`), `rate_limit_redis_timeout` (default `25ms`, from `1ms` to `1s`), and an optional `rate_limit_policy_file`, each with a documented flag and `DANS_*` variable. The Redis connection URL SHALL be a secret from `DANS_REDIS_URL` or `redis_url_file`, required only when rate limiting is enabled.

#### Scenario: Enabled without a backend URL
- **WHEN** `serve` runs with rate limiting enabled and no Redis URL secret
- **THEN** it performs no requested operation and exits with code 2

#### Scenario: Disabled with backend settings present
- **WHEN** `serve` runs with rate limiting disabled and a Redis URL or policy file configured
- **THEN** startup does not read the policy file or connect to Redis

#### Scenario: URL supplied as a literal value
- **WHEN** a Redis URL appears as a JSON configuration value or command flag
- **THEN** the command rejects it as an unapproved secret source and exits with code 2

#### Scenario: Timeout out of range
- **WHEN** `rate_limit_redis_timeout` is below `1ms` or above `1s`
- **THEN** `serve` exits with code 2

### Requirement: Rate-limit policy documents are strict
A rate-limit policy file SHALL be one strict JSON document read once at startup, with global `defaults` and an `identities` map keyed by lowercase UUIDv4 identity resource IDs. DANS MUST reject unknown properties, unknown operation IDs or change kinds, capacities that are not integers of at least 1, refill rates that are not positive, and costs that are not non-negative integers, exiting with code 2.

#### Scenario: Valid policy
- **WHEN** the policy file sets global change capacity and one identity's `createZone` bucket using known fields and positive values
- **THEN** `serve` starts and applies those values by the rate-limit precedence rules

#### Scenario: Invalid policy value
- **WHEN** the policy file sets a capacity of 0, a negative refill rate, an unknown operation ID, or an identity key that is not a lowercase UUIDv4
- **THEN** `serve` performs no requested operation and exits with code 2

#### Scenario: Zone patch uses change-kind costs
- **WHEN** the policy file assigns a flat operation change cost to `patchZone`
- **THEN** `serve` rejects the policy because zone patch cost is defined only by change-kind costs

#### Scenario: Capacity smaller than a possible request
- **WHEN** a resolved change capacity is lower than the largest possible single-request change cost
- **THEN** `serve` starts and logs one warning naming the affected defaults or identity resource ID

### Requirement: The CLI reports throttling without retrying
When the API returns a rate-limit `429` or `413`, the CLI SHALL exit with code 1 and write a stderr diagnostic that names the short buckets and, for `429`, the `Retry-After` seconds. The CLI MUST NOT automatically retry the request.

#### Scenario: Throttled command
- **WHEN** a CLI command receives a `429` with `Retry-After: 3` and bucket `changes`
- **THEN** the CLI writes a diagnostic naming `changes` and 3 seconds to stderr, sends no retry, and exits with code 1

### Requirement: Integration QA verifies shared throttling and fail-open behavior
The required integration gate SHALL run two same-version DANS instances with rate limiting enabled against one Redis backend reached through test-environment fault controls. It MUST verify no overspend under concurrency, untouched buckets on throttle, `429` and `413` formats, idle state expiry, admission and logged warnings while Redis is down or slower than the timeout, and resumed metering after recovery.

#### Scenario: Cross-instance concurrency
- **WHEN** concurrent requests from one identity are spread across both instances
- **THEN** the gate observes admitted costs within each bucket's capacity plus elapsed refill

#### Scenario: Redis outage and recovery
- **WHEN** the gate makes Redis unreachable, then slower than the limiter timeout, then healthy
- **THEN** requests are admitted with fail-open warnings during the faults, `/readyz` stays 200, and throttling resumes after recovery without restarting either instance

#### Scenario: Gate runs without manual setup
- **WHEN** CI runs the integration gate on a fresh runner
- **THEN** Redis is started and torn down by the gate itself with no operator-provided state

### Requirement: The development stack includes the throttle backend
The development stack SHALL start a pinned Redis service on its private network with local connection defaults and rate limiting enabled, without publishing Redis to the host. Development documentation MUST describe starting it, every rate-limit setting and default, the policy file format, and how to run unit and integration tests.

#### Scenario: Developer starts the stack
- **WHEN** a developer runs the documented development start command
- **THEN** DANS starts with rate limiting enabled against the stack's Redis and Redis has no host-published port

### Requirement: Builds include the audited Go security fixes

The default native release, CI, code generation, Docker, and Compose build paths SHALL use the same pinned, patched Go release. Released binaries and images SHALL incorporate the fixes for [GO-2026-6609](https://pkg.go.dev/vuln/GO-2026-6609) in the Go standard library and [GO-2026-6617](https://pkg.go.dev/vuln/GO-2026-6617) in Go and `golang.org/x/net`. The console SHALL remain available without authentication for its shell and public assets.

#### Scenario: Build a patched release

- **WHEN** release executables or OCI images are built with the repository defaults
- **THEN** their executable build metadata identifies the patched Go toolchain and a patched `golang.org/x/net` version
- **AND** the Docker and Compose defaults reference the same digest-pinned Go builder

#### Scenario: Access the public console

- **WHEN** an unauthenticated user opens the bundled console and fetches its assets
- **THEN** the console shell and assets load without any change to the API authentication boundary

### Requirement: CLI TSIG secrets use approved sources
A supplied TSIG secret SHALL be accepted only from `DANS_TSIG_SECRET` or a mutually exclusive `--secret-file`, read under the existing file-secret rules, and MUST NOT be accepted as a literal flag. Generated or revealed secrets SHALL be written only to stdout in the command's result and MUST NOT appear in stderr or logs.

#### Scenario: Literal secret flag
- **WHEN** a caller passes a secret value as a literal command flag
- **THEN** the command rejects the flag with exit code 2 and sends no request

#### Scenario: Secret sources conflict
- **WHEN** both `DANS_TSIG_SECRET` and `--secret-file` are supplied
- **THEN** the command exits with code 2 and sends no request

#### Scenario: Reveal output
- **WHEN** an operator runs the reveal command with JSON output
- **THEN** stdout contains the key and secret, and stderr contains no secret

### Requirement: Feature mode configuration gate
The `serve` configuration SHALL accept one boolean, `feature_mode_allowed` (`DANS_FEATURE_MODE_ALLOWED`, `--feature-mode-allowed`), that allows turning on every feature mode, including managed TSIG mode, defaulting to false and following the existing precedence and strict-validation rules. The setting MUST only allow enabling; it MUST NOT turn a mode on or off by itself.

#### Scenario: Default configuration
- **WHEN** DANS serves with no feature mode setting
- **THEN** a request to turn the mode on through that instance is refused and the mode is unchanged

#### Scenario: Invalid value
- **WHEN** the setting holds a non-boolean value
- **THEN** configuration loading fails with exit code 2

#### Scenario: Setting allows enabling
- **WHEN** DANS serves with `feature_mode_allowed` set to true
- **THEN** an operator can turn managed TSIG mode on through that instance

### Requirement: CLI switches and resyncs managed TSIG
The CLI SHALL provide commands to show, enable, and disable the TSIG mode, to show drift for all keys or one zone, to resync all keys or one zone, and to rotate a key. Enable, disable, resync, and rotate MUST require `--confirm`. A rotated secret SHALL be read and written under the same rules as created secrets.

#### Scenario: Enable without confirmation
- **WHEN** an operator runs the enable command without `--confirm`
- **THEN** the command exits with code 2 and sends no request

#### Scenario: Rotate a key from the CLI
- **WHEN** an operator rotates a managed key with `--confirm` and JSON output
- **THEN** stdout contains the new secret, stderr contains no secret, and the command exits with code 0

#### Scenario: Drift unknown
- **WHEN** the API reports that the drift read was incomplete
- **THEN** the command exits with code 1 and does not report the state as in sync

### Requirement: Integration QA verifies both TSIG modes
The required integration gate SHALL use only public interfaces to verify that with the mode off the PowerDNS TSIG routes work and the DANS TSIG routes report disabled. With the mode on, it SHALL verify PowerDNS TSIG writes are rejected, a DANS-created attached key signs a working AXFR while an unattached key is refused, rotation, drift after a direct metadata change, resync, delete with detach, and no secret in audit export or logs.

#### Scenario: Mode off
- **WHEN** the gate creates a key through the PowerDNS route with the mode off
- **THEN** the request succeeds and the DANS key list reports managed TSIG mode disabled

#### Scenario: Signed transfer in managed mode
- **WHEN** the gate turns the mode on, creates and attaches a key through DANS, and requests an AXFR signed with it
- **THEN** PowerDNS returns the zone transfer, and the same request signed with an unattached key is refused

#### Scenario: Drift and resync
- **WHEN** the gate removes the attachment directly in PowerDNS, reads drift, and resyncs the zone
- **THEN** drift lists the missing attachment and, after resync, the signed AXFR succeeds again

#### Scenario: No secret in evidence
- **WHEN** the gate exports audit history and inspects DANS logs after creating, rotating, revealing, and deleting keys
- **THEN** no TSIG secret value appears in either

### Requirement: CLI manages TSIG keys and transfer keys in managed mode
The CLI SHALL provide `tsig-keys` commands to list, get, create, describe, reveal, show usage, and delete keys, and `zones transfer-keys` commands to list, attach, and detach a zone's transfer keys, using only the public DANS API and the existing output, exit-status, and no-retry rules. They SHALL accept only the server ID `localhost` and reject a name prefix over 255 characters or a secret over 1024 characters before sending a request.

#### Scenario: Attach a transfer key from the CLI
- **WHEN** an operator runs the attach command for a managed key and zone with JSON output while the mode is on
- **THEN** stdout contains the resulting transfer-key list and the command exits with code 0

#### Scenario: Delete reports partial detach
- **WHEN** an operator runs the delete command with `--confirm` for a managed key and one of its detaches fails
- **THEN** stderr names the detached and failed zones, no key deletion is sent, and the command exits with code 1

#### Scenario: Mode off
- **WHEN** an operator runs any `tsig-keys` or `zones transfer-keys` command while the mode is off
- **THEN** stderr states that managed TSIG mode is disabled and the command exits with code 1

#### Scenario: Unsupported server or over-long input
- **WHEN** an operator passes a `--server` other than `localhost`, a name prefix over 255 characters, or a secret over 1024 characters
- **THEN** the command exits with code 2 and sends no request

#### Scenario: Deletion without confirmation
- **WHEN** an operator runs key deletion or transfer-key detach without `--confirm`
- **THEN** the command exits with code 2 and sends no request
