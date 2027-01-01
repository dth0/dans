# DANS CLI

The `dans` executable serves both people and automation. Every invocation builds a new command tree, resolves an immutable configuration, and runs without prompts or automatic mutation retries.

See [api.md](api.md) for the generated public Go client and [policy.md](policy.md) for delegation examples, route classes, and explicit v1 limitations.

## Configuration

`--config FILE` selects one JSON file. If the flag is absent, `DANS_CONFIG` may select it. DANS does not search for a configuration file and rejects unknown properties, non-string values, malformed JSON, and alternate formats.

```json
{
  "endpoint": "https://dns.example.net/api/v1",
  "output": "json",
  "api_token_file": "/run/secrets/dans-token"
}
```

Non-secret values resolve in this order: built-in default, selected JSON file, documented environment variable, command flag.

| JSON property | Environment | Flag | Default |
| --- | --- | --- | --- |
| `endpoint` | `DANS_ENDPOINT` | `--endpoint` | `http://127.0.0.1:8080/api/v1` |
| `output` | `DANS_OUTPUT` | `--output` | `text` |
| `listen` | `DANS_LISTEN` | `--listen` | `127.0.0.1:8080` |
| `browser_cookie_mode` | `DANS_BROWSER_COOKIE_MODE` | `--browser-cookie-mode` | `secure` |
| `api_token_file` | `DANS_API_TOKEN_FILE` | `--api-token-file` | none |
| `database_url_file` | `DANS_DATABASE_URL_FILE` | `--database-url-file` | none |
| `powerdns_url` | `DANS_POWERDNS_URL` | `--powerdns-url` | none |
| `powerdns_unix_socket` | `DANS_POWERDNS_UNIX_SOCKET` | `--powerdns-unix-socket` | none |
| `powerdns_upstream` | `DANS_POWERDNS_UPSTREAM` | `--powerdns-upstream` | `default` |
| `powerdns_timeout` | `DANS_POWERDNS_TIMEOUT` | `--powerdns-timeout` | `20s` |
| `powerdns_api_key_file` | `DANS_POWERDNS_API_KEY_FILE` | `--powerdns-api-key-file` | none |
| `powerdns_config_file` | `DANS_POWERDNS_CONFIG_FILE` | `--powerdns-config-file` | none |
| `database_max_connections` | `DANS_DATABASE_MAX_CONNECTIONS` | `--database-max-connections` | `12` |
| `database_authentication_reserve` | `DANS_DATABASE_AUTHENTICATION_RESERVE` | `--database-authentication-reserve` | `2` |
| `database_readiness_reserve` | `DANS_DATABASE_READINESS_RESERVE` | `--database-readiness-reserve` | `1` |
| `database_connect_timeout` | `DANS_DATABASE_CONNECT_TIMEOUT` | `--database-connect-timeout` | `5s` |
| `database_statement_timeout` | `DANS_DATABASE_STATEMENT_TIMEOUT` | `--database-statement-timeout` | `10s` |
| `database_lock_timeout` | `DANS_DATABASE_LOCK_TIMEOUT` | `--database-lock-timeout` | `2s` |
| `database_transaction_timeout` | `DANS_DATABASE_TRANSACTION_TIMEOUT` | `--database-transaction-timeout` | `15s` |
| `max_body_bytes` | `DANS_MAX_BODY_BYTES` | `--max-body-bytes` | `16777216` |
| `request_timeout` | `DANS_REQUEST_TIMEOUT` | `--request-timeout` | `30s` |
| `max_concurrent_requests` | `DANS_MAX_CONCURRENT_REQUESTS` | `--max-concurrent-requests` | `64` |
| `max_header_bytes` | `DANS_MAX_HEADER_BYTES` | `--max-header-bytes` | `1048576` |
| `read_header_timeout` | `DANS_READ_HEADER_TIMEOUT` | `--read-header-timeout` | `5s` |
| `read_timeout` | `DANS_READ_TIMEOUT` | `--read-timeout` | `35s` |
| `write_timeout` | `DANS_WRITE_TIMEOUT` | `--write-timeout` | `35s` |
| `idle_timeout` | `DANS_IDLE_TIMEOUT` | `--idle-timeout` | `60s` |
| `health_timeout` | `DANS_HEALTH_TIMEOUT` | `--health-timeout` | `5s` |
| `shutdown_timeout` | `DANS_SHUTDOWN_TIMEOUT` | `--shutdown-timeout` | `30s` |
| `rate_limit_enabled` | `DANS_RATE_LIMIT_ENABLED` | `--rate-limit-enabled` | `false` |
| `rate_limit_redis_timeout` | `DANS_RATE_LIMIT_REDIS_TIMEOUT` | `--rate-limit-redis-timeout` | `25ms` |
| `rate_limit_policy_file` | `DANS_RATE_LIMIT_POLICY_FILE` | `--rate-limit-policy-file` | none (built-in defaults) |
| `redis_url_file` | `DANS_REDIS_URL_FILE` | `--redis-url-file` | none |
| `feature_mode_allowed` | `DANS_FEATURE_MODE_ALLOWED` | `--feature-mode-allowed` | `false` |

Only these environment names are bound. Empty environment values are treated as unset. JSON configuration represents durations and integer limits as strings, matching their environment and flag forms.

`browser_cookie_mode` accepts `secure` or `development-http`. The latter is explicitly enabled by the loopback-only local Compose stack so browsers that reject Secure cookies over HTTP, including Safari, can sign in. It uses a separate `dans_dev_session` cookie without Secure; HttpOnly, SameSite=Strict, CSRF protection, expiry, and current authority checks remain enforced. Use the default `secure` mode behind HTTPS for deployed services. The mode is configured by the server operator and is never inferred from client-supplied Host or forwarding headers.

## Secrets

The DANS token, PostgreSQL URL, and PowerDNS key are never accepted as literal JSON properties or command flags. Supply exactly one source for each required secret:

| Secret | Environment value | File setting |
| --- | --- | --- |
| DANS API token | `DANS_API_TOKEN` | `api_token_file` |
| PostgreSQL URL | `DANS_DATABASE_URL` | `database_url_file` |
| PowerDNS API key | `DANS_POWERDNS_API_KEY` | `powerdns_api_key_file` |
| Rate-limit Redis URL | `DANS_REDIS_URL` | `redis_url_file` |

The PowerDNS key may instead come from the explicitly named `powerdns_config_file`, which must contain exactly one plaintext `api-key=...` assignment. No PowerDNS configuration path is discovered automatically.

Secret files may be regular files or symlinks to regular mounted files. DANS reads each source once, removes one terminal LF or CRLF from file-backed secrets, and rejects empty, oversized, NUL-containing, control-character, or malformed values. Secret values are redacted from diagnostics. Environment secrets containing a newline are rejected.

## Rate limiting

`serve` can meter each identity with Route 53-style token buckets shared by every API instance through one Redis-protocol server. It is disabled by default; set `rate_limit_enabled` to `true` and supply the Redis URL secret (`redis://` or `rediss://`, with any password inside the URL) to enable it. When disabled, DANS reads neither the Redis URL nor the policy file and never connects to Redis.

When enabled, DANS validates the Redis URL's database path and port at startup without contacting Redis. Invalid URLs fail startup with a redacted error; a valid URL does not require Redis to be reachable.

| Setting | Meaning |
| --- | --- |
| `rate_limit_enabled` | `true` or `false`. |
| `rate_limit_redis_timeout` | Longest wait for Redis per request, from `1ms` through `1s`. A slower, failing, or unreachable Redis admits the request unmetered (fail open). |
| `rate_limit_policy_file` | Optional strict JSON policy. Without it every identity uses the built-in defaults. |

Each authenticated request costs one token from the identity's request bucket and one from its operation bucket. DNS changes also draw from a change-throughput bucket: a zone `PATCH` costs 2 per `REPLACE` and 1 per `DELETE`, `EXTEND`, or `PRUNE` RRset, and zone creation and deletion cost 2. Built-in defaults mirror the AWS Route 53 API throttling limits:

| Bucket | Capacity | Refill per second |
| --- | --- | --- |
| Identity requests (all operations) | 50 | 10 |
| Any operation without its own entry | 50 | 10 |
| `createZone` | 40 | 2 |
| `deleteZone` | 40 | 5 |
| Change throughput | 1500 | 100 |

DANS operators are metered like every other identity; give an operator headroom with a per-identity entry. See [the API reference](api.md#rate-limiting) for the `429` and `413` responses.

### Rate-limit policy file

The policy file is read once at startup. `defaults` overrides the built-in values for everyone; `identities` overrides them for one identity, keyed by its lowercase UUIDv4 resource ID (`dans identities list` shows IDs). Every field is optional and applies per field: an identity entry inherits each value it omits from `defaults`, which inherits from the built-in defaults. In `operations`, `*` names the bucket for operations without their own entry; other keys are API operation IDs from the served contract.

```json
{
  "defaults": {
    "requests": {"capacity": 100, "refill_per_second": 20},
    "operations": {"*": {"capacity": 100, "refill_per_second": 20}, "createZone": {"capacity": 20}},
    "changes": {"capacity": 3000, "refill_per_second": 200},
    "change_costs": {"REPLACE": 2, "DELETE": 1, "EXTEND": 1, "PRUNE": 1},
    "operation_costs": {"createZone": 2, "deleteZone": 2}
  },
  "identities": {
    "8f0a7d4e-3b2c-4d1e-9f6a-5b4c3d2e1f0a": {"changes": {"refill_per_second": 500}}
  }
}
```

Capacities are integers of at least 1, refill rates are positive numbers (fractions such as `0.5` are allowed), and costs are non-negative integers. Explicit numeric zero is valid for costs; `null` cost entries are rejected. Unknown properties, operation IDs, or change kinds, an identity key that is not a lowercase UUIDv4, and a flat `operation_costs` entry for `patchZone` (which is charged by change kind) make `serve` exit with status 2. A change capacity below the largest possible single request (200 with built-in costs: 100 `REPLACE` RRsets) is allowed but logged as a `rate_limit.policy_warning` at startup, because such requests always receive `413`.

After inheritance, each bucket's full-refill time (rounded up to milliseconds, plus a 1-second expiry margin) must fit in Go's duration range, about 292 years. A capacity/refill combination that exceeds this bound makes `serve` exit with status 2.

## Feature modes

A feature mode is an optional, deployment-wide behavior that DANS operators turn on and off at run time. Its state is stored in the database and shared by every instance. Managed TSIG mode is currently the only feature mode.

`feature_mode_allowed` (`true` or `false`, default `false`) lets this instance turn feature modes on, for example managed TSIG mode through `dans tsig mode enable`. One setting covers every feature mode, so allowing it lets operators turn on any of them, including modes added in later releases. It only allows enabling: it never turns a mode on or off by itself, an instance with the setting off still follows a mode that is already on, and turning a mode off is always allowed. Set the same value on every instance so the outcome of an enable request does not depend on which instance handles it. See [the API reference](api.md#tsig-keys-and-transfer-keys) for what managed TSIG mode changes, and [TSIG keys and zone transfer keys](#tsig-keys-and-zone-transfer-keys) for the commands.

## Online workflows

All online commands use the generated client for the public API. They never connect to PostgreSQL or PowerDNS directly.

```text
dans identities  list|create|get|update
dans identities  tokens list|create|revoke
dans groups      list|create|get|update
dans groups      members list|add|remove
dans delegations list|create|get|revoke
dans bindings    list|create|get|observe|confirm-absent|retry-delete|rebind
dans reconcile   ...                         # alias of bindings
dans audit       list|export
dans me          get|groups|delegations|tokens|token-create|token-revoke
dans zones       list|get|create|delete
dans zones       transfer-keys list|attach|detach|drift|resync
dans tsig        mode show|enable|disable
dans tsig-keys   list|get|create|describe|reveal|rotate|usage|delete|drift|resync
dans rrsets      list|get|apply|replace|add-value|remove-value|delete
dans health      live|ready
dans docs
```

Except for TSIG key creation (documented below), create, update, and typed batch commands take `--data FILE`; use `--data -` to read one bounded strict JSON object from stdin. The JSON shape is the corresponding schema in `dans docs`. This is endpoint-specific typed input, not a raw-request command.

For example:

```sh
printf '%s\n' '{"handle":"alice","kind":"user"}' |
  dans --output json identities create --data -

dans rrsets add-value reverse.example. \
  10.2.0.192.in-addr.arpa. PTR host.example. --ttl 300
```

`rrsets add-value` and `rrsets remove-value` send one generated `EXTEND` or `PRUNE` patch. `rrsets apply` accepts a complete typed `ZonePatch` batch, while `rrsets replace` submits the complete replacement value set. Rare PowerDNS operations remain available through the published generated client and HTTP API; there is intentionally no generic raw-request command.

Zone and RRset deletion require `--confirm` and never prompt. If confirmation is absent, no request is sent.

### AXFR source groups

Operator commands use only the DANS API. The server ID defaults to `localhost`, the only supported value. `DANS_FEATURE_MODE_ALLOWED=true` permits independent enabling of this mode. Disabling does not remove grants; a new enable keeps definitions but drops ownership and attachments.

```text
dans axfr mode show
dans axfr mode enable --confirm
dans axfr-groups create --name secondaries --source 192.0.2.10 --source 2001:db8::/48 --auto-ns
dans axfr-groups create --name nameservers --auto-ns
dans axfr-groups list --name-prefix sec --limit 10
dans axfr-groups get GROUP_ID
dans zones axfr-sources attach ZONE_ID GROUP_ID
dans zones axfr-sources list ZONE_ID
dans axfr-groups usage GROUP_ID
dans axfr-groups preview GROUP_ID --name secondaries --source 192.0.2.20 --auto-ns
dans axfr-groups update GROUP_ID --name secondaries --source 192.0.2.20 --auto-ns --preview-id REVIEW_ID --confirm
dans axfr-groups drift
dans axfr-groups resync --confirm
dans zones axfr-sources drift ZONE_ID
dans zones axfr-sources resync ZONE_ID --confirm
dans zones axfr-sources remove-unmanaged ZONE_ID SOURCE_ID --confirm
dans zones axfr-sources detach ZONE_ID GROUP_ID --confirm
dans axfr-groups delete GROUP_ID --confirm
dans axfr mode disable --confirm
```

Preview and update take the **full** definition including optional `--description`. Review every page with `--limit` and `--cursor` before updating. List, usage and deployment drift also accept these flags. Use `remove_id` from the zone view for `SOURCE_ID`. A partial rollout exits 1 and prints progress to stderr. Inspect drift instead of replaying the edit.

### TSIG keys and zone transfer keys

These commands are operator-only and use the public DANS API. The `tsig-keys` and `zones transfer-keys` groups accept `--server SERVER_ID`, which must be `localhost` (the default), and all commands accept the common configuration flags above, including `--endpoint`, `--api-token-file`, and `--output text|json`. A key ID is the PowerDNS key ID shown by `list` (for example `my=5Fkey.` for the key `my_key`) or the plain key name. Case, the hex case of `=XX` escapes, and a missing trailing dot are normalized.

| Command | Command-specific flags |
| --- | --- |
| `dans tsig mode show` | none |
| `dans tsig mode enable` | `--confirm` |
| `dans tsig mode disable` | `--confirm` |
| `dans tsig-keys list` | `--limit N`, `--cursor CURSOR`, `--name-prefix PREFIX` |
| `dans tsig-keys get KEY_ID` | none |
| `dans tsig-keys create` | `--name NAME`, `--algorithm ALGORITHM`, `--description TEXT`, `--secret-file FILE` |
| `dans tsig-keys describe KEY_ID` | `--description TEXT` |
| `dans tsig-keys reveal KEY_ID` | none |
| `dans tsig-keys rotate KEY_ID` | `--secret-file FILE`, `--confirm` |
| `dans tsig-keys usage KEY_ID` | none |
| `dans tsig-keys delete KEY_ID` | `--confirm` |
| `dans tsig-keys drift` | none |
| `dans tsig-keys resync` | `--confirm` |
| `dans zones transfer-keys list ZONE_ID` | none |
| `dans zones transfer-keys attach ZONE_ID KEY_ID` | none |
| `dans zones transfer-keys detach ZONE_ID KEY_ID` | `--confirm` |
| `dans zones transfer-keys drift ZONE_ID` | none |
| `dans zones transfer-keys resync ZONE_ID` | `--confirm` |

`tsig mode show` prints the deployment-wide mode (`off` or `on`), its epoch, who changed it last, and whether this instance may enable it. `tsig mode enable --confirm` turns managed TSIG mode on; the instance must allow it with `feature_mode_allowed` (see [Feature modes](#feature-modes)), otherwise the API returns `403` and the command exits `1`. `tsig mode disable --confirm` turns it off and is always allowed. Both print the resulting mode with `changed: false` when it already had the requested value. Turning the mode on starts a new epoch: keys and attachments recorded under an earlier epoch are not used again.

While the mode is off, every `tsig-keys` and `zones transfer-keys` command fails with `409`, prints `managed TSIG mode is disabled` on stderr, and exits `1`; manage keys through the PowerDNS-compatible routes instead. The rest of this section describes the mode being on.

`list` returns one page of keys with `managed` (created through DANS, secret stored) or `unmanaged` (present only in PowerDNS) status and an opaque `next_cursor`. `--limit` accepts 1..500; `--cursor` continues a page; `--name-prefix` is a literal, case-insensitive filter of at most 255 characters applied before pagination. `get` returns metadata and, for a managed key, its description, never a secret.

`create` requires `--name` and `--description` (1..1024 UTF-8 characters, no NUL). `--algorithm` defaults to `hmac-sha256` and also accepts `hmac-sha384` and `hmac-sha512`. An optional Base64 secret comes only from `DANS_TSIG_SECRET` or the mutually exclusive `--secret-file FILE`, under the read-once file-secret rules above (maximum 64 KiB); the secret itself must be at most 1,024 characters. Empty environment values are unset; an empty explicit file flag is invalid. With neither source, DANS generates a random secret of 32, 48, or 64 bytes to match the algorithm. There is no literal `--secret` flag or `--data` input. Generated and supplied secrets appear only in the successful result on stdout, never in stderr or logs. Keep stdout secure.

`describe --description TEXT` replaces a managed key's description; an unmanaged key returns `404`. `reveal` explicitly requests an audited secret read of a managed key and prints the secret only in its stdout result. `rotate --confirm` replaces a managed key's secret in DANS and PowerDNS, using the same secret sources as `create` or a generated secret, and prints the new secret once on stdout. Every secondary using the key needs the new secret. `usage` scans all current zones and returns the zones whose transfer-key list names the key.

`delete --confirm` first removes the key from the transfer-key list of every zone that names it, one audited write per zone, then deletes the key. On success it prints the deleted key and the detached zones. If a step fails it stops without retrying, names the detached and failed zones on stderr, states what the failure left behind, and exits `1`. After a definite failure, or when a zone's detach has an unknown outcome, the key was not deleted. When the key deletion itself has an unknown outcome, the key may or may not have been deleted. Check `tsig-keys get` and `tsig-keys usage` before you repeat the delete; a repeated delete detaches only the zones that still name the key. Unmanaged keys can be deleted the same way.

`transfer-keys list` shows the live list of a zone with each value marked `managed`, `unmanaged`, or `missing_upstream` (recorded by DANS but absent in PowerDNS), and the `detach_id` to use with `detach`. `attach` accepts only managed keys and `detach --confirm` accepts any value; both return the resulting complete list, preserving unrelated values.

`tsig-keys drift` compares every managed key and attachment with PowerDNS; `transfer-keys drift ZONE_ID` compares one zone's attachments and the keys they name. Each result is a flat `items` list of `key` or `attachment` items with `missing_upstream`, `algorithm_mismatch`, `secret_mismatch`, or `unmanaged` status. Secrets never appear in drift output. If any PowerDNS read fails, the API returns `503` and the command exits `1`: drift is then unknown, not in sync. `tsig-keys resync --confirm` and `transfer-keys resync ZONE_ID --confirm` push only the managed differences, one audited request each, and never change unmanaged keys or values. They print the `applied` items. If one push fails they stop, print the applied and failed items on stdout, describe the failure on stderr, and exit `1`.

Mode switches, key deletion, rotation, resync, and transfer-key detach require `--confirm`; without it they exit `2` and send no request. Invalid flags, a `--server` other than `localhost`, an over-long name prefix, invalid algorithms, descriptions, or secrets, and conflicting secret sources also exit `2` without a request. Successful commands exit `0`; API or transport failures exit `1`; cancellation exits `130`, as in the table below. No command retries automatically. DANS serializes its own TSIG changes, and a change or mode switch that waits too long for another fails with `503` (exit `1`). While the mode is on, PowerDNS-compatible TSIG key and `TSIG-ALLOW-AXFR` writes are rejected with `409`; direct writes to PowerDNS still bypass DANS and show up as drift.

```sh
dans tsig mode enable --confirm
dans --output json tsig-keys create --name secondary.example. \
  --description "Transfers to the secondary" --secret-file /run/secrets/tsig
dans --output json zones transfer-keys attach example. secondary.example.
dans --output json tsig-keys rotate secondary.example. --confirm
dans tsig-keys drift
dans zones transfer-keys resync example. --confirm
dans tsig-keys delete secondary.example. --confirm
```
## Output and exit status

`--output text` emits a deterministic human-readable representation. `--output json` emits one compact JSON value and is the stable automation format. `audit export` always emits NDJSON: one complete audit object per line without an enclosing array.

Successful data is written only to stdout. Diagnostics are written only to stderr. Runtime and API failures do not append command usage.

| Exit status | Meaning |
| --- | --- |
| `0` | success |
| `1` | runtime, transport, or API failure |
| `2` | invocation or configuration failure |
| `130` | interrupted or canceled |

When the server's rate limit refuses a request, the command exits with status `1` and its stderr diagnostic names the refusing buckets: a `429` adds the `Retry-After` seconds (for example `rate limited by changes; retry after 3 seconds`), and a `413` explains that the request exceeds the bucket's capacity and must be split. The CLI never retries automatically; rerun the command after the wait, preferably with backoff in automation.

Help, version, and completion are configuration-free and perform no file, network, database, or PowerDNS work:

```sh
dans help
dans version
dans completion bash
```

## Serving the API

`dans serve` requires the PostgreSQL URL and PowerDNS API key secret sources described above. Configure exactly one PowerDNS transport: `powerdns_url` for restricted HTTP(S), or `powerdns_unix_socket` for a clean absolute socket path when colocated. The stable `powerdns_upstream` name identifies that single configured upstream in bindings and audit data.

The command validates every pool, request, connection, health, and shutdown bound before opening dependencies. It reads the selected JSON file, environment, flags, and secret files once, then keeps that immutable configuration until restart. Cancellation marks readiness false before draining accepted work for `shutdown_timeout`; interruption exits with status 130. Runtime and access logs are JSON on stderr and exclude credentials and bodies.

## Offline maintenance

The release executable also owns the database lifecycle and credential-recovery workflows:

```text
dans db migrate
dans db status
dans bootstrap --handle HANDLE --display-name NAME --token-label LABEL
dans recover operator-token (--identity-id ID | --handle HANDLE) --token-label LABEL
dans restore finalize (--identity-id ID | --handle HANDLE) --token-label LABEL --confirm
```

These commands use `DANS_DATABASE_URL` or `database_url_file` and never call the public HTTP API. Bootstrap only initializes an empty installation. Recovery only targets an existing enabled operator. Restore finalization requires `--confirm`, revokes all restored tokens, and prints the single replacement credential only once to stdout.

## Console sign-in and CLI credentials

The embedded browser console uses the same public API with a token-backed browser session. Existing CLI commands continue using `X-API-Key`; signing out of the console does not revoke that CLI token. Revoking a token through the CLI or console ends all browser sessions associated with it. The console marks the token backing the current sign-in and confirms revocation consequences. Identity, group, membership, token, and binding administration are also available in the console under the same authority rules. See [the management and browser API](api.md).
