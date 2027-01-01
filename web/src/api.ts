export class APIError extends Error {
  status: number;
  uncertain: boolean;
  /** Seconds a rate-limited caller should wait; absent otherwise. */
  retryAfter?: number;
  zones?: TSIGKeyZone[];
  /** The parsed error body, for routes that report partial progress. */
  body?: unknown;
  constructor(
    message: string,
    status = 0,
    uncertain = false,
    retryAfter?: number,
  ) {
    super(message);
    this.status = status;
    this.uncertain = uncertain;
    this.retryAfter = retryAfter;
  }
}
/**
 * Explains a rate-limit refusal. DANS refuses these before authorization or
 * forwarding, so the request was not applied; the console never retries.
 */
function rateLimitError(
  response: Response,
  errors: string[],
): APIError | undefined {
  const buckets = response.headers.get("X-DANS-RateLimit-Bucket");
  if (!buckets) return undefined;
  if (response.status === 429) {
    const seconds = Number.parseInt(
      response.headers.get("Retry-After") ?? "",
      10,
    );
    const wait =
      seconds > 0
        ? `Wait ${seconds} second${seconds === 1 ? "" : "s"} before trying again.`
        : "Wait before trying again.";
    return new APIError(
      `Rate limit reached (${buckets}). This request was not applied. ${wait}`,
      429,
      false,
      seconds > 0 ? seconds : undefined,
    );
  }
  if (response.status === 413) {
    const value = (name: string) =>
      errors
        .find((entry) => entry.startsWith(name + ": "))
        ?.slice(name.length + 2);
    const cost = value("cost"),
      capacity = value("capacity");
    const sizes =
      cost && capacity ? ` (cost ${cost}, capacity ${capacity})` : "";
    return new APIError(
      `This request exceeds your ${buckets} rate-limit capacity${sizes} and was not applied. Split it into smaller changes or ask an operator to raise your limit.`,
      413,
    );
  }
  return undefined;
}
export interface RequestOptions {
  /**
   * A DANS 503 identifies a definite refusal of the failed step, not an
   * uncertain write. Earlier steps may still have committed.
   */
  unavailableIsRefusal?: boolean;
  /**
   * The route reports a definite upstream failure as a 502 with a DANS error
   * body and an unknown outcome as a 504.
   */
  badGatewayIsDefinite?: boolean;
  /**
   * An unknown outcome keeps the details DANS gave with it, such as what to
   * check before another write.
   */
  uncertainDetail?: boolean;
}
export async function request<T>(
  path: string,
  init: RequestInit = {},
  options: RequestOptions = {},
): Promise<T> {
  const mutation = !["GET", "HEAD"].includes(init.method ?? "GET");
  let response: Response;
  try {
    response = await fetch("/api/v1" + path, {
      ...init,
      credentials: "same-origin",
      redirect: "error",
      cache: "no-store",
      headers: {
        Accept: "application/json",
        ...(init.body ? { "Content-Type": "application/json" } : {}),
        ...init.headers,
      },
    });
  } catch (error) {
    if (error instanceof DOMException && error.name === "AbortError")
      throw error;
    throw new APIError(
      mutation
        ? "Outcome unknown. Read the current state before deciding what to do next. This request was not retried."
        : "Could not reach the API. Try loading again.",
      0,
      mutation,
    );
  }
  if (!response.ok) {
    let detail = response.statusText;
    let errors: string[] = [];
    let zones: TSIGKeyZone[] | undefined;
    let refused = false;
    let parsed: unknown;
    try {
      const body = await response.json();
      parsed = body;
      refused = typeof body.error === "string" && body.error !== "";
      errors = Array.isArray(body.errors) ? body.errors : [];
      zones = Array.isArray(body.zones) ? body.zones : undefined;
      detail = [body.error, ...errors].filter(Boolean).join(" — ") || detail;
    } catch {
      /* The status still identifies an unsuccessful response. */
    }
    const limited = rateLimitError(response, errors);
    if (limited) throw limited;
    const uncertain =
      mutation &&
      (response.status >= 500 || response.status === 408) &&
      !(options.unavailableIsRefusal && response.status === 503 && refused) &&
      !(options.badGatewayIsDefinite && response.status === 502 && refused);
    if (
      response.status === 401 &&
      path !== "/dans/session" &&
      typeof window !== "undefined"
    )
      window.dispatchEvent(new Event("console:unauthorized"));
    const failure = new APIError(
      uncertain
        ? options.uncertainDetail && errors.length
          ? `Outcome unknown. ${errors.join(" ").replace(/\.?$/, ".")} This request was not retried.`
          : "Outcome unknown. Read the current state before another write. This request was not retried."
        : detail,
      response.status,
      uncertain,
    );
    failure.zones = zones;
    failure.body = parsed;
    throw failure;
  }
  if (response.status === 204) return undefined as T;
  try {
    return (await response.json()) as T;
  } catch {
    // A received successful mutation status is conclusive even if its optional body is incomplete.
    if (mutation) return undefined as T;
    throw new APIError(
      "The API response was incomplete. Try loading again.",
      response.status,
    );
  }
}
export function queryPath(path: string, values: Record<string, string>) {
  const query = new URLSearchParams(
    Object.entries(values).filter(([, value]) => value !== ""),
  );
  return path + (path.includes("?") ? "&" : "?") + query;
}
export const zonePath = (id: string) =>
  "/servers/localhost/zones/" + encodeURIComponent(id);
export const browsePath = (id: string) =>
  "/dans/servers/localhost/zones/" + encodeURIComponent(id) + "/rrsets";

export type TSIGAlgorithm = "hmac-sha256" | "hmac-sha384" | "hmac-sha512";
export interface ManagedTSIGKey {
  id: string;
  name: string;
  algorithm: string;
  status: "managed" | "unmanaged";
  description: string | null;
  created_by: string | null;
  created_at: string | null;
  updated_by: string | null;
  updated_at: string | null;
}
export interface TSIGKeyZone {
  id: string;
  name: string;
}
export interface TSIGSecret {
  id: string;
  name: string;
  algorithm: string;
  secret: string;
}
export interface CreatedTSIGKey extends TSIGSecret {
  description: string;
}
export interface CreateTSIGKey {
  name: string;
  algorithm?: TSIGAlgorithm;
  description: string;
  secret?: string;
}
export interface DeletedTSIGKey {
  id: string;
  name: string;
  status: "managed" | "unmanaged";
  detached: TSIGKeyZone[];
}
/** The body of a key deletion that stopped at its first failure. */
export interface TSIGDeleteFailure {
  error: string;
  detached: TSIGKeyZone[];
  failed: TSIGKeyZone[];
}
export interface ZoneTransferKey {
  value: string;
  status: "managed" | "unmanaged" | "missing_upstream";
  key_id: string | null;
  detach_id: string | null;
  name: string | null;
  algorithm: string | null;
  description: string | null;
}
export interface ZoneTransferKeyList {
  zone_id: string;
  items: ZoneTransferKey[];
}
export interface FeatureMode {
  mode: "off" | "on";
  epoch: number;
  enable_allowed: boolean;
  changed_by: string | null;
  changed_at: string | null;
}
export type TSIGMode = FeatureMode;
export interface FeatureModeSwitch extends FeatureMode {
  changed: boolean;
}
export type TSIGModeSwitch = FeatureModeSwitch;
export interface TSIGDriftItem {
  kind: "key" | "attachment";
  status:
    | "missing_upstream"
    | "algorithm_mismatch"
    | "secret_mismatch"
    | "unmanaged";
  key_id: string | null;
  key_name: string | null;
  algorithm: string | null;
  upstream_algorithm: string | null;
  zone_id: string | null;
  zone_name: string | null;
  value: string | null;
}
export interface TSIGDriftReport {
  items: TSIGDriftItem[];
}
export interface TSIGResyncResult {
  applied: TSIGDriftItem[];
  failed: TSIGDriftItem[];
  error: string | null;
}
export const tsigModePath = "/dans/tsig-mode";
export const tsigKeysPath = "/dans/servers/localhost/tsig-keys";
export const tsigKeyPath = (id: string) =>
  tsigKeysPath + "/" + encodeURIComponent(id);
export const transferKeysPath = (id: string) =>
  "/dans/servers/localhost/zones/" + encodeURIComponent(id) + "/transfer-keys";
export const getTSIGMode = () => request<TSIGMode>(tsigModePath);
// A 503 is not a refusal: besides a mode lock timeout, it reports a commit
// whose acknowledgement was lost, after which the switch may have applied.
export const switchTSIGMode = (on: boolean) =>
  request<TSIGModeSwitch>(tsigModePath + (on ? "/enable" : "/disable"), {
    method: "POST",
  });
// Managed TSIG changes answer 503 only when DANS refused before any upstream
// write, 502 when PowerDNS definitely did not apply the failed write, and 504
// when the outcome is unknown, including a change DANS cannot confirm it
// stored.
const managedChange: RequestOptions = {
  unavailableIsRefusal: true,
  badGatewayIsDefinite: true,
  uncertainDetail: true,
};
export const createTSIGKey = (body: CreateTSIGKey) =>
  request<CreatedTSIGKey>(
    tsigKeysPath,
    { method: "POST", body: JSON.stringify(body) },
    managedChange,
  );
// A deletion or resync that stops after partial progress carries that progress
// in its error body: 409 or 503 when the next step was refused before it was
// sent, 502 when PowerDNS rejected it, and 504 when its outcome is unknown.
export const deleteTSIGKey = (id: string) =>
  request<DeletedTSIGKey>(tsigKeyPath(id), { method: "DELETE" }, managedChange);
export const putTSIGKeyDescription = (id: string, description: string) =>
  request<ManagedTSIGKey>(
    tsigKeyPath(id) + "/description",
    { method: "PUT", body: JSON.stringify({ description }) },
    managedChange,
  );
export const rotateTSIGKey = (id: string, secret?: string) =>
  request<TSIGSecret>(
    tsigKeyPath(id) + "/rotate",
    {
      method: "POST",
      ...(secret !== undefined ? { body: JSON.stringify({ secret }) } : {}),
    },
    managedChange,
  );
export const revealTSIGKey = (id: string) =>
  request<TSIGSecret>(
    tsigKeyPath(id) + "/reveal",
    { method: "POST" },
    managedChange,
  );
export const getTSIGKeyUsage = (id: string) =>
  request<{ id: string; name: string; zones: TSIGKeyZone[] }>(
    tsigKeyPath(id) + "/usage",
  );
export const getTSIGKeyDrift = () =>
  request<TSIGDriftReport>(tsigKeysPath + "/drift");
export const resyncTSIGKeys = () =>
  request<TSIGResyncResult>(
    tsigKeysPath + "/resync",
    { method: "POST" },
    managedChange,
  );
export const listZoneTransferKeys = (id: string) =>
  request<ZoneTransferKeyList>(transferKeysPath(id));
export const attachZoneTransferKey = (zone: string, key: string) =>
  request<ZoneTransferKeyList>(
    transferKeysPath(zone) + "/" + encodeURIComponent(key),
    { method: "PUT" },
    managedChange,
  );
export const detachZoneTransferKey = (zone: string, key: string) =>
  request<ZoneTransferKeyList>(
    transferKeysPath(zone) + "/" + encodeURIComponent(key),
    { method: "DELETE" },
    managedChange,
  );
export const getZoneTransferKeyDrift = (zone: string) =>
  request<TSIGDriftReport>(transferKeysPath(zone) + "/drift");
export const resyncZoneTransferKeys = (zone: string) =>
  request<TSIGResyncResult>(
    transferKeysPath(zone) + "/resync",
    { method: "POST" },
    managedChange,
  );

export type AXFRDefinition = {
  name: string;
  description: string;
  sources: string[];
  auto_ns: boolean;
};
export type SourceGroup = AXFRDefinition & { id: string; revision: number };
export type Source = {
  value: string;
  groups: string[];
  unmanaged: boolean;
  remove_id?: string;
  status: "present" | "missing" | "obsolete";
};
export type ZoneSources = {
  zone: string;
  groups: SourceGroup[];
  sources: Source[];
};
export type SourceDelta = {
  zone: string;
  add: string[];
  remove: string[];
  retained: string[];
  unmanaged: string[];
};
export type SourceReport = {
  zones: SourceDelta[];
  next_cursor: string | null;
  preview_id?: string;
};
export type SourceProgress = {
  applied: string[];
  unchanged: string[];
  unattempted: string[];
  failed?: string;
  unknown?: string;
};

const axfrModePath = "/dans/axfr-mode";
export const axfrGroupsPath = "/dans/servers/localhost/axfr-groups";
const axfrGroup = (id: string) => axfrGroupsPath + "/" + encodeURIComponent(id);
const axfrZone = (id: string) =>
  "/dans/servers/localhost/zones/" + encodeURIComponent(id) + "/axfr-sources";
const axfrChange = async <T>(path: string, method: string, body?: unknown) => {
  const result = await request<T>(
    path,
    { method, body: JSON.stringify(body) },
    managedChange,
  );
  if (!result)
    throw new APIError(
      "Incomplete response. Check current state before another change.",
      200,
      true,
    );
  return result;
};
export const sourcesAPI = {
  mode: () => request<FeatureModeSwitch>(axfrModePath),
  switchMode: (on: boolean) =>
    request<FeatureModeSwitch>(
      axfrModePath + (on ? "/enable" : "/disable"),
      { method: "POST" },
      { uncertainDetail: true },
    ),
  create: (def: AXFRDefinition) =>
    axfrChange<SourceGroup>(axfrGroupsPath, "POST", def),
  delete: (id: string) =>
    request<void>(axfrGroup(id), { method: "DELETE" }, managedChange),
  usage: (id: string, cursor: string) =>
    request<{ zones: string[]; next_cursor: string | null }>(
      queryPath(axfrGroup(id) + "/usage", { cursor }),
    ),
  preview: (id: string, def: AXFRDefinition, cursor: string) =>
    axfrChange<SourceReport>(
      queryPath(axfrGroup(id) + "/preview", { cursor }),
      "POST",
      def,
    ),
  update: (id: string, definition: AXFRDefinition, preview_id: string) =>
    axfrChange<SourceProgress>(axfrGroup(id), "PUT", {
      definition,
      preview_id,
    }),
  zone: (id: string) => request<ZoneSources>(axfrZone(id)),
  attach: (id: string, g: string) =>
    axfrChange<ZoneSources>(
      axfrZone(id) + "/groups/" + encodeURIComponent(g),
      "PUT",
    ),
  detach: (id: string, g: string) =>
    axfrChange<ZoneSources>(
      axfrZone(id) + "/groups/" + encodeURIComponent(g),
      "DELETE",
    ),
  remove: (id: string, source: string) =>
    axfrChange<ZoneSources>(
      axfrZone(id) + "/unmanaged/" + encodeURIComponent(source),
      "DELETE",
    ),
  drift: (id: string | undefined, cursor: string) =>
    request<SourceReport>(
      queryPath((id ? axfrZone(id) : axfrGroupsPath) + "/drift", { cursor }),
    ),
  resync: (id?: string) =>
    axfrChange<SourceProgress>(
      (id ? axfrZone(id) : axfrGroupsPath) + "/resync",
      "POST",
    ),
};
