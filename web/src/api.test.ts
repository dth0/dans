import test from "node:test";
import assert from "node:assert/strict";
import {
  request,
  APIError,
  queryPath,
  tsigKeysPath,
  createTSIGKey,
  putTSIGKeyDescription,
  deleteTSIGKeyDescription,
  revealTSIGKey,
  getTSIGKeyUsage,
  deleteTSIGKey,
  listZoneTransferKeys,
  attachZoneTransferKey,
  detachZoneTransferKey,
} from "./api.ts";

test("TSIG list paths carry the encoded name prefix and cursor", () => {
  const page = (name_prefix: string, cursor: string) =>
    new URL(
      "/api/v1" +
        queryPath(queryPath(tsigKeysPath, { name_prefix }), {
          limit: "100",
          cursor,
        }),
      "https://example.test",
    );
  const url = page("MiX_% ?#", "opaque+/=");
  assert.equal(url.pathname, "/api/v1/dans/servers/localhost/tsig-keys");
  assert.deepEqual(
    [...url.searchParams],
    [
      ["name_prefix", "MiX_% ?#"],
      ["limit", "100"],
      ["cursor", "opaque+/="],
    ],
  );
  assert.deepEqual([...page("", "").searchParams], [["limit", "100"]]);
});

test("TSIG clients encode every key and zone path and send only intended mutations", async () => {
  const original = globalThis.fetch;
  const calls: { url: string; method: string; body: unknown }[] = [];
  globalThis.fetch = async (url, init) => {
    calls.push({
      url: String(url),
      method: init?.method || "GET",
      body: init?.body ? JSON.parse(String(init.body)) : null,
    });
    return Response.json({ items: [], next_cursor: null });
  };
  try {
    const key = "Key/with ?#.",
      zone = "zone/ ?#.";
    const base = "/api/v1/dans/servers/localhost/tsig-keys";
    const path = base + "/" + encodeURIComponent(key);
    const transfer =
      "/api/v1/dans/servers/localhost/zones/" +
      encodeURIComponent(zone) +
      "/transfer-keys";
    await createTSIGKey({ name: "key", description: "Transfers" });
    await putTSIGKeyDescription(key, "Updated");
    await deleteTSIGKeyDescription(key);
    await revealTSIGKey(key);
    await getTSIGKeyUsage(key);
    await deleteTSIGKey(key);
    await listZoneTransferKeys(zone);
    await attachZoneTransferKey(zone, key);
    await detachZoneTransferKey(zone, key);
    assert.deepEqual(calls, [
      {
        url: base,
        method: "POST",
        body: { name: "key", description: "Transfers" },
      },
      {
        url: path + "/description",
        method: "PUT",
        body: { description: "Updated" },
      },
      { url: path + "/description", method: "DELETE", body: null },
      { url: path + "/reveal", method: "POST", body: null },
      { url: path + "/usage", method: "GET", body: null },
      { url: path, method: "DELETE", body: null },
      { url: transfer, method: "GET", body: null },
      {
        url: transfer + "/" + encodeURIComponent(key),
        method: "PUT",
        body: null,
      },
      {
        url: transfer + "/" + encodeURIComponent(key),
        method: "DELETE",
        body: null,
      },
    ]);
  } finally {
    globalThis.fetch = original;
  }
});

test("TSIG refusal references and errors survive mapping; uncertain writes never replay", async () => {
  const original = globalThis.fetch;
  let calls = 0;
  try {
    const zones = [
      { id: "one.", name: "one." },
      { id: "two.", name: "two." },
    ];
    globalThis.fetch = async () => {
      calls++;
      return Response.json(
        { error: "Key referenced", errors: ["detach first"], zones },
        { status: 409 },
      );
    };
    await assert.rejects(deleteTSIGKey("key."), (error) => {
      assert.ok(error instanceof APIError);
      assert.equal(error.message, "Key referenced — detach first");
      assert.deepEqual(error.zones, zones);
      assert.equal(error.uncertain, false);
      return true;
    });
    assert.equal(calls, 1);
    globalThis.fetch = async () => {
      calls++;
      return Response.json({ error: "incomplete scan" }, { status: 503 });
    };
    await assert.rejects(
      getTSIGKeyUsage("key."),
      (error) =>
        error instanceof APIError && !error.uncertain && error.status === 503,
    );
    globalThis.fetch = async () => {
      calls++;
      throw new TypeError("lost response");
    };
    await assert.rejects(
      createTSIGKey({ name: "key", description: "Transfer" }),
      (error) => error instanceof APIError && error.uncertain,
    );
    await assert.rejects(
      attachZoneTransferKey("zone.", "key."),
      (error) => error instanceof APIError && error.uncertain,
    );
    assert.equal(calls, 4);
  } finally {
    globalThis.fetch = original;
  }
});
test("a key deletion refused with a DANS 503 body is definite; other 503s stay unknown", async () => {
  const original = globalThis.fetch;
  let calls = 0;
  const detail = "the zone reference scan did not complete; retry later";
  try {
    globalThis.fetch = async () => {
      calls++;
      return Response.json({ error: detail }, { status: 503 });
    };
    await assert.rejects(deleteTSIGKey("key."), (error) => {
      assert.ok(error instanceof APIError);
      assert.equal(error.status, 503);
      assert.equal(error.uncertain, false);
      assert.equal(error.message, detail);
      return true;
    });
    await assert.rejects(
      createTSIGKey({ name: "key.", description: "Transfers" }),
      (error) => error instanceof APIError && error.uncertain,
    );
    await assert.rejects(
      request("/zones/example.org.", { method: "PATCH", body: "{}" }),
      (error) => error instanceof APIError && error.uncertain,
    );
    globalThis.fetch = async () => {
      calls++;
      return new Response("Service Unavailable", { status: 503 });
    };
    await assert.rejects(
      deleteTSIGKey("key."),
      (error) =>
        error instanceof APIError && error.uncertain && error.status === 503,
    );
    assert.equal(calls, 4);
  } finally {
    globalThis.fetch = original;
  }
});
test("same-origin reads carry cookies without token headers or automatic retry", async () => {
  const original = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = async (url, init) => {
    calls++;
    assert.equal(url, "/api/v1/dans/me");
    assert.equal(init?.credentials, "same-origin");
    assert.equal(new Headers(init?.headers).has("X-API-Key"), false);
    return Response.json({ id: "user" });
  };
  try {
    assert.deepEqual(await request("/dans/me"), { id: "user" });
    assert.equal(calls, 1);
  } finally {
    globalThis.fetch = original;
  }
});
test("lost mutation responses remain unknown and are never retried", async () => {
  const original = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = async () => {
    calls++;
    throw new TypeError("network error");
  };
  try {
    await assert.rejects(
      request("/zones", { method: "PATCH", body: "{}" }),
      (error) => error instanceof APIError && error.uncertain,
    );
    assert.equal(calls, 1);
  } finally {
    globalThis.fetch = original;
  }
});
test("authoritative rejection preserves details; confirmed successful status survives an invalid optional body", async () => {
  const original = globalThis.fetch;
  try {
    globalThis.fetch = async () =>
      Response.json({ error: "forbidden" }, { status: 403 });
    await assert.rejects(
      request("/zones", { method: "PATCH" }),
      (error) =>
        error instanceof APIError && !error.uncertain && error.status === 403,
    );
    globalThis.fetch = async () => new Response("broken", { status: 201 });
    assert.equal(await request("/zones", { method: "POST" }), undefined);
  } finally {
    globalThis.fetch = original;
  }
});
test("rate-limit refusals explain the wait or the capacity and are never retried", async () => {
  const original = globalThis.fetch;
  let calls = 0;
  try {
    globalThis.fetch = async () => {
      calls++;
      return Response.json(
        { error: "Rate exceeded", errors: ["bucket: changes"] },
        {
          status: 429,
          headers: { "Retry-After": "3", "X-DANS-RateLimit-Bucket": "changes" },
        },
      );
    };
    await assert.rejects(
      request("/servers/localhost/zones/example.org.", {
        method: "PATCH",
        body: "{}",
      }),
      (error) =>
        error instanceof APIError &&
        !error.uncertain &&
        error.status === 429 &&
        error.retryAfter === 3 &&
        error.message.includes("changes") &&
        error.message.includes("Wait 3 seconds") &&
        error.message.includes("not applied"),
    );
    assert.equal(calls, 1);

    globalThis.fetch = async () =>
      Response.json(
        {
          error: "request cost exceeds rate-limit capacity",
          errors: ["bucket: changes", "cost: 60", "capacity: 50"],
        },
        { status: 413, headers: { "X-DANS-RateLimit-Bucket": "changes" } },
      );
    await assert.rejects(
      request("/servers/localhost/zones/example.org.", {
        method: "PATCH",
        body: "{}",
      }),
      (error) =>
        error instanceof APIError &&
        error.status === 413 &&
        error.retryAfter === undefined &&
        error.message.includes("cost 60, capacity 50") &&
        error.message.includes("Split it"),
    );

    globalThis.fetch = async () =>
      Response.json({ error: "request body too large" }, { status: 413 });
    await assert.rejects(
      request("/zones", { method: "PATCH", body: "{}" }),
      (error) =>
        error instanceof APIError && error.message === "request body too large",
    );
  } finally {
    globalThis.fetch = original;
  }
});
