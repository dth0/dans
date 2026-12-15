import { test, expect, type Page } from "@playwright/test";

const base = "/dans/servers/localhost/tsig-keys";
const zoneBase = "/dans/servers/localhost/zones/";
const secret = "c3ludGhldGljLXRzaWctc2VjcmV0";
const key = (id: string, status = "described") => ({
  id,
  name: id,
  algorithm: status === "orphaned" ? null : "hmac-sha256",
  status,
  description: status === "undescribed" ? null : "Secondary transfers",
  description_created_by: "operator",
  description_created_at: "2026-01-01T00:00:00Z",
  description_updated_by: "operator",
  description_updated_at: "2026-01-01T00:00:00Z",
});
async function fixture(
  page: Page,
  options: {
    operator?: boolean;
    unknownCreate?: boolean;
    descriptionRecorded?: boolean;
    detachFailure?: boolean;
    references?: boolean;
    unknownAttach?: boolean;
    deleteFailure?: { status: number; error: string };
    transfer?: any[];
  } = {},
) {
  const requests: {
    path: string;
    method: string;
    query: URLSearchParams;
    body: any;
  }[] = [];
  let keys = [
    key("alpha."),
    key("external.", "undescribed"),
    key("orphan.", "orphaned"),
  ];
  let references = options.references
    ? [
        { id: "one.", name: "one." },
        { id: "two.", name: "two." },
      ]
    : [];
  let transfer: any[] = options.transfer || [
    {
      value: "Ghost-Key",
      status: "unresolved",
      key_id: null,
      detach_id: "ghost-key.",
      name: null,
      algorithm: null,
      description: null,
    },
  ];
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
    const empty = () => route.fulfill({ status: 204 });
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
    if (path === base) {
      if (method === "POST") {
        if (options.unknownCreate) return route.abort();
        keys.push({ ...key(body.name), description: body.description });
        return reply(
          {
            id: body.name,
            name: body.name,
            algorithm: body.algorithm,
            secret,
            description:
              options.descriptionRecorded === false ? null : body.description,
            description_recorded: options.descriptionRecorded !== false,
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
    if (path.endsWith("/reveal"))
      return reply({
        id: "alpha.",
        name: "alpha.",
        algorithm: "hmac-sha256",
        secret,
      });
    if (path.endsWith("/usage"))
      return reply({
        id: "alpha.",
        name: "alpha.",
        zones: [
          { id: "one.", name: "one." },
          { id: "two.", name: "two." },
        ],
      });
    if (path.endsWith("/description")) {
      const id = decodeURIComponent(
        path.slice(base.length + 1, -"/description".length),
      );
      if (method === "DELETE") {
        keys = keys.filter((item) => item.id !== id);
        return empty();
      }
      keys = keys.map((item) =>
        item.id === id
          ? { ...item, status: "described", description: body.description }
          : item,
      );
      return reply(keys.find((item) => item.id === id));
    }
    if (path.startsWith(base + "/") && method === "DELETE") {
      if (references.length)
        return reply({ error: "Key is referenced", zones: references }, 409);
      if (options.deleteFailure)
        return reply(
          { error: options.deleteFailure.error },
          options.deleteFailure.status,
        );
      keys = keys.filter(
        (item) => item.id !== decodeURIComponent(path.slice(base.length + 1)),
      );
      return empty();
    }
    if (path.startsWith(zoneBase) && path.includes("/transfer-keys")) {
      const zone = decodeURIComponent(
        path.slice(zoneBase.length).split("/")[0],
      );
      if (method === "GET") return reply({ zone_id: zone, items: transfer });
      const id = decodeURIComponent(path.split("/").at(-1)!);
      if (method === "DELETE") {
        if (options.detachFailure && zone === "two.")
          return reply({ error: "detach failed" }, 502);
        references = references.filter((item) => item.id !== zone);
        transfer = transfer.filter((item) => item.detach_id !== id);
      } else {
        if (options.unknownAttach) return route.abort();
        transfer.push({
          value: id,
          status: "resolved",
          key_id: id,
          detach_id: id,
          name: id,
          algorithm: "hmac-sha256",
          description: "Secondary transfers",
        });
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
const deleteRefused = /This request did not delete the key/;
async function openDelete(page: Page) {
  await page
    .getByRole("button", { name: "Delete alpha.", exact: true })
    .click();
  await expect(
    page.getByText(/Secondaries using this key will lose transfer access/),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Confirm delete key", exact: true })
    .click();
}

test("TSIG list searches and pages; describes external keys, removes orphans, and shows live usage", async ({
  page,
}) => {
  const requests = await fixture(page);
  await expect(page.getByText("No description", { exact: true })).toBeVisible();
  await expect(
    page.getByText("Orphaned description", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Edit description external.", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Description", exact: true })
    .fill("Created outside DANS");
  await page.getByRole("button", { name: "Save description" }).click();
  await expect(
    page.getByText("Created outside DANS", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", {
      name: "Remove orphaned description orphan.",
      exact: true,
    })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Remove orphaned description", exact: true })
    .click();
  await expect(page.getByText("orphan.", { exact: true })).toHaveCount(0);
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

test("TSIG creation shows secret once, clears supplied input, and reports missing description", async ({
  page,
}) => {
  const requests = await fixture(page, { descriptionRecorded: false });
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
  await expect(
    page.getByText(/The key exists, but its description was not stored/),
  ).toBeVisible();
  await page.getByRole("dialog").getByRole("button", { name: "Done" }).click();
  await expect(page.getByText(secret, { exact: true })).toHaveCount(0);
  expect(mutations(requests).filter((r) => r.path === base)).toHaveLength(1);
  expect(mutations(requests)[0].body).not.toHaveProperty("secret");
});

test("TSIG supplied secret is sent once; closing the successful view leaves metadata only", async ({
  page,
}) => {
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

test("referenced deletion shows two zones and no hidden cascading mutations", async ({
  page,
}) => {
  const requests = await fixture(page, { references: true });
  await openDelete(page);
  await expect(
    page.getByRole("dialog").getByRole("link", { name: "one.", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("dialog").getByRole("link", { name: "two.", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Detach from all and delete" }),
  ).toBeVisible();
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/alpha.",
  ]);
});

test("partial detach failure retains progress, stops, never retries or deletes", async ({
  page,
}) => {
  const requests = await fixture(page, {
    references: true,
    detachFailure: true,
  });
  await openDelete(page);
  await page
    .getByRole("button", { name: "Detach from all and delete" })
    .click();
  expect(mutations(requests)).toHaveLength(1);
  await page
    .getByRole("button", { name: "Confirm detach from one.", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Detach transfer key", exact: true })
    .click();
  await expect(page.getByText("one.: Detached", { exact: true })).toBeVisible();
  await page
    .getByRole("button", { name: "Confirm detach from two.", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Detach transfer key", exact: true })
    .click();
  await expect(page.getByText(/two\.: Failed: Outcome unknown/)).toBeVisible();
  await expect(page.getByText(/Detach flow stopped/)).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Review deletion again" }),
  ).toHaveCount(0);
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/alpha.",
    "DELETE " + zoneBase + "one./transfer-keys/alpha.",
    "DELETE " + zoneBase + "two./transfer-keys/alpha.",
  ]);
});

test("successful detach flow requires a new deletion confirmation", async ({
  page,
}) => {
  const requests = await fixture(page, { references: true });
  await openDelete(page);
  await page
    .getByRole("button", { name: "Detach from all and delete" })
    .click();
  for (const zone of ["one.", "two."]) {
    await page
      .getByRole("button", { name: "Confirm detach from " + zone, exact: true })
      .click();
    await page
      .getByRole("button", { name: "Detach transfer key", exact: true })
      .click();
    await expect(
      page.getByText(zone + ": Detached", { exact: true }),
    ).toBeVisible();
  }
  expect(
    mutations(requests).filter((r) => r.path === base + "/alpha."),
  ).toHaveLength(1);
  await page.getByRole("button", { name: "Review deletion again" }).click();
  expect(
    mutations(requests).filter((r) => r.path === base + "/alpha."),
  ).toHaveLength(1);
  await page
    .getByRole("button", { name: "Confirm delete key", exact: true })
    .click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(
    mutations(requests).filter((r) => r.path === base + "/alpha."),
  ).toHaveLength(2);
});

test("a failed final deletion after detaching offers no second delete", async ({
  page,
}) => {
  const requests = await fixture(page, {
    references: true,
    deleteFailure: { status: 500, error: "delete failed" },
  });
  await openDelete(page);
  await page
    .getByRole("button", { name: "Detach from all and delete" })
    .click();
  for (const zone of ["one.", "two."]) {
    await page
      .getByRole("button", { name: "Confirm detach from " + zone, exact: true })
      .click();
    await page
      .getByRole("button", { name: "Detach transfer key", exact: true })
      .click();
    await expect(
      page.getByText(zone + ": Detached", { exact: true }),
    ).toBeVisible();
  }
  await page.getByRole("button", { name: "Review deletion again" }).click();
  await page
    .getByRole("button", { name: "Confirm delete key", exact: true })
    .click();
  await expect(page.getByText(/Outcome unknown/)).toBeVisible();
  await expect(page.getByText(deleteUnknown)).toBeVisible();
  await expect(page.getByText(deleteRefused)).toHaveCount(0);
  await expect(page.getByText(/did not succeed/)).toHaveCount(0);
  await expect(
    page.getByText(/Inspect live state and start a new action/),
  ).toBeVisible();
  for (const name of [
    "Review deletion again",
    "Confirm delete key",
    "Detach from all and delete",
  ])
    await expect(page.getByRole("button", { name })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: /^Confirm detach from/ }),
  ).toHaveCount(0);
  expect(
    mutations(requests).filter((r) => r.path === base + "/alpha."),
  ).toHaveLength(2);
});

test("deletion refused for an incomplete reference scan shows the server detail", async ({
  page,
}) => {
  const requests = await fixture(page, {
    deleteFailure: {
      status: 503,
      error: "the zone reference scan did not complete; retry later",
    },
  });
  await openDelete(page);
  await expect(
    page.getByText(/the zone reference scan did not complete; retry later/),
  ).toBeVisible();
  await expect(page.getByText(/Outcome unknown/)).toHaveCount(0);
  await expect(page.getByText(deleteRefused)).toBeVisible();
  await expect(page.getByText(deleteUnknown)).toHaveCount(0);
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/alpha.",
  ]);
});

test("a definitely refused deletion says the key was not deleted and offers no further delete", async ({
  page,
}) => {
  const requests = await fixture(page, {
    deleteFailure: { status: 422, error: "invalid TSIG key" },
  });
  await openDelete(page);
  await expect(page.getByText(/invalid TSIG key/)).toBeVisible();
  await expect(page.getByText(deleteRefused)).toBeVisible();
  await expect(
    page.getByText(/Inspect live state and start a new action/),
  ).toBeVisible();
  await expect(page.getByText(/Outcome unknown/)).toHaveCount(0);
  await expect(page.getByText(deleteUnknown)).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Confirm delete key", exact: true }),
  ).toBeDisabled();
  for (const name of ["Review deletion again", "Detach from all and delete"])
    await expect(page.getByRole("button", { name })).toHaveCount(0);
  expect(mutations(requests).map((r) => r.method + " " + r.path)).toEqual([
    "DELETE " + base + "/alpha.",
  ]);
});

test("transfer picker searches beyond first page, saves once, and detach preserves unresolved values", async ({
  page,
}) => {
  const requests = await fixture(page);
  await page.evaluate(() => {
    location.hash = "#/zones/one.";
  });
  await expect(
    page.getByRole("heading", { name: "Transfer keys", exact: true }),
  ).toBeVisible();
  await expect(page.getByText("Ghost-Key", { exact: true })).toBeVisible();
  await expect(page.getByText("Unresolved", { exact: true })).toBeVisible();
  await expect(
    page.getByText(/Changes are not atomic with direct PowerDNS/),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Attach transfer key", exact: true })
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

test("detach targets the literal unresolved value, not the live key its escapes spell", async ({
  page,
}) => {
  const unresolved = (value: string, detach_id: string | null) => ({
    value,
    status: "unresolved",
    key_id: null,
    detach_id,
    name: null,
    algorithm: null,
    description: null,
  });
  const requests = await fixture(page, {
    transfer: [
      {
        value: "my_key",
        status: "resolved",
        key_id: "my=5Fkey.",
        detach_id: "my=5Fkey.",
        name: "my_key",
        algorithm: "hmac-sha256",
        description: "Secondary transfers",
      },
      unresolved("my=5Fkey", "my=3D5fkey."),
      unresolved("bad..value", null),
    ],
  });
  await page.evaluate(() => {
    location.hash = "#/zones/one.";
  });
  await expect(page.getByText("my=5Fkey", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Detach bad..value", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByText("Unresolved · not a valid key name", { exact: true }),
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

test("uncertain attachment sends one request and requires inspecting state before a new action", async ({
  page,
}) => {
  const requests = await fixture(page, { unknownAttach: true });
  await page.evaluate(() => {
    location.hash = "#/zones/one.";
  });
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

test("non-operators see no TSIG navigation, data, or zone transfer-key panel", async ({
  page,
}) => {
  // The fixture initial heading is forbidden for this identity, so install with
  // operator privileges first, then replace the actor response and reload.
  const requests = await fixture(page);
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
      (r) => r.path.startsWith(base) || r.path.includes("/transfer-keys"),
    ),
  ).toHaveLength(0);
});
