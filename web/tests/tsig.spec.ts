import { test, expect, type Page } from "@playwright/test";

const base = "/dans/servers/localhost/tsig-keys";
const zoneBase = "/dans/servers/localhost/zones/";
// Fake secrets that only this fixture uses.
const secret = "dGVzdC1vbmx5LXNlY3JldA==";
const rotated = "cm90YXRlZC10ZXN0LXNlY3JldA==";
const gate =
  "this instance's configuration does not allow enabling feature modes (feature_mode_allowed)";
const key = (id: string, status = "managed") => ({
  id,
  name: id,
  algorithm: status === "managed" ? "hmac-sha256" : "hmac-sha512",
  status,
  description: status === "managed" ? "Secondary transfers" : null,
  created_by: status === "managed" ? "operator" : null,
  created_at: status === "managed" ? "2026-01-01T00:00:00Z" : null,
  updated_by: status === "managed" ? "operator" : null,
  updated_at: status === "managed" ? "2026-01-01T00:00:00Z" : null,
});
const transferValue = (
  value: string,
  status: string,
  detach_id: string | null = value.toLowerCase(),
) => ({
  value,
  status,
  key_id: status === "unmanaged" ? null : detach_id,
  detach_id,
  name: status === "unmanaged" ? null : value,
  algorithm: status === "unmanaged" ? null : "hmac-sha256",
  description: status === "unmanaged" ? null : "Secondary transfers",
});
const driftItem = (
  kind: string,
  status: string,
  fields: Record<string, string | null>,
) => ({
  kind,
  status,
  key_id: null,
  key_name: null,
  algorithm: null,
  upstream_algorithm: null,
  zone_id: null,
  zone_name: null,
  value: null,
  ...fields,
});
async function fixture(
  page: Page,
  options: {
    operator?: boolean;
    mode?: "on" | "off";
    gateAllowed?: boolean;
    unknownCreate?: boolean;
    // Answers for the next key creations, in order, before they succeed.
    createFailures?: { status: number; body: unknown }[];
    unknownAttach?: boolean;
    deleteFailure?: { status: number; body: unknown };
    driftFailure?: boolean;
    driftHold?: Promise<void>;
    transfer?: any[];
    // Each transfer-key list read waits for the next hold, answering with the
    // list as it was when the request arrived.
    transferHolds?: Promise<void>[];
    transferFailing?: boolean;
    // Raw 200 bodies for a mode switch and a key deletion.
    rawSwitch?: string;
    deleteRaw?: string;
    // Read on each request, so a test can change it after loading.
    modeFailing?: boolean;
  } = {},
) {
  const requests: {
    path: string;
    method: string;
    query: URLSearchParams;
    body: any;
  }[] = [];
  let mode = options.mode || "on",
    epoch = 1;
  let keys = [key("alpha."), key("external.", "unmanaged")];
  const references = [
    { id: "one.", name: "one." },
    { id: "two.", name: "two." },
  ];
  let transfer: any[] = options.transfer || [
    transferValue("Ghost-Key", "unmanaged"),
  ];
  const drift = [
    driftItem("key", "secret_mismatch", {
      key_id: "alpha.",
      key_name: "alpha.",
      algorithm: "hmac-sha256",
    }),
    driftItem("key", "unmanaged", {
      key_id: "external.",
      key_name: "external.",
      algorithm: "hmac-sha512",
    }),
  ];
  const modeBody = () => ({
    mode,
    epoch,
    enable_allowed: options.gateAllowed !== false,
    changed_by: epoch > 1 ? "operator" : null,
    changed_at: epoch > 1 ? "2026-03-01T12:00:00Z" : null,
  });
  await page.route("**/api/v1/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.slice(7),
      method = req.method();
    const body = req.postDataJSON();
    requests.push({ path, method, query: url.searchParams, body });
    const reply = (body: unknown, status = 200) =>
      route.fulfill({
        status,
        contentType: "application/json",
        body: JSON.stringify(body),
      });
    const raw = (body: string) =>
      route.fulfill({ status: 200, contentType: "application/json", body });
    if (path === "/dans/me")
      return reply({
        id: "operator",
        handle: "operator",
        enabled: true,
        operator: options.operator !== false,
      });
    if (path === "/dans/me/credential") return reply({ token_id: "token" });
    if (path === "/dans/me/delegations")
      return reply({ items: [], next_cursor: null });
    if (path === "/servers/localhost/zones")
      return reply([{ id: "one.", name: "one.", kind: "Native" }]);
    if (path.endsWith("/rrsets"))
      return reply({ items: [], next_cursor: null, state: "ready" });
    if (path === "/dans/axfr-mode" && method === "GET")
      return reply({
        mode: "off",
        epoch: 0,
        enable_allowed: false,
        changed: false,
        changed_at: null,
        changed_by: null,
      });
    if (path === "/dans/tsig-mode")
      return options.modeFailing
        ? reply({ error: "service unavailable" }, 503)
        : reply(modeBody());
    if (path === "/dans/tsig-mode/enable") {
      if (options.gateAllowed === false)
        return reply({ error: "forbidden", errors: [gate] }, 403);
      const changed = mode !== "on";
      if (changed) {
        mode = "on";
        epoch++;
      }
      if (options.rawSwitch !== undefined) return raw(options.rawSwitch);
      return reply({ ...modeBody(), changed });
    }
    if (path === "/dans/tsig-mode/disable") {
      const changed = mode !== "off";
      mode = "off";
      return reply({ ...modeBody(), changed });
    }
    if (
      mode === "off" &&
      (path.startsWith(base) || path.includes("/transfer-keys"))
    )
      return reply(
        { error: "conflict", errors: ["managed TSIG mode is disabled"] },
        409,
      );
    if (path === base) {
      if (method === "POST") {
        if (options.unknownCreate) return route.abort();
        const failure = options.createFailures?.shift();
        if (failure) return reply(failure.body, failure.status);
        keys.push({ ...key(body.name), description: body.description });
        return reply(
          {
            id: body.name,
            name: body.name,
            algorithm: body.algorithm,
            secret,
            description: body.description,
          },
          201,
        );
      }
      const later =
        !!url.searchParams.get("name_prefix") ||
        !!url.searchParams.get("cursor");
      return reply({
        items: later ? [key("zulu.")] : keys,
        next_cursor: later ? null : "opaque-page-two",
      });
    }
    if (path === base + "/drift") {
      await options.driftHold;
      if (options.driftFailure)
        return reply(
          {
            error: "service unavailable",
            errors: ["the drift read did not complete; retry later"],
          },
          503,
        );
      return reply({ items: drift });
    }
    if (path === base + "/resync")
      return reply({
        applied: drift.filter((item) => item.status !== "unmanaged"),
        failed: [],
        error: null,
      });
    if (path.endsWith("/reveal"))
      return reply({
        id: "alpha.",
        name: "alpha.",
        algorithm: "hmac-sha256",
        secret,
      });
    if (path.endsWith("/rotate"))
      return reply({
        id: "alpha.",
        name: "alpha.",
        algorithm: "hmac-sha256",
        secret: rotated,
      });
    if (path.endsWith("/usage"))
      return reply({ id: "alpha.", name: "alpha.", zones: references });
    if (path.endsWith("/description")) {
      const id = decodeURIComponent(
        path.slice(base.length + 1, -"/description".length),
      );
      keys = keys.map((item) =>
        item.id === id ? { ...item, description: body.description } : item,
      );
      return reply(keys.find((item) => item.id === id));
    }
    if (path.startsWith(base + "/") && method === "DELETE") {
      if (options.deleteFailure)
        return reply(options.deleteFailure.body, options.deleteFailure.status);
      const id = decodeURIComponent(path.slice(base.length + 1));
      const deleted = keys.find((item) => item.id === id);
      keys = keys.filter((item) => item.id !== id);
      if (options.deleteRaw !== undefined) return raw(options.deleteRaw);
      return reply({
        id,
        name: id,
        status: deleted?.status ?? "managed",
        detached: references,
      });
    }
    if (path.startsWith(zoneBase) && path.includes("/transfer-keys")) {
      const zone = decodeURIComponent(
        path.slice(zoneBase.length).split("/")[0],
      );
      const missing = () =>
        transfer
          .filter((item) => item.status === "missing_upstream")
          .map((item) =>
            driftItem("attachment", "missing_upstream", {
              key_id: item.key_id,
              key_name: item.name,
              algorithm: item.algorithm,
              zone_id: zone,
              zone_name: zone,
              value: item.value,
            }),
          );
      if (path.endsWith("/transfer-keys/drift"))
        return reply({ items: missing() });
      if (path.endsWith("/transfer-keys/resync")) {
        const applied = missing();
        transfer = transfer.map((item) =>
          item.status === "missing_upstream"
            ? { ...item, status: "managed" }
            : item,
        );
        return reply({ applied, failed: [], error: null });
      }
      if (method === "GET") {
        if (options.transferFailing)
          return reply(
            {
              error: "service unavailable",
              errors: ["transfer list unavailable"],
            },
            503,
          );
        const items = [...transfer];
        await options.transferHolds?.shift();
        return reply({ zone_id: zone, items });
      }
      const id = decodeURIComponent(path.split("/").at(-1)!);
      if (method === "DELETE")
        transfer = transfer.filter((item) => item.detach_id !== id);
      else {
        if (options.unknownAttach) return route.abort();
        transfer.push(transferValue(id, "managed", id));
      }
      return reply({ zone_id: zone, items: transfer });
    }
    return reply(
      { error: "Unexpected fixture request: " + method + " " + path },
      404,
    );
  });
  await page.goto("/console/#/tsig-keys");
  await expect(
    page.getByRole("heading", { name: "TSIG keys", exact: true }),
  ).toBeVisible();
  return requests;
}
const mutations = (requests: Awaited<ReturnType<typeof fixture>>) =>
  requests.filter((r) => r.method !== "GET");
async function choose(page: Page, label: string, option: string) {
  await page
    .getByRole("button", { name: new RegExp("^" + label + "(?: |$)") })
    .click();
  await page.getByRole("option", { name: option, exact: true }).click();
}
const deleteUnknown = /The key may or may not have been deleted/;
const deleteRefused = /The key still exists/;
async function openDelete(page: Page, name = "alpha.") {
  await page
    .getByRole("button", { name: "Delete " + name, exact: true })
    .click();
  await expect(
    page.getByText(/Secondaries using this key lose transfer access/),
  ).toBeVisible();
  const zones = page.getByRole("list", { name: "Zones to detach" });
  await expect(zones.getByRole("link", { name: "one." })).toBeVisible();
  await expect(zones.getByRole("link", { name: "two." })).toBeVisible();
  await page
    .getByRole("button", { name: "Confirm delete key", exact: true })
    .click();
}
async function openZone(page: Page) {
  await page.evaluate(() => {
    location.hash = "#/zones/one.";
  });
  await expect(
    page.getByRole("heading", { name: "Transfer keys", exact: true }),
  ).toBeVisible();
}

test("with the mode off, TSIG views are disabled until an operator enables the mode", async ({
  page,
}) => {
  const requests = await fixture(page, { mode: "off" });
  await expect(
    page.getByText("Managed TSIG mode is disabled", { exact: true }),
  ).toBeVisible();
  await expect(page.getByText("alpha.", { exact: true })).toHaveCount(0);
  await page.evaluate(() => {
    location.hash = "#/zones/one.";
  });
  await expect(
    page.getByRole("heading", { name: "one.", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Transfer keys", exact: true }),
  ).toHaveCount(0);
  expect(
    requests.filter(
      (r) => r.path.startsWith(base) || r.path.includes("/transfer-keys"),
    ),
  ).toHaveLength(0);
  await page.evaluate(() => {
    location.hash = "#/tsig-keys";
  });
  await page
    .getByRole("button", { name: "Enable managed TSIG mode", exact: true })
    .click();
  await expect(page.getByText(/Managed keys start empty/)).toBeVisible();
  await expect(page.getByText(/writes will be rejected/)).toBeVisible();
  expect(mutations(requests)).toHaveLength(0);
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Enable managed TSIG mode", exact: true })
    .click();
  await expect(
    page.getByText(/Managed TSIG mode is on · epoch 2/),
  ).toBeVisible();
  await expect(page.getByText("alpha.", { exact: true })).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "POST /dans/tsig-mode/enable",
  ]);
});

test("configuration disables the TSIG enable button before confirmation", async ({
  page,
}) => {
  const requests = await fixture(page, { mode: "off", gateAllowed: false });
  await expect(
    page.getByText(
      /This instance's configuration does not allow enabling feature modes such as managed TSIG mode \(feature_mode_allowed\)/,
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Enable managed TSIG mode", exact: true }),
  ).toBeDisabled();
  expect(mutations(requests)).toHaveLength(0);
});

test("enabling reports a configuration refusal after the mode was loaded", async ({
  page,
}) => {
  const options = { mode: "off" as const, gateAllowed: true };
  const requests = await fixture(page, options);
  await page
    .getByRole("button", { name: "Enable managed TSIG mode", exact: true })
    .click();
  options.gateAllowed = false;
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Enable managed TSIG mode", exact: true })
    .click();
  await expect(
    page.getByText(
      /This instance's configuration does not allow enabling feature modes such as managed TSIG mode\. A platform operator must set feature_mode_allowed/,
    ),
  ).toBeVisible();
  await expect(page.getByText(/Managed TSIG mode is off/)).toBeVisible();
  expect(mutations(requests)).toHaveLength(1);
});

test("disabling the mode remains available when enabling is blocked", async ({ page }) => {
  const requests = await fixture(page, { gateAllowed: false });
  await expect(page.getByText("alpha.", { exact: true })).toBeVisible();
  await page
    .getByRole("button", { name: "Disable managed TSIG mode", exact: true })
    .click();
  await expect(page.getByText(/turning the mode back on starts empty/)).toBeVisible();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Disable managed TSIG mode", exact: true })
    .click();
  await expect(
    page.getByText("Managed TSIG mode is disabled", { exact: true }),
  ).toBeVisible();
  await expect(page.getByText("alpha.", { exact: true })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Enable managed TSIG mode", exact: true }),
  ).toBeDisabled();
  expect(mutations(requests).map((r) => r.path)).toEqual([
    "/dans/tsig-mode/disable",
  ]);
});

test("TSIG list marks managed and unmanaged keys, offers unmanaged keys only usage and delete, and pages", async ({
  page,
}) => {
  const requests = await fixture(page);
  await expect(page.getByText("Managed", { exact: true })).toBeVisible();
  await expect(page.getByText("Unmanaged", { exact: true })).toBeVisible();
  for (const action of ["Edit description", "Rotate", "Reveal"])
    await expect(
      page.getByRole("button", { name: action + " external.", exact: true }),
    ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Delete external.", exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Edit description alpha.", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Description", exact: true })
    .fill("Primary transfers");
  await page.getByRole("button", { name: "Save description" }).click();
  await expect(
    page.getByText("Primary transfers", { exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Usage alpha.", exact: true }).click();
  await expect(
    page.getByRole("dialog").getByRole("link", { name: "two.", exact: true }),
  ).toBeVisible();
  await page.getByRole("dialog").getByRole("button", { name: "Done" }).click();
  await page.getByRole("button", { name: "Next", exact: true }).click();
  await expect(page.getByText("zulu.", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Previous", exact: true }).click();
  await page.getByRole("textbox", { name: "Key name prefix" }).fill("Zu");
  await page.getByRole("button", { name: "Search keys", exact: true }).click();
  await expect(page.getByText("zulu.", { exact: true })).toBeVisible();
  expect(
    requests.some((r) => r.query.get("cursor") === "opaque-page-two"),
  ).toBe(true);
  expect(requests.some((r) => r.query.get("name_prefix") === "Zu")).toBe(true);
});

test("TSIG creation shows a generated secret once and leaves metadata only", async ({
  page,
}) => {
  const requests = await fixture(page);
  await page
    .getByRole("button", { name: "Create TSIG key", exact: true })
    .click();
  await choose(page, "Secret source", "Supply Base64 secret");
  await page
    .getByRole("textbox", { name: "Base64 secret", exact: true })
    .fill(secret);
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Cancel" })
    .click();
  await page
    .getByRole("button", { name: "Create TSIG key", exact: true })
    .click();
  await choose(page, "Secret source", "Supply Base64 secret");
  await expect(
    page.getByRole("textbox", { name: "Base64 secret", exact: true }),
  ).toHaveValue("");
  await choose(page, "Secret source", "Generate secret");
  await page
    .getByRole("textbox", { name: "Key name", exact: true })
    .fill("new-key.");
  await page
    .getByRole("textbox", { name: "Description", exact: true })
    .fill("New transfer key");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await expect(page.getByText(secret, { exact: true })).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Copy secret", exact: true }),
  ).toBeVisible();
  await page.getByRole("dialog").getByRole("button", { name: "Done" }).click();
  await expect(page.getByText(secret, { exact: true })).toHaveCount(0);
  expect(mutations(requests).filter((r) => r.path === base)).toHaveLength(1);
  expect(mutations(requests)[0].body).not.toHaveProperty("secret");
});

test("TSIG supplied secret is sent once", async ({ page }) => {
  const requests = await fixture(page);
  await page
    .getByRole("button", { name: "Create TSIG key", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Key name", exact: true })
    .fill("supplied.");
  await page
    .getByRole("textbox", { name: "Description", exact: true })
    .fill("Supplied key");
  await choose(page, "Secret source", "Supply Base64 secret");
  await page
    .getByRole("textbox", { name: "Base64 secret", exact: true })
    .fill(secret);
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await expect(page.getByText(secret, { exact: true })).toBeVisible();
  await page.getByRole("dialog").getByRole("button", { name: "Done" }).click();
  await expect(page.getByText("Supplied key", { exact: true })).toBeVisible();
  await expect(page.getByText(secret, { exact: true })).toHaveCount(0);
  expect(mutations(requests)).toHaveLength(1);
  expect(mutations(requests)[0].body.secret).toBe(secret);
});

test("uncertain TSIG creation is reported without resubmission", async ({
  page,
}) => {
  const requests = await fixture(page, { unknownCreate: true });
  await page
    .getByRole("button", { name: "Create TSIG key", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Key name", exact: true })
    .fill("unknown.");
  await page
    .getByRole("textbox", { name: "Description", exact: true })
    .fill("Uncertain");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await expect(page.getByText(/Outcome unknown/)).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Create key", exact: true }),
  ).toBeDisabled();
  expect(mutations(requests)).toHaveLength(1);
});

for (const [status, detail] of [
  [502, "PowerDNS returned status 500"],
  [503, "another TSIG change is in progress; retry later"],
] as const)
  test(`a TSIG creation refused with ${status} keeps the dialog open for a retry`, async ({
    page,
  }) => {
    const requests = await fixture(page, {
      createFailures: [
        {
          status,
          body: {
            error: status === 502 ? "bad gateway" : "service unavailable",
            errors: [detail],
          },
        },
      ],
    });
    await page
      .getByRole("button", { name: "Create TSIG key", exact: true })
      .click();
    await page
      .getByRole("textbox", { name: "Key name", exact: true })
      .fill("retried.");
    await page
      .getByRole("textbox", { name: "Description", exact: true })
      .fill("Retried");
    const create = page.getByRole("button", { name: "Create key", exact: true });
    await create.click();
    await expect(page.getByText(new RegExp(detail))).toBeVisible();
    await expect(page.getByText(/Outcome unknown/)).toHaveCount(0);
    await expect(create).toBeEnabled();
    await create.click();
    await expect(page.getByText(secret, { exact: true })).toBeVisible();
    expect(mutations(requests)).toHaveLength(2);
  });

test("rotation warns, sends one request, and shows the new secret once", async ({
  page,
}) => {
  const requests = await fixture(page);
  const listReads = () =>
    requests.filter((r) => r.method === "GET" && r.path === base).length;
  await page.getByRole("button", { name: "Rotate alpha.", exact: true }).click();
  await expect(
    page.getByText(/lose transfer access until they receive the new secret/),
  ).toBeVisible();
  expect(mutations(requests)).toHaveLength(0);
  const readsBefore = listReads();
  await page.getByRole("button", { name: "Rotate secret", exact: true }).click();
  await expect(page.getByText(rotated, { exact: true })).toBeVisible();
  // The key's update time and drift status changed, so the table reloads.
  await expect.poll(listReads).toBeGreaterThan(readsBefore);
  await page.getByRole("dialog").getByRole("button", { name: "Done" }).click();
  await expect(page.getByText(rotated, { exact: true })).toHaveCount(0);
  expect(mutations(requests).map((r) => [r.method, r.path, r.body])).toEqual([
    ["POST", base + "/alpha./rotate", null],
  ]);
});

test("audited reveal clears on close and navigation and never persists secret material", async ({
  page,
}) => {
  const logs: string[] = [];
  page.on("console", (event) => logs.push(event.text()));
  const requests = await fixture(page);
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page
    .getByRole("button", { name: "Reveal alpha.", exact: true })
    .click();
  await expect(
    page.getByText(/This reveal is audited before the secret is read/),
  ).toBeVisible();
  expect(mutations(requests)).toHaveLength(0);
  await page
    .getByRole("button", { name: "Reveal secret", exact: true })
    .click();
  await expect(page.getByText(secret, { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Copy secret", exact: true }).click();
  await expect
    .poll(() => page.evaluate(() => navigator.clipboard.readText()))
    .toBe(secret);
  const persistence = await page.evaluate(async () => ({
    local: JSON.stringify({ ...localStorage }),
    session: JSON.stringify({ ...sessionStorage }),
    databases: await indexedDB.databases(),
    history: JSON.stringify(history.state),
    url: location.href,
  }));
  expect(JSON.stringify(persistence)).not.toContain(secret);
  expect(persistence.databases).toHaveLength(0);
  expect(logs.join("\n")).not.toContain(secret);
  await page.getByRole("dialog").getByRole("button", { name: "Done" }).click();
  await expect(page.getByText(secret, { exact: true })).toHaveCount(0);
  await page
    .getByRole("button", { name: "Reveal alpha.", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Reveal secret", exact: true })
    .click();
  await expect(page.getByText(secret, { exact: true })).toBeVisible();
  await page.evaluate(() => {
    location.hash = "#/zones";
  });
  await expect(page.getByRole("heading", { name: /^Zones/ })).toBeVisible();
  await page.evaluate(() => {
    location.hash = "#/tsig-keys";
  });
  await expect(
    page.getByRole("heading", { name: "TSIG keys", exact: true }),
  ).toBeVisible();
  await expect(page.getByText(secret, { exact: true })).toHaveCount(0);
  expect(
    mutations(requests).filter((r) => r.path.endsWith("/reveal")),
  ).toHaveLength(2);
  expect(logs.join("\n")).not.toContain(secret);
  await page.evaluate(() => navigator.clipboard.writeText(""));
});

test("deletion lists the zones to detach, sends one request, and shows the detached zones", async ({
  page,
}) => {
  const requests = await fixture(page);
  await openDelete(page);
  await expect(page.getByText("alpha. was deleted.")).toBeVisible();
  const detached = page.getByRole("list", { name: "Detached zones" });
  await expect(detached.getByRole("link", { name: "one." })).toBeVisible();
  await expect(detached.getByRole("link", { name: "two." })).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/alpha.",
  ]);
});

test("a deletion that fails partway shows the detached and failed zones and offers no retry", async ({
  page,
}) => {
  const requests = await fixture(page, {
    deleteFailure: {
      status: 502,
      body: {
        error: "bad gateway: PowerDNS returned status 500",
        detached: [{ id: "one.", name: "one." }],
        failed: [{ id: "two.", name: "two." }],
      },
    },
  });
  await openDelete(page);
  await expect(page.getByText(deleteRefused)).toBeVisible();
  await expect(page.getByText(deleteUnknown)).toHaveCount(0);
  await expect(page.getByText(/Outcome unknown/)).toHaveCount(0);
  await expect(
    page
      .getByRole("list", { name: "Detached zones" })
      .getByRole("link", { name: "one." }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("list", { name: "Failed zones" })
      .getByRole("link", { name: "two." }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Confirm delete key", exact: true }),
  ).toBeDisabled();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/alpha.",
  ]);
});

test("a deletion with an unknown outcome says the key may or may not exist", async ({
  page,
}) => {
  const requests = await fixture(page, {
    deleteFailure: {
      status: 504,
      body: {
        error: "gateway timeout",
        detached: [
          { id: "one.", name: "one." },
          { id: "two.", name: "two." },
        ],
        failed: [],
      },
    },
  });
  await openDelete(page);
  await expect(page.getByText(deleteUnknown)).toBeVisible();
  await expect(page.getByText(deleteRefused)).toHaveCount(0);
  await expect(
    page.getByText(/Inspect live state and start a new action/),
  ).toBeVisible();
  expect(mutations(requests)).toHaveLength(1);
});

test("a deletion whose zone detach has an unknown outcome says the key still exists", async ({
  page,
}) => {
  const requests = await fixture(page, {
    deleteFailure: {
      status: 504,
      body: {
        error: "gateway timeout",
        detached: [{ id: "one.", name: "one." }],
        failed: [{ id: "two.", name: "two." }],
      },
    },
  });
  await openDelete(page);
  await expect(
    page.getByText(
      /The key still exists\. Whether the failed zone was detached is unknown\./,
    ),
  ).toBeVisible();
  await expect(page.getByText(deleteUnknown)).toHaveCount(0);
  await expect(
    page
      .getByRole("list", { name: "Failed zones" })
      .getByRole("link", { name: "two." }),
  ).toBeVisible();
  expect(mutations(requests)).toHaveLength(1);
});

test("a deletion refused after partial progress shows the detached zones as definite", async ({
  page,
}) => {
  const requests = await fixture(page, {
    deleteFailure: {
      status: 503,
      body: {
        error:
          "service unavailable: could not read the transfer keys of zone two.; nothing was written to it",
        detached: [{ id: "one.", name: "one." }],
        failed: [{ id: "two.", name: "two." }],
      },
    },
  });
  await openDelete(page);
  await expect(page.getByText(deleteRefused)).toBeVisible();
  await expect(page.getByText(/Outcome unknown/)).toHaveCount(0);
  await expect(
    page
      .getByRole("list", { name: "Detached zones" })
      .getByRole("link", { name: "one." }),
  ).toBeVisible();
  expect(mutations(requests)).toHaveLength(1);
});

test("a deletion of a key that no longer exists says so", async ({ page }) => {
  const requests = await fixture(page, {
    deleteFailure: { status: 404, body: { error: "not found" } },
  });
  await openDelete(page);
  await expect(page.getByText(/The key no longer exists/)).toBeVisible();
  await expect(page.getByText(deleteRefused)).toHaveCount(0);
  await expect(page.getByText(deleteUnknown)).toHaveCount(0);
  expect(mutations(requests)).toHaveLength(1);
});

test("deletion refused for an incomplete reference scan shows the server detail", async ({
  page,
}) => {
  const requests = await fixture(page, {
    deleteFailure: {
      status: 503,
      body: {
        error: "service unavailable",
        errors: ["the zone reference scan did not complete; retry later"],
      },
    },
  });
  await openDelete(page);
  await expect(
    page.getByText(/the zone reference scan did not complete; retry later/),
  ).toBeVisible();
  await expect(page.getByText(/Outcome unknown/)).toHaveCount(0);
  await expect(page.getByText(deleteRefused)).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/alpha.",
  ]);
});

test("an unmanaged key can be deleted", async ({ page }) => {
  const requests = await fixture(page);
  await openDelete(page, "external.");
  await expect(page.getByText("external. was deleted.")).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/external.",
  ]);
});

test("drift lists differences without secrets and resync reports what was applied", async ({
  page,
}) => {
  const requests = await fixture(page);
  await expect(page.getByText("Drift has not been checked.")).toBeVisible();
  expect(requests.some((r) => r.path === base + "/drift")).toBe(false);
  await page.getByRole("button", { name: "Check drift", exact: true }).click();
  await expect(
    page
      .getByRole("list", { name: "Managed differences" })
      .getByText("Key alpha.: Secret mismatch"),
  ).toBeVisible();
  await expect(
    page
      .getByRole("list", { name: "Unmanaged items" })
      .getByText("Key external.: Unmanaged"),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Resync all keys", exact: true })
    .click();
  await expect(page.getByText(/Unmanaged keys and values are not changed/)).toBeVisible();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Resync all keys", exact: true })
    .click();
  await expect(page.getByText("Resync finished")).toBeVisible();
  await expect(
    page
      .getByRole("list", { name: "Applied" })
      .getByText("Key alpha.: Secret mismatch"),
  ).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "POST " + base + "/resync",
  ]);
});

test("an incomplete drift read is shown as unknown, not as no drift", async ({
  page,
}) => {
  await fixture(page, { driftFailure: true });
  await page.getByRole("button", { name: "Check drift", exact: true }).click();
  await expect(page.getByText(/Drift is unknown/)).toBeVisible();
  await expect(page.getByText(/No managed differences/)).toHaveCount(0);
});

test("zone resync restores a missing attachment and refreshes the transfer keys", async ({
  page,
}) => {
  const requests = await fixture(page, {
    transfer: [
      transferValue("Ghost-Key", "unmanaged"),
      transferValue("alpha.", "missing_upstream"),
    ],
  });
  await openZone(page);
  await expect(page.getByText("Missing upstream", { exact: true })).toBeVisible();
  await expect(page.getByText(/appear as drift/).first()).toBeVisible();
  await page.getByRole("button", { name: "Check drift", exact: true }).click();
  await expect(
    page
      .getByRole("list", { name: "Managed differences" })
      .getByText("alpha. on one.: Missing upstream"),
  ).toBeVisible();
  await page.getByRole("button", { name: "Resync zone", exact: true }).click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Resync zone", exact: true })
    .click();
  await expect(
    page
      .getByRole("list", { name: "Applied" })
      .getByText("alpha. on one.: Missing upstream"),
  ).toBeVisible();
  await expect(page.getByRole("cell", { name: "Managed", exact: true })).toBeVisible();
  await expect(page.getByText("Ghost-Key", { exact: true })).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "POST " + zoneBase + "one./transfer-keys/resync",
  ]);
});

test("transfer picker offers managed keys only, searches beyond the first page, and detach preserves unmanaged values", async ({
  page,
}) => {
  const requests = await fixture(page);
  await openZone(page);
  await expect(page.getByText("Ghost-Key", { exact: true })).toBeVisible();
  await expect(page.getByText("Unmanaged", { exact: true })).toBeVisible();
  await page
    .getByRole("button", { name: "Attach transfer key", exact: true })
    .click();
  await page.getByRole("button", { name: /^Transfer key(?: |$)/ }).click();
  await expect(
    page.getByRole("option", { name: "alpha. · Secondary transfers" }),
  ).toBeVisible();
  await expect(page.getByRole("option", { name: /^external\./ })).toHaveCount(0);
  await page
    .getByRole("option", { name: "alpha. · Secondary transfers" })
    .click();
  await page
    .getByRole("group", { name: "Transfer key pages" })
    .getByRole("button", { name: "Next", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Picker key name prefix" })
    .fill("Zu");
  await page
    .getByRole("button", { name: "Search transfer keys", exact: true })
    .click();
  await choose(page, "Transfer key", "zulu. · Secondary transfers");
  expect(mutations(requests)).toHaveLength(0);
  await page
    .getByRole("button", { name: "Save attachment", exact: true })
    .click();
  await expect(
    page.getByText(
      "Attach succeeded. Showing the observed live transfer-key list.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(page.getByText("Ghost-Key", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Detach zulu.", exact: true }).click();
  expect(mutations(requests)).toHaveLength(1);
  await page
    .getByRole("button", { name: "Detach transfer key", exact: true })
    .click();
  await expect(
    page.getByText(
      "Detach succeeded. Showing the observed live transfer-key list.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(page.getByText("Ghost-Key", { exact: true })).toBeVisible();
  expect(mutations(requests).map((r) => [r.method, r.path, r.body])).toEqual([
    ["PUT", zoneBase + "one./transfer-keys/zulu.", null],
    ["DELETE", zoneBase + "one./transfer-keys/zulu.", null],
  ]);
  expect(requests.some((r) => r.query.get("name_prefix") === "Zu")).toBe(true);
});

test("detach targets the literal value, not the live key its escapes spell", async ({
  page,
}) => {
  const requests = await fixture(page, {
    transfer: [
      transferValue("my_key", "managed", "my=5Fkey."),
      transferValue("my=5Fkey", "unmanaged", "my=3D5fkey."),
      transferValue("bad..value", "unmanaged", null),
    ],
  });
  await openZone(page);
  await expect(page.getByText("my=5Fkey", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Detach bad..value", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByText("Unmanaged · not a valid key name", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Detach my=5Fkey", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Detach transfer key", exact: true })
    .click();
  await expect(
    page.getByText(
      "Detach succeeded. Showing the observed live transfer-key list.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(page.getByText("my_key", { exact: true })).toBeVisible();
  await expect(page.getByText("my=5Fkey", { exact: true })).toHaveCount(0);
  expect(mutations(requests).map((r) => [r.method, r.path])).toEqual([
    ["DELETE", zoneBase + "one./transfer-keys/my%3D3D5fkey."],
  ]);
});

test("a transfer-key read answered after an attach does not replace its result", async ({
  page,
}) => {
  let release = () => {};
  const transferHolds = [new Promise<void>((resolve) => (release = resolve))];
  const requests = await fixture(page, { transferHolds });
  await openZone(page);
  await page
    .getByRole("button", { name: "Attach transfer key", exact: true })
    .click();
  await choose(page, "Transfer key", "alpha. · Secondary transfers");
  await page
    .getByRole("button", { name: "Save attachment", exact: true })
    .click();
  const attached = page.getByText(
    "Attach succeeded. Showing the observed live transfer-key list.",
    { exact: true },
  );
  await expect(attached).toBeVisible();
  await expect(page.getByText("alpha.", { exact: true })).toBeVisible();
  const stale = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      response.url().endsWith("/transfer-keys"),
  );
  release();
  await stale;
  await page.waitForTimeout(200);
  expect(mutations(requests)).toHaveLength(1);
  await expect(attached).toBeVisible();
  await expect(page.getByText("alpha.", { exact: true })).toBeVisible();
  await page
    .getByRole("button", { name: "Reload transfer keys", exact: true })
    .click();
  await expect(page.getByText("alpha.", { exact: true })).toBeVisible();
  await expect(attached).toHaveCount(0);
});

test("a failed transfer-key reload clears the detach notice", async ({
  page,
}) => {
  const options: { transferFailing?: boolean } = {};
  await fixture(page, options);
  await openZone(page);
  await page
    .getByRole("button", { name: "Detach Ghost-Key", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Detach transfer key", exact: true })
    .click();
  const detached = page.getByText(
    "Detach succeeded. Showing the observed live transfer-key list.",
    { exact: true },
  );
  await expect(detached).toBeVisible();
  options.transferFailing = true;
  await page
    .getByRole("button", { name: "Reload transfer keys", exact: true })
    .click();
  await expect(page.getByText(/transfer list unavailable/)).toBeVisible();
  await expect(detached).toHaveCount(0);
});

test("uncertain attachment sends one request and requires inspecting state before a new action", async ({
  page,
}) => {
  const requests = await fixture(page, { unknownAttach: true });
  await openZone(page);
  await page
    .getByRole("button", { name: "Attach transfer key", exact: true })
    .click();
  await choose(page, "Transfer key", "alpha. · Secondary transfers");
  await page
    .getByRole("button", { name: "Save attachment", exact: true })
    .click();
  await expect(page.getByText(/Outcome unknown/)).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Save attachment", exact: true }),
  ).toBeDisabled();
  expect(mutations(requests)).toHaveLength(1);
});

for (const mode of ["on", "off"] as const)
  test(`non-operators see no TSIG navigation, data, or zone transfer-key panel with the mode ${mode}`, async ({
    page,
  }) => {
    // The fixture initial heading is forbidden for this identity, so install
    // with operator privileges first, then replace the actor response and
    // reload.
    const requests = await fixture(page, { mode });
    // Let the operator view finish loading so none of its reads lands after
    // the request log is cleared.
    await expect(
      mode === "on"
        ? page.getByText("alpha.", { exact: true })
        : page.getByText("Managed TSIG mode is disabled", { exact: true }),
    ).toBeVisible();
    await page.route("**/api/v1/dans/me", (route) =>
      route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({
          id: "user",
          handle: "user",
          enabled: true,
          operator: false,
        }),
      }),
    );
    requests.length = 0;
    await page.reload();
    await expect(
      page.getByText("DANS operator authority is required.", { exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("link", { name: "TSIG keys", exact: true }),
    ).toHaveCount(0);
    await expect(page.getByText("alpha.", { exact: true })).toHaveCount(0);
    await page.evaluate(() => {
      location.hash = "#/zones/one.";
    });
    await expect(
      page.getByRole("heading", { name: "one.", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "Transfer keys", exact: true }),
    ).toHaveCount(0);
    expect(
      requests.filter(
        (r) =>
          r.path.startsWith(base) ||
          r.path.includes("/transfer-keys") ||
          r.path.startsWith("/dans/tsig-mode"),
      ),
    ).toHaveLength(0);
  });

test("retrying a failed TSIG read does not reopen confirmation", async ({
  page,
}) => {
  const opts = { mode: "off" as const, rawSwitch: "", modeFailing: false };
  const requests = await fixture(page, opts);
  const enable = page.getByRole("button", {
    name: "Enable managed TSIG mode",
    exact: true,
  });
  await enable.click();
  opts.modeFailing = true;
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Enable managed TSIG mode", exact: true })
    .click();
  const retry = page.getByRole("button", { name: "Retry loading" });
  await expect(retry).toBeVisible();
  opts.modeFailing = false;
  await retry.click();
  await expect(
    page.getByText(/Managed TSIG mode is on · epoch 2/),
  ).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(mutations(requests)).toHaveLength(1);
});

test("a mode switch with an incomplete response reloads the mode instead of blanking the page", async ({
  page,
}) => {
  const requests = await fixture(page, { mode: "off", rawSwitch: '{"mode":' });
  await page
    .getByRole("button", { name: "Enable managed TSIG mode", exact: true })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Enable managed TSIG mode", exact: true })
    .click();
  await expect(
    page.getByText(/The API confirmed success but its result was incomplete/),
  ).toBeVisible();
  await expect(
    page.getByText(/Managed TSIG mode is on · epoch 2/),
  ).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "POST /dans/tsig-mode/enable",
  ]);
});

test("a drift read answered after a resync does not replace the resync result", async ({
  page,
}) => {
  let release = () => {};
  const driftHold = new Promise<void>((resolve) => {
    release = resolve;
  });
  const requests = await fixture(page, { driftHold });
  await page.getByRole("button", { name: "Check drift", exact: true }).click();
  await expect.poll(() => requests.some((r) => r.path === base + "/drift")).toBe(true);
  await page
    .getByRole("button", { name: "Resync all keys", exact: true })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Resync all keys", exact: true })
    .click();
  await expect(page.getByText("Resync finished")).toBeVisible();
  release();
  await expect(page.getByText("Drift has not been checked.")).toBeVisible();
  await expect(page.getByRole("list", { name: "Managed differences" })).toHaveCount(0);
  await page.getByRole("button", { name: "Check drift", exact: true }).click();
  await expect(
    page.getByRole("list", { name: "Managed differences" }),
  ).toBeVisible();
});

test("a zone shows a retryable error when the TSIG mode cannot be read", async ({
  page,
}) => {
  const options = { modeFailing: true };
  await fixture(page, options);
  await page.evaluate(() => {
    location.hash = "#/zones/one.";
  });
  await expect(
    page.getByText(/Transfer keys are unavailable/),
  ).toBeVisible();
  options.modeFailing = false;
  await page.getByRole("button", { name: "Retry loading", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Transfer keys", exact: true }),
  ).toBeVisible();
});

test("a confirmed deletion with an incomplete response does not claim no zones were detached", async ({
  page,
}) => {
  const requests = await fixture(page, { deleteRaw: '{"id":"alpha.",' });
  await openDelete(page);
  await expect(page.getByText("alpha. was deleted.")).toBeVisible();
  await expect(
    page.getByText(/its list of detached zones was incomplete/),
  ).toBeVisible();
  await expect(page.getByText("No referencing zones observed.")).toHaveCount(0);
  expect(mutations(requests)).toHaveLength(1);
});
