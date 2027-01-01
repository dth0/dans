import { expect, test, type Page } from "@playwright/test";
const groups = "/dans/servers/localhost/axfr-groups",
  zone = "/dans/servers/localhost/zones/one./axfr-sources",
  mode = "/dans/axfr-mode";
const button = (p: Page, name: string) =>
  p.getByRole("button", { name, exact: true });
const navigate = (p: Page, route: string) =>
  p.evaluate((hash) => {
    location.hash = hash;
  }, "#/" + route);
async function setup(
  page: Page,
  opts: {
    operator?: boolean;
    off?: boolean;
    gate?: boolean;
    refuse?: boolean;
    stale?: boolean;
    partial?: boolean;
    incomplete?: boolean;
    loadFailure?: boolean;
    switchFailure?: "empty" | "timeout" | "network";
    zoneFailure?: "timeout" | "saved";
    usageFailure?: boolean;
    resyncFailure?: "partial" | "timeout";
  } = {},
) {
  const calls: {
    path: string;
    method: string;
    body: unknown;
    query: URLSearchParams;
  }[] = [];
  const base = {
    id: "g1",
    name: "Regional",
    description: "Secondary servers",
    sources: ["192.0.2.8"],
    auto_ns: true,
    revision: 1,
  };
  const extra = { ...base, id: "g2", name: "West", sources: [] };
  const items = [base];
  let on = !opts.off,
    attached = false,
    repaired = false,
    external = true;
  const view = () => ({
    zone: "one.",
    groups: attached ? [base, extra] : [base],
    sources: [
      {
        value: "AUTO-NS",
        groups: attached ? ["Regional", "West"] : ["Regional"],
        status: "present",
        unmanaged: external,
        remove_id: external ? "entry" : undefined,
      },
      {
        value: "192.0.2.8",
        groups: ["Regional"],
        status: repaired ? "present" : "missing",
        unmanaged: false,
      },
    ],
  });
  const delta = {
    zone: "one.",
    add: ["192.0.2.19"],
    remove: ["192.0.2.8"],
    retained: ["AUTO-NS"],
    unmanaged: ["AUTO-NS"],
  };
  const progress = { applied: ["one."], unchanged: [], unattempted: [] };
  await page.route("**/api/v1/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.slice(7),
      method = req.method(),
      body = req.postDataJSON(),
      query = url.searchParams;
    calls.push({ path, method, body, query });
    const reply = (json: unknown, status = 200) =>
      route.fulfill({ status, json });
    if (path === "/dans/me")
      return reply({
        id: "op",
        handle: "operator",
        enabled: true,
        operator: opts.operator !== false,
      });
    if (path === "/dans/me/credential") return reply({ token_id: "test" });
    if (path === "/dans/me/delegations" || path.endsWith("/rrsets"))
      return reply({ items: [], next_cursor: null, state: "ready" });
    if (path === "/servers/localhost/zones")
      return reply([{ id: "one.", name: "one.", kind: "Native" }]);
    if (path === "/dans/tsig-mode")
      return reply({
        mode: opts.off ? "on" : "off",
        epoch: 1,
        enable_allowed: true,
      });
    if (path.endsWith("/transfer-keys"))
      return reply({ zone_id: "one.", items: [] });
    if (path.startsWith(mode)) {
      if (method === "POST") {
        if (opts.refuse)
          return reply(
            {
              error: "forbidden",
              errors: [
                "this instance's configuration does not allow enabling feature modes (feature_mode_allowed)",
              ],
            },
            403,
          );
        on = path === mode + "/enable";
        if (opts.switchFailure === "timeout")
          return reply({ error: "gateway timeout" }, 504);
        if (opts.switchFailure === "network") return route.abort();
        if (opts.switchFailure === "empty")
          return route.fulfill({ status: 200, body: "" });
      } else if (opts.loadFailure) {
        return reply({ error: "unavailable" }, 503);
      }
      return reply({
        mode: on ? "on" : "off",
        epoch: 1,
        enable_allowed: opts.gate !== false,
        changed_by: "operator",
        changed_at: "2026-03-01T12:00:00Z",
        changed: method === "POST",
      });
    }
    if (path === groups) {
      if (method === "POST") {
        items.push({ ...body, id: "new", revision: 1 });
        return reply(items.at(-1), 201);
      }
      const prefix = query.get("name_prefix") || "";
      return reply({
        items:
          prefix === "West"
            ? [extra]
            : items.filter((g) => g.name.startsWith(prefix)),
        next_cursor: prefix ? null : "more",
      });
    }
    if (path === groups + "/g1/usage") {
      if (query.get("cursor") === "more")
        return opts.usageFailure
          ? reply({ error: "usage unavailable" }, 503)
          : reply({ zones: ["three."], next_cursor: null });
      return reply({
        zones: ["one.", "two."],
        next_cursor: opts.usageFailure ? "more" : null,
      });
    }
    if (path === groups + "/g1/preview") {
      const next = query.get("cursor") === "second";
      return reply({
        preview_id: "review",
        next_cursor: next ? null : "second",
        zones: [
          next
            ? {
                ...delta,
                zone: "two.",
                remove: [],
                retained: ["192.0.2.8"],
                unmanaged: ["192.0.2.8"],
              }
            : delta,
        ],
      });
    }
    if (path === groups + "/g1") {
      if (method === "DELETE" || opts.stale)
        return reply({ error: "conflict" }, 409);
      Object.assign(base, body.definition);
      if (opts.partial)
        return reply(
          {
            error: "gateway timeout",
            errors: ["AXFR source write outcome unknown; inspect drift"],
            progress: { ...progress, unknown: "two.", unattempted: ["three."] },
          },
          504,
        );
      return reply({ ...progress, applied: ["one.", "two."] });
    }
    if (path === zone + "/groups/g2") attached = method === "PUT";
    if (path === zone + "/unmanaged/entry") external = false;
    if (
      opts.zoneFailure &&
      path.startsWith(zone + "/") &&
      ["PUT", "DELETE"].includes(method)
    ) {
      if (opts.zoneFailure === "saved")
        return reply(
          {
            error: "bad gateway",
            errors: ["AXFR attachment change saved; check drift and resync"],
          },
          502,
        );
      return reply({ error: "gateway timeout" }, 504);
    }
    if (
      path === zone ||
      path === zone + "/groups/g2" ||
      path === zone + "/unmanaged/entry"
    )
      return reply(view());
    if (path === groups + "/drift" || path === zone + "/drift")
      return opts.incomplete
        ? reply({ error: "unavailable" }, 503)
        : reply({ zones: [delta], next_cursor: null });
    if (path === zone + "/resync" && opts.resyncFailure) {
      repaired = true;
      if (opts.resyncFailure === "partial")
        return reply(
          {
            error: "bad gateway",
            progress: { ...progress, applied: [], failed: "one." },
          },
          502,
        );
      return reply({ error: "gateway timeout" }, 504);
    }
    if (path === groups + "/resync" || path === zone + "/resync")
      return reply(progress);
    return reply({ error: "Unexpected request: " + path }, 404);
  });
  await page.goto("/console/#/axfr-groups");
  return calls;
}

test("non-operators never request AXFR controls or zone data", async ({
  page,
}) => {
  const calls = await setup(page, { operator: false });
  await expect(page.getByText(/operator authority is required/)).toBeVisible();
  await navigate(page, "zones/one.");
  await expect(
    page.getByRole("heading", { name: "one.", exact: true }),
  ).toBeVisible();
  await expect(page.getByText(/AXFR sources/)).toHaveCount(0);
  expect(calls.filter((c) => c.path.includes("axfr"))).toHaveLength(0);
});
test("mode is independent of TSIG and switches only after confirmation", async ({
  page,
}) => {
  const calls = await setup(page, { off: true });
  await expect(page.getByText(/mode is off/)).toBeVisible();
  await expect(page.getByText(/feature_mode_allowed/)).toHaveCount(0);
  await expect(
    page.getByText("Managed AXFR source mode is disabled"),
  ).toBeVisible();
  await navigate(page, "zones/one.");
  await expect(
    page.getByRole("heading", { name: "Transfer keys" }),
  ).toBeVisible();
  await expect(button(page, "Attach source group")).toHaveCount(0);
  await navigate(page, "axfr-groups");
  await button(page, "Enable AXFR source mode").click();
  await expect(page.getByText(/clears attachments/)).toBeVisible();
  expect(
    calls.filter(
      (c) => c.path === groups || c.path === zone || c.method !== "GET",
    ),
  ).toHaveLength(0);
  await button(page, "Confirm enable").click();
  await expect(button(page, "Create source group")).toBeVisible();
  await expect(page.getByLabel("Managed AXFR source mode state")).toContainText(
    "mode is on · epoch 1",
  );
  await expect(
    page.getByText("Managed AXFR source mode is disabled"),
  ).toHaveCount(0);
  await button(page, "Disable AXFR source mode").click();
  await button(page, "Confirm disable").click();
  await expect(page.getByText(/mode is off/)).toBeVisible();
  expect(calls.filter((c) => c.method === "POST").map((c) => c.path)).toEqual([
    mode + "/enable",
    mode + "/disable",
  ]);
});
test("blocked AXFR mode shows the configuration and disabled notices", async ({
  page,
}) => {
  await setup(page, { off: true, gate: false });
  await expect(
    page.getByRole("heading", { name: "AXFR sources", level: 1 }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Managed AXFR source mode", level: 2 }),
  ).toBeVisible();
  await expect(page.getByLabel("Managed AXFR source mode state")).toContainText(
    "mode is off · epoch 1",
  );
  await expect(button(page, "Enable AXFR source mode")).toBeDisabled();
  await expect(page.getByText(/feature_mode_allowed/)).toBeVisible();
  await expect(
    page.getByText("Managed AXFR source mode is disabled"),
  ).toBeVisible();
  await expect(
    page.getByText(/ALLOW-AXFR-FROM through the PowerDNS-compatible API/),
  ).toBeVisible();
  await expect(button(page, "Create source group")).toHaveCount(0);
});
test("an instance can refuse enabling after the page was loaded", async ({
  page,
}) => {
  await setup(page, { off: true, refuse: true });
  await button(page, "Enable AXFR source mode").click();
  await button(page, "Confirm enable").click();
  await expect(
    page.getByText(/This instance's configuration.*feature_mode_allowed/),
  ).toBeVisible();
  await expect(page.getByText(/Your current authority/)).toHaveCount(0);
  await expect(button(page, "Confirm enable")).toBeDisabled();
});
test("AUTO-NS only creation, prefix search and guarded delete", async ({
  page,
}) => {
  const calls = await setup(page);
  await button(page, "Create source group").click();
  await page
    .getByRole("textbox", { name: "Group name", exact: true })
    .fill("Nameservers");
  await expect(button(page, "Create group")).toBeDisabled();
  await page.getByRole("checkbox", { name: "Include AUTO-NS" }).check();
  await button(page, "Create group").click();
  await expect(page.getByText("Nameservers", { exact: true })).toBeVisible();
  expect(calls.find((c) => c.method === "POST")?.body).toEqual({
    name: "Nameservers",
    description: "",
    auto_ns: true,
    sources: [],
  });
  await page.getByRole("textbox", { name: "Group name prefix" }).fill("Reg");
  await expect(button(page, "Delete")).toHaveCount(1);
  await button(page, "Delete").click();
  await button(page, "Delete source group").click();
  await expect(page.getByRole("dialog").getByText("one., two.")).toBeVisible();
  expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual(
    [groups + "/g1"],
  );
});
async function review(page: Page) {
  await button(page, "Edit").press("Enter");
  await page
    .getByRole("textbox", { name: "Addresses and networks" })
    .fill("192.0.2.19");
  await button(page, "Preview changes").press("Enter");
  await expect(page.getByRole("dialog").getByText("one.")).toBeVisible();
  await expect(button(page, "Confirm and apply")).toHaveCount(0);
  await button(page, "Next preview page").press("Enter");
  await expect(
    page.getByRole("dialog").getByRole("cell", { name: "192.0.2.8" }),
  ).toHaveCount(2);
  await button(page, "Confirm and apply").press("Enter");
}
test("stale preview requires another review", async ({ page }) => {
  const calls = await setup(page, { stale: true });
  await review(page);
  await expect(page.getByText(/Review no longer valid/)).toBeVisible();
  await expect(button(page, "Preview changes")).toBeVisible();
  await expect(button(page, "Confirm and apply")).toHaveCount(0);
  expect(calls.filter((c) => c.method === "PUT").map((c) => c.body)).toEqual([
    {
      definition: {
        name: "Regional",
        description: "Secondary servers",
        sources: ["192.0.2.19"],
        auto_ns: true,
      },
      preview_id: "review",
    },
  ]);
});
test("unknown rollout stops, progress and explicit recovery remain available", async ({
  page,
}) => {
  const calls = await setup(page, { partial: true });
  await review(page);
  await expect(page.getByText(/inspect drift/)).toBeVisible();
  for (const text of ["Applied: one.", "Unknown: two.", "Unattempted: three."])
    await expect(page.getByText(text, { exact: true })).toBeVisible();
  await button(page, "Check AXFR drift").press("Enter");
  await button(page, "Resync AXFR sources").press("Enter");
  expect(calls.filter((c) => c.method === "PUT")).toHaveLength(1);
  expect(calls.some((c) => c.path.endsWith("/resync"))).toBe(false);
  await button(page, "Confirm resync").press("Enter");
  await expect(button(page, "Resync AXFR sources")).toHaveCount(0);
  await expect(page.getByText("Unknown: two.")).toHaveCount(0);
  await expect(page.getByText("Applied: one.")).toBeVisible();
  expect(
    calls.filter((c) => c.path === groups + "/resync" && c.method === "POST"),
  ).toHaveLength(1);
});
test("incomplete drift never indicates clean state", async ({ page }) => {
  await setup(page, { incomplete: true });
  await button(page, "Check AXFR drift").click();
  await expect(page.getByText(/Drift unknown/)).toBeVisible();
  await expect(page.getByText(/No zone differences/)).toHaveCount(0);
});
for (const failure of ["empty", "timeout", "network"] as const) {
  test(`uncertain ${failure} switch reloads state without repeating the mutation`, async ({
    page,
  }) => {
    const calls = await setup(page, { off: true, switchFailure: failure });
    await button(page, "Enable AXFR source mode").click();
    await button(page, "Confirm enable").click();
    await expect(
      page.getByLabel("Managed AXFR source mode state"),
    ).toContainText("mode is on");
    await expect(
      page.getByText(/changed 2026-03-01T12:00:00Z by operator/),
    ).toBeVisible();
    expect(calls.filter((c) => c.method !== "GET").map((c) => c.path)).toEqual([
      mode + "/enable",
    ]);
  });
}

test("retrying a failed AXFR read does not reopen confirmation", async ({
  page,
}) => {
  const opts = {
    off: true,
    switchFailure: "timeout" as const,
    loadFailure: false,
  };
  const calls = await setup(page, opts);
  await button(page, "Enable AXFR source mode").click();
  opts.loadFailure = true;
  await button(page, "Confirm enable").click();
  await expect(button(page, "Retry loading")).toBeVisible();
  opts.loadFailure = false;
  await button(page, "Retry loading").click();
  await expect(button(page, "Disable AXFR source mode")).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
});

test("successful usage retry clears the previous page error", async ({
  page,
}) => {
  const opts = { usageFailure: true };
  await setup(page, opts);
  await button(page, "Usage").click();
  await button(page, "Next zones").click();
  await expect(page.getByText(/usage unavailable/)).toBeVisible();
  opts.usageFailure = false;
  await button(page, "Next zones").click();
  await expect(page.getByText("three.")).toBeVisible();
  await expect(page.getByText(/usage unavailable/)).toHaveCount(0);
});

for (const resyncFailure of ["partial", "timeout"] as const) {
  test(`zone reloads after ${resyncFailure} resync without replay`, async ({
    page,
  }) => {
    const calls = await setup(page, { resyncFailure });
    await navigate(page, "zones/one.");
    await expect(page.getByRole("cell", { name: "missing" })).toBeVisible();
    await button(page, "Check AXFR drift").click();
    await button(page, "Resync AXFR sources").click();
    await button(page, "Confirm resync").click();
    const failure =
      resyncFailure === "partial" ? /Failed: one\./ : /Outcome unknown/;
    await expect(page.getByText(failure)).toBeVisible();
    await expect(page.getByRole("cell", { name: "present" })).toHaveCount(2);
    await expect(page.getByText(failure)).toBeVisible();
    expect(
      calls.filter((c) => c.path === zone && c.method === "GET"),
    ).toHaveLength(2);
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
  });
}

test("AXFR page and zone panel retry failed mode reads", async ({ page }) => {
  const options = { loadFailure: true };
  await setup(page, options);
  await expect(button(page, "Retry loading")).toBeVisible();
  options.loadFailure = false;
  await button(page, "Retry loading").click();
  await expect(button(page, "Create source group")).toBeVisible();
  options.loadFailure = true;
  await navigate(page, "zones/one.");
  await expect(button(page, "Retry loading")).toBeVisible();
  options.loadFailure = false;
  await button(page, "Retry loading").click();
  await expect(button(page, "Attach source group")).toBeVisible();
});

test("saved attachment failure refreshes the zone and explains recovery", async ({
  page,
}) => {
  const calls = await setup(page, { zoneFailure: "saved" });
  await navigate(page, "zones/one.");
  await attachWest(page);
  await expect(page.getByText(/attachment change saved.*resync/)).toBeVisible();
  await expect(page.getByText(/Outcome unknown/)).toHaveCount(0);
  await expect(button(page, "Detach West")).toBeVisible();
  expect(calls.filter((c) => c.method !== "GET")).toHaveLength(1);
});

test("uncertain zone changes refresh contributors without replay", async ({
  page,
}) => {
  const calls = await setup(page, { zoneFailure: "timeout" });
  await navigate(page, "zones/one.");
  await attachWest(page);
  await expect(page.getByText(/Outcome unknown/)).toBeVisible();
  await expect(page.getByText("Regional, West, Unmanaged")).toBeVisible();
  await button(page, "Detach West").click();
  await button(page, "Confirm detach").click();
  await expect(
    page.getByRole("dialog").getByText(/Outcome unknown/),
  ).toBeVisible();
  await button(page, "Cancel").click();
  await expect(page.getByText("Regional, Unmanaged")).toBeVisible();
  await button(page, "Remove unmanaged").click();
  await button(page, "Confirm removal").click();
  await expect(
    page.getByRole("dialog").getByText(/Outcome unknown/),
  ).toBeVisible();
  await button(page, "Cancel").click();
  await expect(button(page, "Remove unmanaged")).toHaveCount(0);
  await expect(
    page.getByRole("cell", { name: "Regional", exact: true }),
  ).toHaveCount(2);
  expect(calls.filter((c) => c.method !== "GET").map((c) => c.method)).toEqual([
    "PUT",
    "DELETE",
    "DELETE",
  ]);
});

async function attachWest(page: Page) {
  await button(page, "Attach source group").click();
  await page.getByRole("textbox", { name: "Group prefix" }).fill("West");
  await button(page, "Search source groups").click();
  await button(page, "Source group").click();
  await page.getByRole("option", { name: "West" }).click();
  await button(page, "Save attachment").click();
}

test("zone picker searches beyond first page and shared unmanaged entries survive detach", async ({
  page,
}) => {
  const calls = await setup(page);
  await navigate(page, "zones/one.");
  await attachWest(page);
  await expect(page.getByText("Regional, West, Unmanaged")).toBeVisible();
  await button(page, "Detach West").click();
  await button(page, "Confirm detach").click();
  await expect(page.getByText("Regional, Unmanaged")).toBeVisible();
  await button(page, "Remove unmanaged").click();
  expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
  await button(page, "Confirm removal").click();
  await expect(page.getByText("Unmanaged", { exact: true })).toHaveCount(0);
  await button(page, "Check AXFR drift").click();
  await button(page, "Resync AXFR sources").click();
  await button(page, "Confirm resync").click();
  await expect(page.getByText("Applied: one.")).toBeVisible();
  expect(
    calls.filter((c) => c.method !== "GET").map((c) => [c.method, c.path]),
  ).toEqual([
    ["PUT", zone + "/groups/g2"],
    ["DELETE", zone + "/groups/g2"],
    ["DELETE", zone + "/unmanaged/entry"],
    ["POST", zone + "/resync"],
  ]);
});
