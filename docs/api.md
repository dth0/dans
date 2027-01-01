# Public API and Go client

DANS serves the pinned PowerDNS Authoritative 5.1 compatibility API and DANS management resources from one OpenAPI contract. The normal base URL is `https://dans.example.com/api/v1`; `/livez`, `/readyz`, and `/api/docs` are rooted at the ingress host.

## Contract and authentication

`GET /livez` and `GET /readyz` are anonymous and return only 200 or 503. The console shell and assets under `/console/` are public. Except for the explicit browser-session endpoints below, declared API routes require exactly one DANS credential: an `X-API-Key` header or the protected browser-session cookie. Supplying both kinds or duplicate credentials is rejected. `GET /api/docs` returns the combined OpenAPI 3.1 document to an authenticated caller:

```sh
dans --endpoint https://dans.example.com/api/v1 \
  --api-token-file /run/secrets/dans-token docs >dans-openapi.json
```

The PowerDNS key is never a client credential. DANS replaces the caller's token with its configured upstream key only after validation and authorization. Authenticated responses include `Cache-Control: no-store`, and every API response includes `X-Request-ID` for log/audit correlation.

DANS-originated errors use JSON with a required `error` string and optional `errors` array. A forwarded PowerDNS response retains the upstream status, body bytes, and end-to-end headers; only hop-by-hop headers are removed. Clients that require byte fidelity should consume the generated response's `Body` and `HTTPResponse` rather than decode and re-encode a modeled value.

Management collections return `items` and nullable `next_cursor`, default to 100 entries, and accept at most 500. A cursor is bounded and tied to its collection and filters. Every page is a new authentication/authorization decision and does not promise a cross-page snapshot or total count.

## Management relationships and search

Identity and group collections accept `handle_prefix` in addition to exact `handle`. Prefixes contain 1–63 lowercase handle characters, start with a letter or digit, and match punctuation literally; for example, `team_` does not match `team-`. Supplying both filters intersects them. Group members, self-service groups, and operator identity groups also support handle-prefix filtering. Restart pagination after changing a filter; cursors from another filter or parent resource are rejected.

DANS operators can read these paginated identity relationships:

| Endpoint under `/api/v1/dans/identities/{id}` | Meaning |
| --- | --- |
| `/groups` | Retained direct group memberships, including disabled groups. |
| `/delegations` | Currently effective delegations with direct/group provenance; empty for a disabled identity. |
| `/assignments` | Inspectable delegation assignments with identity/group enabled state, group handle, binding state, and an `effective` flag. Revoked or retired assignments do not regain authority. |

The identity's `operator` field represents its DANS operator role separately from delegations. A disabled identity has no usable authority even if the retained role is privileged. These reads do not grant access or cache authorization. Existing `/me` resources remain limited to the current identity.

`GET /api/v1/dans/me/credential` returns only `token_id` for the current credential. For browser sessions this is the backing API token, allowing the console to mark the token used for sign-in. It reveals no secret or digest and follows the same authentication and no-store rules.

Binding detail responses expose advisory `deletion_state` and `recovery_actions` so clients can present observation and eligible recovery without reconstructing audit history. The fields may be omitted from list or mutation responses; fetch the binding detail when preparing recovery. Every mutation still rechecks current state and authority, and rebinding never restores old delegations.

## Audit downloads

`GET /api/v1/dans/audit-events/export` is restricted to DANS operators and downloads `application/x-ndjson` with one sanitized event per line. It accepts the existing actor, action, target type, target ID, and result filters and traverses all matching pages in descending timestamp/resource-ID order, without a total-row cap or a cross-page snapshot guarantee.

The server retains only a page at a time and rechecks the actual request credential and operator authority before each page. Revocation, expiry, dependency failure, cancellation, or a stalled transfer stops the export. If streaming has started, failure aborts the transfer rather than returning a normally completed partial file or appending an error as an audit event. Clients must check download completion and reject incomplete files. A browser download starting is not evidence that it completed.

Use streaming HTTP response handling for large exports; the generated convenience response decoder buffers responses and retains its existing body and timeout limits. CSV, date-range filtering, snapshot exports, and background export jobs are not provided.

## Generated Go client

The importable generated package is:

```text
github.com/ncode/dans/api
```

It contains combined PowerDNS/DANS models, the generated client, and `DANSClientWithResponses`. The DANS wrapper keeps normal operations on `/api/v1` and routes document and health operations to their ingress-root paths. It defaults to a 30-second HTTP timeout and limits response bodies to 64 MiB; `api.WithHTTPClient` can replace the transport or timeout without bypassing the response limit. Add a request editor for the DANS credential:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/ncode/dans/api"
)

func run(ctx context.Context) error {
	token := os.Getenv("DANS_API_TOKEN")
	if token == "" {
		return fmt.Errorf("token environment variable is required")
	}
	client, err := api.NewDANSClientWithResponses(
		"https://dans.example.com/api/v1",
		api.WithRequestEditorFn(func(_ context.Context, request *http.Request) error {
			request.Header.Set("X-API-Key", token)
			return nil
		}),
	)
	if err != nil {
		return fmt.Errorf("configure DANS client: %w", err)
	}

	response, err := client.GetCurrentIdentityWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("get current identity: %w", err)
	}
	if response.HTTPResponse == nil || response.HTTPResponse.StatusCode != http.StatusOK || response.JSON200 == nil {
		return fmt.Errorf("get current identity: %s", response.Status())
	}
	fmt.Println(response.JSON200.Handle)

	document, err := client.GetAPIDocumentWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("get combined API document: %w", err)
	}
	if document.HTTPResponse == nil || document.HTTPResponse.StatusCode != http.StatusOK {
		return fmt.Errorf("get combined API document: %s", document.Status())
	}
	return nil
}

func main() {
	if err := run(context.Background()); err != nil {
		log.Fatal(err)
	}
}
```

The snippet uses an environment token for brevity. Production callers should read an approved environment or mounted-file secret once, reject an empty value, and never log it. Do not use `http.DefaultClient`, add automatic mutation retries, or contact PowerDNS directly.

The checked-in client is generated deterministically from [`api/openapi/openapi.json`](../api/openapi/openapi.json). Compatibility is limited to the contract in that release; use the client and contract from the same DANS release.

## Authorization surface

PowerDNS zone list/get/export and search-data are shared authenticated reads. Zone `PATCH` is the only delegated compatibility write. Every other PowerDNS operation is operator-only. DANS `/me` routes enforce self ownership; other management and audit routes are operator-only.

See [policy.md](policy.md) for selector examples, PTR/apex/literal-wildcard behavior, route classes, and v1 limitations. See [cli.md](cli.md) for every supported command/configuration workflow. Rare pinned PowerDNS operations without a dedicated CLI command remain available through this generated client; DANS intentionally has no generic raw-request CLI command.

## Rate limiting

When a server enables rate limiting (see [cli.md](cli.md#rate-limiting)), every authenticated request is metered against token buckets owned by its identity. All API tokens and browser sessions of one identity share its buckets; separate identities never share. DANS operators are metered too. `/livez`, `/readyz`, contract-invalid requests, and requests without a valid credential are not metered.

Each request costs one token from the identity's request bucket and one from its operation bucket. A zone `PATCH` also costs 2 change tokens per `REPLACE` RRset and 1 per `DELETE`, `EXTEND`, or `PRUNE` RRset; zone creation and deletion cost 2; other operations cost no change tokens. A request is admitted only if every bucket can pay, and then all of them pay; otherwise none does. Metering happens before authorization and audit, so a refused request is never authorized, audited, or forwarded.

A request refused for insufficient tokens receives `429 Too Many Requests`. `X-DANS-RateLimit-Bucket` lists every short bucket (`requests`, `operation`, `changes`), and `Retry-After` gives whole seconds until all of them could pay:

```http
HTTP/1.1 429 Too Many Requests
Content-Type: application/json
Cache-Control: no-store
Retry-After: 3
X-DANS-RateLimit-Bucket: requests, operation

{"error":"Rate exceeded","errors":["bucket: requests","bucket: operation"]}
```

`Retry-After` is advisory: other requests from the same identity can use refilled tokens first. Clients should back off with jitter rather than retry exactly on schedule.

A request whose cost exceeds a bucket's capacity can never be admitted as sent, so it receives `413` without `Retry-After`; split the batch or ask an operator to raise the identity's limit:

```http
HTTP/1.1 413 Request Entity Too Large
Content-Type: application/json
Cache-Control: no-store
X-DANS-RateLimit-Bucket: changes

{"error":"request cost exceeds rate-limit capacity","errors":["bucket: changes","cost: 60","capacity: 50"]}
```

Admitted responses carry no rate-limit headers, so forwarded PowerDNS responses keep their exact status, body, and headers. If the shared rate-limit store is unavailable or slow, DANS admits requests unmetered (it fails open) and also adds no headers; requests that can never fit still receive `413`.

## Browser sessions

`POST /api/v1/dans/session` accepts one strict JSON object, `{"token":"<existing-api-token>"}`. A successful response is `201` with `expires_at`; the session secret is sent only in a `__Host-dans_session` cookie (`Secure`, `HttpOnly`, `SameSite=Strict`, `Path=/`, no Domain). The database stores a digest linked to the original token. Sessions expire after at most 168 hours, never renew automatically, and stop working as soon as the original token expires or is revoked or its identity is disabled. Every protected request rechecks current authority. JavaScript does not persist the token in localStorage or sessionStorage.

`DELETE /api/v1/dans/session` invalidates the current browser session and clears its cookie without revoking the original API token. It also clears malformed or expired cookies. A dependency failure still clears the browser cookie but returns `503`; it does not confirm durable invalidation. Revoke the original token when all sessions must end immediately. Signing in again intentionally replaces the current browser session.

Both endpoints enforce same-origin browser mutation protection. Production ingress must use HTTPS. Host-scoped cookies avoid accepting a credential from another host; cross-origin unsafe requests are rejected using browser fetch metadata and Origin checks. Non-browser header-token clients continue to use the existing API. Session endpoints never return reusable credentials in response JSON.

Local development can explicitly select `browser_cookie_mode=development-http`, as the root Compose stack does. This changes the cookie to `dans_dev_session` without Secure, allowing Safari to use the HTTP development URL. HttpOnly, SameSite=Strict, the host-only scope, session expiry, and all authentication/CSRF checks stay in place. The default secure mode does not accept the development cookie name.

## Indexed RRset browsing

`GET /api/v1/dans/servers/{server_id}/zones/{zone_id}/rrsets` returns up to 100 complete RRsets sorted by canonical owner name and type. It accepts `name`, `match=exact|prefix`, `type`, and `cursor`. Empty filters browse the whole zone by pages; values are not searched. Responses contain `items`, `next_cursor`, `state`, `last_refreshed_at`, and a nullable sanitized `error`.

First access returns `202` with state `indexing` while a background worker reads PowerDNS through its API. A complete generation returns `200`. During later refreshes the previous complete generation remains available with `refreshing` or `stale` state. `POST` to the same path plus `/refresh` schedules a full read and returns `202`; it does not mutate DNS. These routes are shared authenticated reads, independent of delegated write authority.

A browse cursor is bound to the zone, filters, lifetime, and content revision. It must be used with the original filters. Invalid cursors return `400`; a superseded generation or revision returns `409` and the client restarts at the first page. Unlike management collections, this endpoint has a fixed 100-row page size. Normal PowerDNS compatibility responses remain unchanged.

Affected RRsets are re-read after DANS mutations across API instances. Viewed zones also refresh fully every five minutes, and closed pages cease keeping zones active. The index is rebuildable read state; live PowerDNS reads and current authorization remain required for edits. Effective `/dans/me/delegations` entries additionally include `zone_id` and `zone_name` for permission explanations.

## Managed AXFR sources

AXFR source mode is off by default, independent of TSIG. Only operators can use these routes. `GET /api/v1/dans/axfr-mode` returns `{"mode":"off","epoch":0,"enable_allowed":false,"changed_by":null,"changed_at":null,"changed":false}` on a default installation. After a switch, `changed_by` and `changed_at` identify the operator and time of the last transition. `POST` to that path with `/enable` or `/disable` appended returns the same shape with `changed` indicating a transition. Enabling requires `feature_mode_allowed` on the handling instance (`403` otherwise). Every instance honors the stored mode. Disabling is always allowed.

While off, the other DANS source operations return `409`. While on, PowerDNS-compatible POST, PUT and DELETE targeting `ALLOW-AXFR-FROM` return `409` with the DANS zone route. DANS audits each refusal as `dans.powerdns_axfr_write.rejected`. Reads and unrelated metadata follow the existing rules. Switching mode does not modify PowerDNS. A new enable increments the epoch and keeps definitions but clears attachments and ownership: all existing grants are unmanaged. The enable audit records `cleared_attachments` and `cleared_ownership` row counts. Switching to the current mode does not reset state.

Use `/api/v1/dans/servers/localhost` as the base below. `GET /axfr-groups` accepts `limit`, `cursor`, and a literal `name_prefix`. `POST /axfr-groups` accepts e.g. `{"name":"secondaries","sources":["192.0.2.10","2001:db8::/48"],"auto_ns":true}` or `{"name":"nameservers","auto_ns":true}`. Use plain IP literals or network CIDRs, not hostnames, ports or host bits. `GET /axfr-groups/{id}` returns the saved definition and revision; append `/usage` to page through attached zones. `DELETE /axfr-groups/{id}` returns `409` until all zones detach.

`GET /zones/{zone_id}/axfr-sources` shows attached groups and each source's value, contributing groups, unmanaged flag and status (`present`, `missing`, `obsolete`). Append `/groups/{id}` and use PUT to attach or DELETE to detach. DELETE `/unmanaged/{remove_id}` under the same zone path removes one observed unmanaged contribution. Refresh the view if its identifier is stale. If a group still needs the value, DANS takes responsibility for it rather than revoking it.

If an attachment was saved but propagation failed, `errors` reports that distinction. On a live zone, missing or obsolete managed entries block attachment changes with `409` before any write. The exception is a detach where the only drift is missing entries supplied exclusively by the group being detached. DANS does not restore those entries. Verify the desired grants before resyncing.

When PowerDNS reports that a zone no longer exists, an explicit detach removes the recorded link and retires ownership without writing to PowerDNS. If only ownership remains after a failed final detach, resync that missing zone to retire its ownership without sending a write.

For example, attach the `secondaries` definition above to a zone already allowing `192.0.2.10`. PowerDNS now also lists the IPv6 network and `AUTO-NS`. Detach restores the original host alone unless another group needs those entries. PowerDNS evaluates `AUTO-NS` for each zone. These permissions do not constrain transfers independently authorized by TSIG or server-wide `allow-axfr-ips`.

Preview a full replacement definition with `POST /axfr-groups/{id}/preview`. For example, replacing `192.0.2.1` with `{"name":"shared","auto_ns":true}` returns `preview_id`, `next_cursor` and `zones`. A zone where DANS owns the host shows `{"zone":"a.","add":["AUTO-NS"],"remove":["192.0.2.1"],"retained":[],"unmanaged":[]}`. A pre-existing host appears in `retained` and `unmanaged`, not `remove`. Review each page with the same body. Send `PUT /axfr-groups/{id}` with `{"definition":{"name":"shared","auto_ns":true},"preview_id":"<reviewed id>"}`. Stale reviews return `409` without saving. Recheck the preview before submitting another update.

Use `GET /axfr-groups/drift` or `GET /zones/{zone_id}/axfr-sources/drift` for differences, and `POST` to the corresponding `/resync` instead of `/drift` for explicit repair. `add` is missing upstream; `remove` is obsolete but owned. Unmanaged-only entries are informational and never removed by resync. A failed comparison is not a clean report. Resync acts on recorded zones, including pending removals. Malformed cursors return `422`. A changed report invalidates its cursor (`409`); restart drift or preview from the first page.

A missing zone returns `404` for zone drift and normally for zone resync. If ownership remains but no groups are attached, zone resync clears that ownership and returns `200` without writing to PowerDNS. A multi-zone scan stops with `409` naming the missing zone. An incomplete comparison due to an upstream error or the scan deadline returns `503`. Update and resync failures include `errors` for operator details alongside any `progress`.

A confirmed update saves the group first. Successful update and resync return `applied`, `unchanged` and `unattempted` arrays. A partial error includes `progress`, for example `{"applied":["a."],"unchanged":[],"failed":"b.","unattempted":["c."]}`. `unknown` replaces `failed` for an uncertain write. Never replay a failed request automatically.

## TSIG keys and transfer keys

DANS can manage PowerDNS TSIG keys and the keys each zone allows for outbound zone transfers (`TSIG-ALLOW-AXFR`). Whether it does is a deployment-wide **TSIG mode**, stored in the database and shared by every API instance. Every route below is operator-only. The key and transfer-key routes sit under `/api/v1/dans/servers/localhost`, and any other `server_id` returns `422`.

- **Off** (the default after the upgrade): the PowerDNS-compatible TSIG and metadata routes work as before, and every DANS TSIG route except the mode routes returns `409` with no upstream request and no state change:

  ```json
  {"error":"conflict","errors":["managed TSIG mode is disabled"]}
  ```

- **On**: DANS stores each managed key, its secret, its description, and its zone attachments in PostgreSQL, and pushes each change to PowerDNS once. PowerDNS-compatible TSIG writes are rejected (see [Compatibility routes](#compatibility-routes)). Secrets are stored in plaintext, so database backups and restore copies hold live transfer secrets from the first enable on. Turning the mode off keeps the rows, secrets included, until the next enable deletes them; see [ADR-0015](adr/0015-store-tsig-secrets-in-managed-mode.md).

A request uses the mode read with its authorization snapshot. Every managed change also re-reads the mode under the TSIG locks, so a change that starts after the mode was turned off still returns `409`.

### TSIG mode

| Method and path | Success | Purpose |
| --- | --- | --- |
| `GET /api/v1/dans/tsig-mode` | `200` | The current mode. |
| `POST /api/v1/dans/tsig-mode/enable` | `200` | Turn the mode on. |
| `POST /api/v1/dans/tsig-mode/disable` | `200` | Turn the mode off. |

The mode body is `{mode, epoch, enable_allowed, changed_by, changed_at}`; the switch routes add `changed`, which is `false` when the mode already had the requested value. `enable_allowed` reports whether the instance that answered may turn the mode on: enabling returns `403` unless its `feature_mode_allowed` setting is `true` (see [feature modes](cli.md#feature-modes)), the one setting that allows turning on any feature mode. The setting only allows enabling. An instance with it off still follows a mode that is already on, and disabling is always allowed, so set the same value on every instance.

Enabling starts a new epoch: in one transaction DANS sets the mode on, increments `epoch`, and deletes managed keys and attachments recorded under earlier epochs. Disabling keeps those rows, but they are never read again; the next enable clears them. Both switches are audited as `dans.tsig_mode.enable` and `dans.tsig_mode.disable`. A switch holds the TSIG mode lock exclusively, so it waits for managed changes in progress and blocks new ones until it commits. If it cannot take the lock within `database_lock_timeout`, it returns `503` with `a TSIG change is in progress; retry later`.

### Routes while the mode is on

A key is addressed by its PowerDNS key ID or its name. PowerDNS escapes key-name octets other than letters, digits, and hyphens inside a label as `=XX` with uppercase hex, so the key `my_key` has ID `my=5Fkey.`. A route accepts the listed ID, with either hex case, or the plain name with or without the trailing dot, and matches case-insensitively, so `my=5Fkey.`, `my=5fkey.`, `MY_KEY`, and `my_key.` name the same key. Every `id` DANS reports is the escaped ID of the lowercase name, with uppercase hex and a trailing dot. Address keys named `drift` or `resync` with the trailing dot (`drift.`), because `/tsig-keys/drift` and `/tsig-keys/resync` are the drift and resync routes.

| Method and path | Success | Purpose |
| --- | --- | --- |
| `GET /tsig-keys` | `200` | Paginated managed and unmanaged keys. |
| `POST /tsig-keys` | `201` | Create a managed key. |
| `GET /tsig-keys/{tsig_key_id}` | `200` | One key, without its secret. |
| `PUT /tsig-keys/{tsig_key_id}/description` | `200` | Change a managed key's description. |
| `POST /tsig-keys/{tsig_key_id}/rotate` | `200` | Replace a managed key's secret. |
| `POST /tsig-keys/{tsig_key_id}/reveal` | `200` | Audited read of a managed key's secret. |
| `GET /tsig-keys/{tsig_key_id}/usage` | `200` | Zones whose transfer keys list the key. |
| `DELETE /tsig-keys/{tsig_key_id}` | `200` | Detach the key from every zone, then delete it. |
| `GET /tsig-keys/drift` | `200` | Differences between DANS and PowerDNS for every key and attachment. |
| `POST /tsig-keys/resync` | `200` | Push every managed difference. |
| `GET /zones/{zone_id}/transfer-keys` | `200` | The zone's live `TSIG-ALLOW-AXFR` values. |
| `PUT /zones/{zone_id}/transfer-keys/{tsig_key_id}` | `200` | Attach a managed key to the zone. |
| `DELETE /zones/{zone_id}/transfer-keys/{tsig_key_id}` | `200` | Detach a key from the zone. |
| `GET /zones/{zone_id}/transfer-keys/drift` | `200` | Differences for one zone's attachments. |
| `POST /zones/{zone_id}/transfer-keys/resync` | `200` | Push one zone's managed differences. |

Errors use the usual DANS error body. In addition to the shared `401`, `403`, and `413`/`429` responses, these routes return:

- `409` while the mode is off, when the mode was turned off and on again while the request waited for its locks (`managed TSIG mode was switched during the request; retry`, with nothing sent), and for the conflicts described below;
- `422` for a request that breaks the rules below (no upstream request is sent);
- `404` for an unknown key or zone;
- `502` when PowerDNS rejects a request or answers with an unreadable response;
- `504` when the outcome of an upstream write is unknown, because the PowerDNS deadline expired or the connection failed after the request was sent, or when DANS cannot confirm whether it stored a change;
- `503` when a required audit record cannot be written, a read is incomplete, or the TSIG locks are busy. The failing step's upstream write was never sent; only a deletion or resync can have applied earlier steps, which its progress body lists.

A `502` therefore means the failed upstream write was not applied, and a `504` means it may have been. When PowerDNS rejects a write but DANS cannot store the outcome that undoes its records, the response is `504` with `PowerDNS rejected the change, but DANS could not undo its stored change; inspect drift before another change`, because the records no longer match PowerDNS.

When the database connection fails while DANS commits a change, before anything is sent to PowerDNS, DANS cannot tell whether the change was stored. The response is `504` with `DANS could not confirm whether it stored this change; nothing was sent to PowerDNS. Check the current state and TSIG drift before another change`. A commit the database reports as rolled back is a definite `503`.

A PowerDNS rejection is always reported as `PowerDNS returned status N` (as `404`, `409`, `422`, or `502`); DANS does not relay its body, which may echo request content.

Each change takes its locks, records its managed rows with an audit intent, sends one upstream request, and records the outcome. A definite upstream failure removes or reverts the rows in the outcome transaction. An unknown outcome (`504`) keeps them, so the database still holds the intended state, and the difference appears as drift until a resync applies it. DANS never retries an upstream write.

### Keys

`GET /tsig-keys` merges the managed keys of the current epoch with the live PowerDNS key list. It accepts `limit` (default 100, at most 500), `cursor`, and `name_prefix`. Items are sorted by key ID. `name_prefix` matches the start of the key name literally and case-insensitively, and pagination applies after filtering. A cursor is bound to its `name_prefix`; reusing it with another prefix or altering it returns `422`. Each item has one of two statuses:

- `managed`: DANS stores the key. It is listed even when PowerDNS no longer has it; drift reports that case.
- `unmanaged`: the key exists only in PowerDNS, for example because it was created before the mode was turned on. Its description and audit fields are `null`.

No route returns a secret except create, rotate, and reveal.

```http
GET /api/v1/dans/servers/localhost/tsig-keys?limit=2
```

```json
{"items":[{"algorithm":"hmac-sha512","created_at":null,"created_by":null,"description":null,"id":"legacy-key.","name":"legacy-key","status":"unmanaged","updated_at":null,"updated_by":null},{"algorithm":"hmac-sha256","created_at":"2026-03-01T12:00:00Z","created_by":"00000000-0000-4000-8000-000000000010","description":"Secondary transfers","id":"xfr-key.","name":"xfr-key","status":"managed","updated_at":"2026-03-01T12:00:00Z","updated_by":"00000000-0000-4000-8000-000000000010"}],"next_cursor":null}
```

`POST /tsig-keys` takes `name`, `description`, and optional `algorithm` and `secret`:

- `name` is a DNS name whose labels contain only letters, digits, `-`, and `_`.
- `algorithm` is `hmac-sha256` (the default), `hmac-sha384`, or `hmac-sha512`. Older algorithms such as `hmac-md5`, `hmac-sha1`, and `hmac-sha224` are refused with `422`.
- `secret` is optional strict Base64. When it is omitted, DANS generates 32, 48, or 64 random bytes for SHA-256, SHA-384, or SHA-512.
- `description` is 1 to 1024 UTF-8 characters and must not contain NUL (U+0000).

A name already used by a managed key returns `409` with `a managed TSIG key with this name exists`; a name used by an unmanaged PowerDNS key returns `409` with `an unmanaged TSIG key with this name exists in PowerDNS`. Otherwise DANS stores the key with a `dans.tsig_key.create` intent and sends one `POST /tsigkeys` with the stored secret. The intent's request digest covers only the name, algorithm, description, and whether a secret was supplied. The secret appears only in this response, which carries `Cache-Control: no-store`:

```http
POST /api/v1/dans/servers/localhost/tsig-keys
Content-Type: application/json

{"name":"xfr-key","description":"Secondary transfers"}
```

```json
{"algorithm":"hmac-sha256","description":"Secondary transfers","id":"xfr-key.","name":"xfr-key","secret":"BASE64_SECRET"}
```

`PUT /tsig-keys/{tsig_key_id}/description` with `{"description":"..."}` changes a managed key's description without an upstream request, audited as `dans.tsig_key_description.update`. An unmanaged key returns `404`.

`POST /tsig-keys/{tsig_key_id}/rotate` takes an optional body `{"secret":"..."}`; without a secret, DANS generates one for the key's algorithm. It stores the new secret with a `dans.tsig_key.rotate` intent, sends one `PUT /tsigkeys/{id}`, and returns `{id, name, algorithm, secret}` once. Secondaries that use the key fail transfers until they receive the new secret. An unmanaged key returns `404`.

`POST /tsig-keys/{tsig_key_id}/reveal` checks that the key is managed and commits a `dans.tsig_key.reveal` audit event, in one transaction, before it reads the stored secret, and returns `{id, name, algorithm, secret}` with `Cache-Control: no-store`. If the audit event cannot be committed, DANS returns `503` and does not read the secret. An unmanaged or unknown key returns `404` without an audit event; an unmanaged key's secret is readable only through the PowerDNS-compatible `GET /tsigkeys/{id}`, which is not audited as a reveal. No audit event, digest, or log line contains a secret.

### Transfer keys

`GET /zones/{zone_id}/transfer-keys` reads the zone's `TSIG-ALLOW-AXFR` metadata live. A missing kind is an empty list. Each value is reported exactly as stored, with one of three statuses:

- `managed`: the value names a managed key that DANS attached to this zone.
- `unmanaged`: any other value, including one naming an existing key that DANS did not attach. `key_id`, `name`, and `algorithm` are filled when the value names a current key.
- `missing_upstream`: an attachment DANS recorded that PowerDNS no longer lists. It follows the live values.

`detach_id` is the key ID that detaches exactly that value: the value read literally as a key name, then escaped. The value `my=5Fkey` has the detach ID `my=3D5fkey.`, so detaching it never removes the key `my_key`, whose ID `my=5Fkey.` differs. A value that is not a valid key name has a `null` `detach_id` and cannot be detached through DANS. A metadata response that does not name `TSIG-ALLOW-AXFR` with an array of string values is an upstream error (`502`).

`PUT /zones/{zone_id}/transfer-keys/{tsig_key_id}` attaches a managed key. It records the attachment, re-reads the metadata, and adds the key's name while keeping every other value. Values are compared ignoring case and the trailing dot. The root zone takes managed keys like any other zone; its zone ID is `=2E`. When PowerDNS already lists the key, DANS only records the attachment, audited as the management event `dans.zone_transfer_key.record`. Otherwise it records a `dans.zone_transfer_key.attach` intent targeting the zone, with the key ID in its details, and sends one metadata `PUT`:

```http
PUT /api/v1/dans/servers/localhost/zones/a.example./transfer-keys/XFR-KEY
```

```json
{"items":[{"algorithm":null,"description":null,"detach_id":"ghost-key.","key_id":null,"name":null,"status":"unmanaged","value":"Ghost-Key."},{"algorithm":"hmac-sha256","description":"Secondary transfers","detach_id":"xfr-key.","key_id":"xfr-key.","name":"xfr-key","status":"managed","value":"xfr-key"}],"zone_id":"a.example."}
```

Only managed keys can be attached:

```json
{"error":"conflict","errors":["only managed TSIG keys can be attached"]}
```

`DELETE` on the same path detaches a managed or unmanaged value the same way, with a `dans.zone_transfer_key.detach` intent and one metadata `PUT`, or one metadata `DELETE` when the list becomes empty. It does not require the key to exist, so values naming deleted keys can be cleaned up. Detaching a recorded attachment that PowerDNS no longer lists, or whose zone is gone, only removes the record, audited as the management event `dans.zone_transfer_key.forget`. When nothing changes, both routes return `200` without a write. Both return the resulting list.

Recorded attachments end with their zone. When DANS deletes a zone, through `DELETE /api/v1/servers/{server_id}/zones/{zone_id}` or a deletion retry, it forgets the zone's recorded attachments in the transaction that records the deletion. When DANS creates a zone, it forgets any attachments still recorded under that name, including those of a zone DANS created earlier and that was then deleted directly in PowerDNS, whose binding is still active. Both wait for a transfer-key change in progress on the zone (see [Locks](#locks)), and each zone that had attachments gets one `dans.zone_transfer_key.forget` management event with the reason `zone_deleted` or `zone_created` and the number of attachments. A resync therefore never pushes an earlier zone's keys to a new zone with the same name. DANS reads a zone's name literally and decodes only its zone ID, so creating or deleting the zone `my=5fzone.example.` never forgets or locks the attachments of `my_zone.example.`. Rebinding a zone that outlived a failed deletion keeps the attachments recorded since that deletion. DANS does not see a zone deleted or recreated directly in PowerDNS: its attachments stay recorded, show as `missing_upstream` in drift, and a resync restores them to the replacement zone. Detach the key from that zone, or create the zone through DANS, to forget them.

### Usage and deletion

`GET /tsig-keys/{tsig_key_id}/usage` and `DELETE /tsig-keys/{tsig_key_id}` share one reference scan. It lists the current zones from PowerDNS, then reads each zone's `TSIG-ALLOW-AXFR`, at most 8 reads at a time within the request deadline. A zone count of N costs N + 1 upstream reads, about 401 at the 400-zone capacity target. The scan fails closed: a malformed key or zone list, a failed or malformed zone read, or an expired deadline returns `503` instead of an incomplete answer:

```json
{"error":"service unavailable","errors":["the zone reference scan did not complete; retry later"]}
```

```http
GET /api/v1/dans/servers/localhost/tsig-keys/xfr-key./usage
```

```json
{"id":"xfr-key.","name":"xfr-key","zones":[{"id":"a.example.","name":"a.example."}]}
```

`DELETE` accepts managed and unmanaged keys. It detaches the key from every zone that lists it, one audited `dans.zone_transfer_key.detach` write per zone, then records a `dans.tsig_key.delete` intent and sends one `DELETE /tsigkeys/{id}`. PowerDNS answering `404` counts as deleted. A managed key's rows are removed with the outcome; an unmanaged key leaves no rows. On success it returns `200` with the detached zones:

```http
DELETE /api/v1/dans/servers/localhost/tsig-keys/xfr-key.
```

```json
{"detached":[{"id":"a.example.","name":"a.example."}],"id":"xfr-key.","name":"xfr-key","status":"managed"}
```

The deletion stops at the first failure and does not retry. Once an upstream write was attempted or a zone was detached, it returns `{error, detached, failed}`: `502` after a definite failure and `504` when the outcome is unknown. After a zone was detached, a step refused before its write is sent also returns this body: `409` for a conflict, and `503` when a zone read or an audit record fails. `detached` lists the zones already detached, and `failed` lists the zone that failed (empty when the key deletion itself failed). After a `409`, `502`, or `503`, the key stays in place. After a `504` with a failed zone, the key stays in place and that zone's detach may or may not have applied; with `failed` empty, the key may or may not have been deleted. Inspect live state before repeating the delete, which continues from there. If a zone starts listing or recording the key while the deletion waits for its locks, it returns `409` with `the key was attached to another zone meanwhile; retry`. A failure before any progress uses the usual error body. The OpenAPI schema `TSIGKeyDeleteFailed` covers both forms: `error` is always present, and `detached` and `failed` only after progress.

### Drift and resync

`GET /tsig-keys/drift` compares every managed key and attachment of the current epoch with live PowerDNS, reading each managed key that PowerDNS lists (one `GET /tsigkeys/{id}` per key) and the `TSIG-ALLOW-AXFR` metadata of every current zone, the root zone included, so it also reports unmanaged values in zones without a recorded attachment. Resync reads only the zones with a recorded attachment, because it never changes unmanaged values. `GET /zones/{zone_id}/transfer-keys/drift` does the same for one zone's attachments and the keys they name. The report is a flat `items` list. Each item has a `kind` (`key` or `attachment`), a `status`, and the nullable fields `key_id`, `key_name`, `algorithm`, `upstream_algorithm`, `zone_id`, `zone_name`, and `value`:

| `status` | `kind` | Meaning |
| --- | --- | --- |
| `missing_upstream` | `key` | A managed key PowerDNS does not have. |
| `algorithm_mismatch` | `key` | PowerDNS has another algorithm, given in `upstream_algorithm`. |
| `secret_mismatch` | `key` | PowerDNS has another secret. Neither secret is reported. |
| `missing_upstream` | `attachment` | A managed attachment PowerDNS does not list. |
| `unmanaged` | `key` | A PowerDNS key DANS does not manage (all-keys report only). |
| `unmanaged` | `attachment` | A live value that is not a managed attachment of the zones read. |

Any failed read makes the whole report fail with `503` (`the drift read did not complete; retry later`) rather than look clean. Drift never changes anything. After removing `xfr-key` directly from PowerDNS:

```http
GET /api/v1/dans/servers/localhost/tsig-keys/drift
```

```json
{"items":[{"algorithm":"hmac-sha256","key_id":"xfr-key.","key_name":"xfr-key","kind":"key","status":"missing_upstream","upstream_algorithm":null,"value":null,"zone_id":null,"zone_name":null},{"algorithm":"hmac-sha512","key_id":"legacy-key.","key_name":"legacy-key","kind":"key","status":"unmanaged","upstream_algorithm":null,"value":null,"zone_id":null,"zone_name":null},{"algorithm":null,"key_id":"ghost-key.","key_name":"ghost-key","kind":"attachment","status":"unmanaged","upstream_algorithm":null,"value":"Ghost-Key.","zone_id":"a.example.","zone_name":"a.example"}]}
```

`POST /tsig-keys/resync` and `POST /zones/{zone_id}/transfer-keys/resync` take the mode lock in shared form plus the key and zone locks they need, read drift again, and push only the managed differences, keys before attachments, one audited request each: a key missing upstream is created and a mismatched key is replaced with the stored algorithm and secret (`dans.tsig_key.resync`), and a missing attachment is merged into the zone's values (`dans.zone_transfer_key.resync`). Resync never removes or changes an unmanaged key or value, and DANS never resyncs on its own. The result is `{applied, failed, error}` with drift items:

```http
POST /api/v1/dans/servers/localhost/tsig-keys/resync
```

```json
{"applied":[{"algorithm":"hmac-sha256","key_id":"xfr-key.","key_name":"xfr-key","kind":"key","status":"missing_upstream","upstream_algorithm":null,"value":null,"zone_id":null,"zone_name":null}],"error":null,"failed":[]}
```

With nothing to apply, `applied` is empty. Resync stops at the first failure and does not retry: once a push was attempted, it returns the same body with the failed item in `failed` and a description in `error`, as `502` after a definite failure or `504` when the outcome is unknown. After a push was applied, a later item refused before its push is sent returns the same body, as `409` for a conflict or `503` when its audit record cannot be stored. A failure before any push uses the usual error body. A managed attachment whose zone no longer exists in PowerDNS cannot be restored: resync stops at it with a `409` naming the zone, in the usual error body when it is the first item and otherwise in `failed`. Detach the key from that zone to remove the record. The OpenAPI schema `TSIGResyncFailed` covers every stopped resync: `error` is always present, and `applied` and `failed` only after a push was attempted or applied.

### Locks

DANS serializes its own TSIG changes across every API instance with PostgreSQL advisory locks. Every managed change first takes the TSIG mode lock in shared form, then its key locks, then its zone locks. An attach or detach holds the key and the zone, a delete holds the key, every zone that lists it, and every zone that records an attachment of it (a rejected deletion restores those attachments), and create, rotate, and description changes hold the key. Two DANS detaches from one zone therefore both apply, and a delete never races a DANS attach of the same key. A change that cannot take its locks within `database_lock_timeout` (2 seconds by default) returns `503` and sends no upstream request:

```json
{"error":"service unavailable","errors":["another TSIG change is in progress; retry later"]}
```

The locks do not cover writes made directly to PowerDNS. Those show up as drift.

Zone creation and deletion through DANS (`POST /api/v1/servers/{server_id}/zones`, `DELETE /api/v1/servers/{server_id}/zones/{zone_id}`, and a deletion retry) hold the zone's TSIG lock, without the mode lock, from before the PowerDNS request until its outcome is recorded. A transfer-key change on the zone waits for them: an attach during a creation stays managed, and an attach during a deletion then finds the zone gone. They take the zone lock before any zone binding lock, and make their intent, binding, and outcome writes on the database connection that holds it, so each needs one connection from the request pool. When the zone lock is not free within `database_lock_timeout`, they return `503` and send nothing to PowerDNS:

```json
{"error":"service unavailable","errors":["a transfer-key change on this zone is in progress; retry later"]}
```

### Compatibility routes

While the mode is off, the PowerDNS-compatible `/api/v1/servers/localhost/tsigkeys` and zone metadata routes keep their operator-only class, PowerDNS validation, raw response bodies, and `powerdns.tsig_key.*` and `powerdns.metadata.*` audit actions.

While the mode is on, DANS rejects these writes with `409` before recording an intent or contacting PowerDNS, and the error names the DANS route to use (for example `managed TSIG mode is on; use POST /api/v1/dans/servers/localhost/tsig-keys`):

- `POST /tsigkeys`, and `PUT` and `DELETE /tsigkeys/{id}`;
- `POST /zones/{zone_id}/metadata` whose body names the `TSIG-ALLOW-AXFR` kind (in any letter case), and `PUT` and `DELETE /zones/{zone_id}/metadata/TSIG-ALLOW-AXFR`;
- `POST /zones` with a non-empty `master_tsig_key_ids`. Create the zone without it, then attach keys through DANS;
- `PUT /zones/{zone_id}` with any `master_tsig_key_ids` other than `null`. PowerDNS replaces the zone's `TSIG-ALLOW-AXFR` with that value, so even an empty list clears it. Update the zone without the member, then attach or detach keys through DANS.

Each rejection is audited as `dans.powerdns_tsig_write.rejected`; if that audit record cannot be written, the write is still rejected and the instance reports the audit failure. Reads pass through, including `GET /tsigkeys/{id}`, which returns the secret. Other metadata kinds, `AXFR-MASTER-TSIG`, `slave_tsig_key_ids`, and `PUT /zones/{zone_id}` without `master_tsig_key_ids` pass through with their usual audit. Writes made directly to PowerDNS or with `pdnsutil` bypass DANS; see [the TSIG runbook](operations/runbooks.md#tsig-keys-and-direct-powerdns-writes).
