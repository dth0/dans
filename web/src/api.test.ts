import test from "node:test";
import assert from "node:assert/strict";
import {
  request,
  sourcesAPI,
  APIError,
  queryPath,
  tsigKeysPath,
  createTSIGKey,
  putTSIGKeyDescription,
  revealTSIGKey,
  getTSIGKeyUsage,
  deleteTSIGKey,
  listZoneTransferKeys,
  attachZoneTransferKey,
  detachZoneTransferKey,
  getTSIGMode,
  switchTSIGMode,
  rotateTSIGKey,
  getTSIGKeyDrift,
  resyncTSIGKeys,
  getZoneTransferKeyDrift,
  resyncZoneTransferKeys,
} from "./api.ts";

test("AXFR client distinguishes refused changes from uncertain outcomes", async () => {
  const original = globalThis.fetch;
  const calls: string[] = [];
  let status = 503;
  globalThis.fetch = async (url) => {
    calls.push(String(url));
    return Response.json(
      { error: "unavailable", errors: ["check drift"] },
      { status },
    );
  };
  const isFailure = (uncertain: boolean) => (e: unknown) =>
    e instanceof APIError &&
    e.status === status &&
    e.uncertain === uncertain &&
    e.message.includes("check drift");
  try {
    await assert.rejects(
      sourcesAPI.attach("one=5F.", "example/group"),
      isFailure(false),
    );
    await assert.rejects(sourcesAPI.switchMode(true), isFailure(true));
    status = 502;
    await assert.rejects(
      sourcesAPI.detach("one=5F.", "example/group"),
      isFailure(false),
    );
    status = 504;
    await assert.rejects(
      sourcesAPI.remove("one=5F.", "entry?"),
      isFailure(true),
    );
    const base = "/api/v1/dans/servers/localhost/zones/one%3D5F./axfr-sources";
    assert.deepEqual(calls, [
      base + "/groups/example%2Fgroup",
      "/api/v1/dans/axfr-mode/enable",
      base + "/groups/example%2Fgroup",
      base + "/unmanaged/entry%3F",
    ]);
  } finally {
    globalThis.fetch = original;
  }
});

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

test("managed TSIG mode, rotate, drift, and resync clients use their routes", async () => {
  const original = globalThis.fetch;
  const calls: { url: string; method: string; body: unknown }[] = [];
  globalThis.fetch = async (url, init) => {
    calls.push({
      url: String(url),
      method: init?.method || "GET",
      body: init?.body ? JSON.parse(String(init.body)) : null,
    });
    return Response.json({ items: [], applied: [], failed: [], error: null });
  };
  try {
    const key = "Key/with ?#.",
      zone = "zone/ ?#.";
    const path =
      "/api/v1/dans/servers/localhost/tsig-keys/" + encodeURIComponent(key);
    const transfer =
      "/api/v1/dans/servers/localhost/zones/" +
      encodeURIComponent(zone) +
      "/transfer-keys";
    await getTSIGMode();
    await switchTSIGMode(true);
    await switchTSIGMode(false);
    await rotateTSIGKey(key);
    await rotateTSIGKey(key, "c2VjcmV0");
    await getTSIGKeyDrift();
    await resyncTSIGKeys();
    await getZoneTransferKeyDrift(zone);
    await resyncZoneTransferKeys(zone);
    assert.deepEqual(calls, [
      { url: "/api/v1/dans/tsig-mode", method: "GET", body: null },
      { url: "/api/v1/dans/tsig-mode/enable", method: "POST", body: null },
      { url: "/api/v1/dans/tsig-mode/disable", method: "POST", body: null },
      { url: path + "/rotate", method: "POST", body: null },
      { url: path + "/rotate", method: "POST", body: { secret: "c2VjcmV0" } },
      {
        url: "/api/v1/dans/servers/localhost/tsig-keys/drift",
        method: "GET",
        body: null,
      },
      {
        url: "/api/v1/dans/servers/localhost/tsig-keys/resync",
        method: "POST",
        body: null,
      },
      { url: transfer + "/drift", method: "GET", body: null },
      { url: transfer + "/resync", method: "POST", body: null },
    ]);
  } finally {
    globalThis.fetch = original;
  }
});

test("partial deletes and resyncs keep their progress; 502 is definite and 504 unknown", async () => {
  const original = globalThis.fetch;
  let calls = 0;
  try {
    const progress = {
      error: "bad gateway: PowerDNS returned status 500",
      detached: [{ id: "one.", name: "one." }],
      failed: [{ id: "two.", name: "two." }],
    };
    let status = 502;
    globalThis.fetch = async () => {
      calls++;
      return Response.json(progress, { status });
    };
    await assert.rejects(deleteTSIGKey("key."), (error) => {
      assert.ok(error instanceof APIError);
      assert.equal(error.status, 502);
      assert.equal(error.uncertain, false);
      assert.deepEqual(error.body, progress);
      return true;
    });
    status = 504;
    await assert.rejects(deleteTSIGKey("key."), (error) => {
      assert.ok(error instanceof APIError);
      assert.equal(error.uncertain, true);
      assert.deepEqual(error.body, progress);
      return true;
    });
    const stopped = {
      applied: [],
      failed: [{ kind: "attachment", status: "missing_upstream" }],
      error: "bad gateway: PowerDNS returned status 500",
    };
    status = 502;
    globalThis.fetch = async () => {
      calls++;
      return Response.json(stopped, { status });
    };
    await assert.rejects(resyncZoneTransferKeys("zone."), (error) => {
      assert.ok(error instanceof APIError);
      assert.equal(error.uncertain, false);
      assert.deepEqual(error.body, stopped);
      return true;
    });
    // A 502 without a DANS body, such as one from a proxy, stays unknown.
    globalThis.fetch = async () => {
      calls++;
      return new Response("Bad Gateway", { status: 502 });
    };
    await assert.rejects(
      resyncTSIGKeys(),
      (error) => error instanceof APIError && error.uncertain,
    );
    // Every managed change reports a definite failure as a 502 and an
    // unknown outcome as a 504; other writes treat any 502 as unknown.
    for (status of [502, 504]) {
      globalThis.fetch = async () => {
        calls++;
        return Response.json(
          { error: "bad gateway", errors: ["PowerDNS returned status 500"] },
          { status },
        );
      };
      for (const change of [
        () => rotateTSIGKey("key."),
        () => createTSIGKey({ name: "key", description: "Transfer" }),
        () => attachZoneTransferKey("zone.", "key."),
      ])
        await assert.rejects(
          change(),
          (error) =>
            error instanceof APIError &&
            error.status === status &&
            error.uncertain === (status === 504),
        );
    }
    await assert.rejects(
      request("/zones/example.org.", { method: "PATCH", body: "{}" }),
      (error) => error instanceof APIError && error.uncertain,
    );
    // An unknown outcome keeps what DANS says to check before another write.
    globalThis.fetch = async () => {
      calls++;
      return Response.json(
        {
          error: "gateway timeout",
          errors: [
            "DANS could not confirm whether it stored this change; nothing was sent to PowerDNS. Check the current state and TSIG drift before another change",
          ],
        },
        { status: 504 },
      );
    };
    await assert.rejects(
      rotateTSIGKey("key."),
      (error) =>
        error instanceof APIError &&
        error.uncertain &&
        error.message ===
          "Outcome unknown. DANS could not confirm whether it stored this change; nothing was sent to PowerDNS. Check the current state and TSIG drift before another change. This request was not retried.",
    );
    assert.equal(calls, 12);
  } finally {
    globalThis.fetch = original;
  }
});

test("a mode switch refused by its gate is definite, and a 503 is uncertain", async () => {
  const original = globalThis.fetch;
  try {
    const gate =
      "this instance's configuration does not allow enabling feature modes (feature_mode_allowed)";
    globalThis.fetch = async () =>
      Response.json({ error: "forbidden", errors: [gate] }, { status: 403 });
    await assert.rejects(switchTSIGMode(true), (error) => {
      assert.ok(error instanceof APIError);
      assert.equal(error.status, 403);
      assert.match(error.message, /feature_mode_allowed/);
      return true;
    });
    globalThis.fetch = async () =>
      Response.json(
        {
          error: "service unavailable",
          errors: ["a TSIG change is in progress; retry later"],
        },
        { status: 503 },
      );
    // A 503 may also report a commit whose acknowledgement was lost.
    await assert.rejects(
      switchTSIGMode(false),
      (error) => error instanceof APIError && error.uncertain,
    );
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
test("a managed TSIG change refused with a DANS 503 body is definite; other 503s stay unknown", async () => {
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
    for (const change of [
      () => createTSIGKey({ name: "key.", description: "Transfers" }),
      () => putTSIGKeyDescription("key.", "Transfers"),
      () => detachZoneTransferKey("zone.", "key."),
      () => revealTSIGKey("key."),
    ])
      await assert.rejects(
        change(),
        (error) =>
          error instanceof APIError &&
          !error.uncertain &&
          error.message === detail,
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
    assert.equal(calls, 7);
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
