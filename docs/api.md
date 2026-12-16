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

## TSIG keys and transfer keys

DANS operators can manage PowerDNS TSIG keys and the keys each zone allows for outbound zone transfers. Every route below is operator-only and sits under `/api/v1/dans/servers/localhost`; any other `server_id` returns `422`. PowerDNS stays the source of truth: DANS stores only an optional description per key and reads keys and transfer-key metadata live on every request. It never stores a secret.

A key is addressed by its PowerDNS key ID or its name. PowerDNS escapes key-name octets other than letters, digits, and hyphens inside a label as `=XX` with uppercase hex, so the key `my_key` has ID `my=5Fkey.`. A route accepts the listed ID, with either hex case, or the plain name with or without the trailing dot, and matches case-insensitively, so `my=5Fkey.`, `my=5fkey.`, `MY_KEY`, and `my_key.` name the same key. Every `id` DANS reports is the escaped ID of the lowercase name, with uppercase hex and a trailing dot.

| Method and path | Success | Purpose |
| --- | --- | --- |
| `GET /tsig-keys` | `200` | Paginated keys and orphaned descriptions. |
| `POST /tsig-keys` | `201` | Create a key upstream and record its description. |
| `GET /tsig-keys/{tsig_key_id}` | `200` | One key or orphaned description, without its secret. |
| `PUT /tsig-keys/{tsig_key_id}/description` | `200` | Describe a current key, including one created outside DANS. |
| `DELETE /tsig-keys/{tsig_key_id}/description` | `204` | Remove an orphaned description. |
| `POST /tsig-keys/{tsig_key_id}/reveal` | `200` | Audited read of the key's secret. |
| `GET /tsig-keys/{tsig_key_id}/usage` | `200` | Zones whose transfer keys reference the key. |
| `DELETE /tsig-keys/{tsig_key_id}` | `204` | Reference-guarded key deletion. |
| `GET /zones/{zone_id}/transfer-keys` | `200` | The zone's live `TSIG-ALLOW-AXFR` values. |
| `PUT /zones/{zone_id}/transfer-keys/{tsig_key_id}` | `200` | Attach a key to the zone. |
| `DELETE /zones/{zone_id}/transfer-keys/{tsig_key_id}` | `200` | Detach a key from the zone. |

Errors use the usual DANS error body. In addition to the shared `401`, `403`, and `413`/`429` responses, these routes return `422` for a request that breaks the rules below (no upstream request is sent), `404` for an unknown key, description, or zone, `502` when PowerDNS otherwise rejects a request or answers with an unreadable response, `504` when the PowerDNS deadline expires, and `503` when a required audit record cannot be written or a reference scan is incomplete. `422`, `404`, and `409` can also relay a PowerDNS rejection of a forwarded request; that response carries `PowerDNS returned status N`, and the upstream attempt is audited. A PowerDNS rejection is always reported as `PowerDNS returned status N`; DANS does not relay its body, which may echo request content.

### Listing

`GET /tsig-keys` accepts `limit` (default 100, at most 500), `cursor`, and `name_prefix`. Items are sorted by key ID. `name_prefix` matches the start of the key name literally and case-insensitively, and pagination applies after filtering, so a match beyond the first unfiltered page is still found. A cursor is bound to its `name_prefix`; reusing it with another prefix or altering it returns `422`. Each item has one of three statuses:

- `described`: the key exists in PowerDNS and has a DANS description.
- `undescribed`: the key exists in PowerDNS without a description, for example because it was created through the PowerDNS-compatible route.
- `orphaned`: a description remains but the key no longer exists in PowerDNS. Its `algorithm` is `null`.

```http
GET /api/v1/dans/servers/localhost/tsig-keys?limit=2
```

```json
{"items":[{"algorithm":null,"description":"Removed through PowerDNS","description_created_at":"2026-03-01T12:00:00Z","description_created_by":"00000000-0000-4000-8000-000000000010","description_updated_at":"2026-03-01T12:00:00Z","description_updated_by":"00000000-0000-4000-8000-000000000010","id":"gone-key.","name":"gone-key","status":"orphaned"},{"algorithm":"hmac-sha512","description":null,"description_created_at":null,"description_created_by":null,"description_updated_at":null,"description_updated_by":null,"id":"legacy-key.","name":"legacy-key","status":"undescribed"}],"next_cursor":"Asx6-EB4QsctNUmOIApsZWdhY3kta2V5AA"}
```

### Creating and describing keys

`POST /tsig-keys` takes `name`, `description`, and optional `algorithm` and `secret`:

- `name` is a DNS name whose labels contain only letters, digits, `-`, and `_`.
- `algorithm` is `hmac-sha256` (the default), `hmac-sha384`, or `hmac-sha512`. Older algorithms such as `hmac-md5`, `hmac-sha1`, and `hmac-sha224` are refused with `422`.
- `secret` is optional strict Base64. When it is omitted, PowerDNS generates one.
- `description` is 1 to 1024 UTF-8 characters and must not contain NUL (U+0000), which PostgreSQL cannot store.

DANS records a `dans.tsig_key.create` audit intent, sends one `POST /tsigkeys` upstream, and records the outcome. The intent's request digest covers only the name, algorithm, description, and whether a secret was supplied; it never covers the secret. On success the description is stored in the outcome transaction, replacing any orphaned description for the same key ID. The secret appears only in this response:

```http
POST /api/v1/dans/servers/localhost/tsig-keys
Content-Type: application/json

{"name":"xfr-key","description":"Secondary transfers"}
```

```json
{"algorithm":"hmac-sha256","description":"Secondary transfers","description_recorded":true,"id":"xfr-key.","name":"xfr-key","secret":"BASE64_SECRET"}
```

If PowerDNS reports an existing key with that name, DANS returns `409` and leaves the existing description unchanged. A definite upstream failure changes no description. When the outcome is unknown (a `502` transport failure, a `504`, or an unreadable creation response) DANS writes no description and never resends the request; list the keys before trying again. A key created that way appears as `undescribed`. If PowerDNS created the key but DANS cannot store the outcome, the response is still `201` with the secret, `"description": null`, and `"description_recorded": false`, and the instance reports the audit failure.

`PUT /tsig-keys/{tsig_key_id}/description` with `{"description":"..."}` sets or replaces the description of a key that currently exists upstream; a missing key returns `404` and creates nothing. The first description records its creator, later changes record the updater, and each change is audited as `dans.tsig_key_description.update`. `DELETE /tsig-keys/{tsig_key_id}/description` removes only orphaned descriptions, audited as `dans.tsig_key_description.delete`; removing the description of a current key returns `409`. Neither route writes to PowerDNS.

### Revealing a secret

`POST /tsig-keys/{tsig_key_id}/reveal` commits a `dans.tsig_key.reveal` audit event before it reads the key from PowerDNS, and returns `{id, name, algorithm, secret}` with `Cache-Control: no-store`. If the audit event cannot be committed, DANS returns `503` and does not read the secret. The audit event never contains the secret.

### Transfer keys

`GET /zones/{zone_id}/transfer-keys` reads the zone's `TSIG-ALLOW-AXFR` metadata live. A missing kind is an empty list. Each value is reported exactly as stored and resolved against the current keys; values that match no key are `unresolved`. `detach_id` is the key ID that detaches exactly that value: the value read literally as a key name, then escaped. It equals `key_id` for resolved values. The unresolved value `my=5Fkey` has the detach ID `my=3D5fkey.`, so detaching it never removes the key `my_key`, whose ID `my=5Fkey.` differs. A value that is not a valid key name has a `null` `detach_id` and cannot be detached through DANS. A metadata response that does not name `TSIG-ALLOW-AXFR` with an array of string values is an upstream error (`502`); a `null` value is malformed.

`PUT /zones/{zone_id}/transfer-keys/{tsig_key_id}` checks that the key exists, re-reads the metadata, and adds the key while keeping every other value, including unresolved ones. `DELETE` on the same path removes the key the same way and does not require the key to exist, so references to deleted keys can be cleaned up. Values are key names, not escaped IDs, and are compared ignoring case and the trailing dot, so `my_key` matches the key with ID `my=5Fkey.`. When the list would not change, the route returns `200` without a write. Otherwise DANS records a `dans.zone_transfer_key.attach` or `.detach` intent targeting the zone, with the key ID in its details, and sends one metadata `PUT`, or one metadata `DELETE` when a detach empties the list. Both routes return the resulting list and are never retried:

```http
PUT /api/v1/dans/servers/localhost/zones/a.example./transfer-keys/XFR-KEY
```

```json
{"items":[{"algorithm":null,"description":null,"detach_id":"ghost-key.","key_id":null,"name":null,"status":"unresolved","value":"Ghost-Key."},{"algorithm":"hmac-sha256","description":"Secondary transfers","detach_id":"xfr-key.","key_id":"xfr-key.","name":"xfr-key","status":"resolved","value":"xfr-key"}],"zone_id":"a.example."}
```

Attaching a key that does not exist returns `409` without a metadata write:

```json
{"error":"conflict","errors":["the TSIG key does not exist"]}
```

DANS serializes its own TSIG key, description, and transfer-key changes across every API instance with PostgreSQL advisory locks. An attach holds the key and then the zone, a detach holds the zone, and a delete holds the key from its reference scan through its deletion. Key creation, description changes, and orphan-description removal hold the key from their upstream request through their description write. Two DANS detaches from one zone therefore both apply, a delete never removes a key that a concurrent DANS attach is referencing, and a delete never removes the description of a key recreated through DANS while it ran. A change that cannot take its locks within `database_lock_timeout` (2 seconds by default) returns `503` and sends no upstream request:

```json
{"error":"service unavailable","errors":["another TSIG change is in progress; retry later"]}
```

The locks do not cover the PowerDNS-compatible TSIG and metadata routes or writes made directly to PowerDNS. PowerDNS has no conditional metadata write, so an attach or detach is not atomic with such a write, and the later write wins.

### Usage and guarded deletion

`GET /tsig-keys/{tsig_key_id}/usage` and `DELETE /tsig-keys/{tsig_key_id}` share one reference scan. It lists the current zones from PowerDNS, then reads each zone's `TSIG-ALLOW-AXFR`, at most 8 reads at a time within the request deadline. A zone count of N costs N + 1 upstream reads, about 401 at the 400-zone capacity target, so both routes run only on demand. The scan fails closed: if the key or zone list is not an array or contains `null`, a zone read fails or returns a malformed response (including a `null` metadata value), or the deadline expires, the route returns `503` instead of an incomplete answer:

```json
{"error":"service unavailable","errors":["the zone reference scan did not complete; retry later"]}
```

```http
GET /api/v1/dans/servers/localhost/tsig-keys/xfr-key./usage
```

```json
{"id":"xfr-key.","name":"xfr-key","zones":[{"id":"a.example.","name":"a.example."}]}
```

While any zone references the key, `DELETE` returns `409` listing the zones and sends no deletion:

```json
{"error":"TSIG key is still attached to zones","zones":[{"id":"a.example.","name":"a.example."}]}
```

When no zone references it, DANS records a `dans.tsig_key.delete` intent and sends one `DELETE /tsigkeys/{id}`. A `2xx` or `404` result returns `204` and removes the description in the outcome transaction. Any other result keeps the description and is not retried.

PowerDNS keeps `TSIG-ALLOW-AXFR` values after a key is deleted, and a key recreated with the same name regains transfer access. The guard exists for that reason, but it does not cover keys deleted through the PowerDNS-compatible route, which DANS leaves unchanged; see [the TSIG runbook](operations/runbooks.md#tsig-keys-and-direct-powerdns-writes).

### Compatibility routes

The PowerDNS-compatible `/api/v1/servers/localhost/tsigkeys` and zone metadata routes keep their operator-only class, PowerDNS validation, raw response bodies, and `powerdns.tsig_key.*` and `powerdns.metadata.*` audit actions. Keys and attachments written through them appear in the DANS views above with no reconciliation step.
