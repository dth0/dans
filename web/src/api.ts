export class APIError extends Error {
  status: number;
  uncertain: boolean;
  /** Seconds a rate-limited caller should wait; absent otherwise. */
  retryAfter?: number;
  zones?: TSIGKeyZone[];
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
   * The route answers 503 only before anything is forwarded, so a 503 that
   * carries a DANS error body is a definite refusal rather than an unknown
   * outcome.
   */
  unavailableIsRefusal?: boolean;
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
    try {
      const body = await response.json();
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
      !(options.unavailableIsRefusal && response.status === 503 && refused);
    if (
      response.status === 401 &&
      path !== "/dans/session" &&
      typeof window !== "undefined"
    )
      window.dispatchEvent(new Event("console:unauthorized"));
    const failure = new APIError(
      uncertain
        ? "Outcome unknown. Read the current state before another write. This request was not retried."
        : detail,
      response.status,
      uncertain,
    );
    failure.zones = zones;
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
export interface DescribedTSIGKey {
  id: string;
  name: string;
  algorithm: string | null;
  status: "described" | "undescribed" | "orphaned";
  description: string | null;
  description_created_by: string | null;
  description_created_at: string | null;
  description_updated_by: string | null;
  description_updated_at: string | null;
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
  description: string | null;
  description_recorded: boolean;
}
export interface CreateTSIGKey {
  name: string;
  algorithm?: TSIGAlgorithm;
  description: string;
  secret?: string;
}
export interface ZoneTransferKey {
  value: string;
  status: "resolved" | "unresolved";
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
export const tsigKeysPath = "/dans/servers/localhost/tsig-keys";
export const tsigKeyPath = (id: string) =>
  tsigKeysPath + "/" + encodeURIComponent(id);
export const transferKeysPath = (id: string) =>
  "/dans/servers/localhost/zones/" + encodeURIComponent(id) + "/transfer-keys";
export const createTSIGKey = (body: CreateTSIGKey) =>
  request<CreatedTSIGKey>(tsigKeysPath, {
    method: "POST",
    body: JSON.stringify(body),
  });
export const deleteTSIGKey = (id: string) =>
  request<void>(
    tsigKeyPath(id),
    { method: "DELETE" },
    { unavailableIsRefusal: true },
  );
export const putTSIGKeyDescription = (id: string, description: string) =>
  request<DescribedTSIGKey>(tsigKeyPath(id) + "/description", {
    method: "PUT",
    body: JSON.stringify({ description }),
  });
export const deleteTSIGKeyDescription = (id: string) =>
  request<void>(tsigKeyPath(id) + "/description", { method: "DELETE" });
export const revealTSIGKey = (id: string) =>
  request<TSIGSecret>(tsigKeyPath(id) + "/reveal", { method: "POST" });
export const getTSIGKeyUsage = (id: string) =>
  request<{ id: string; name: string; zones: TSIGKeyZone[] }>(
    tsigKeyPath(id) + "/usage",
  );
export const listZoneTransferKeys = (id: string) =>
  request<ZoneTransferKeyList>(transferKeysPath(id));
export const attachZoneTransferKey = (zone: string, key: string) =>
  request<ZoneTransferKeyList>(
    transferKeysPath(zone) + "/" + encodeURIComponent(key),
    { method: "PUT" },
  );
export const detachZoneTransferKey = (zone: string, key: string) =>
  request<ZoneTransferKeyList>(
    transferKeysPath(zone) + "/" + encodeURIComponent(key),
    { method: "DELETE" },
  );
