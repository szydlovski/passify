export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string, public hint?: string, public operationId?: string) {
    super(message);
  }
}

// A read that takes longer than this has failed: the view says so and offers
// to try again instead of waiting forever. Changes are never cut off.
const READ_TIMEOUT_MS = 60_000;

// The panel signs people out when any request is refused.
let onUnauthorized: () => void = () => {};

export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

// crypto.randomUUID is missing on http://<server address>:7171, a plain-HTTP
// address that isn't localhost.
const newKey = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");

export async function call<T>(method: string, path: string, body?: unknown, idempotent = false, timeout = READ_TIMEOUT_MS): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  // A fresh key per user action: a retried request never acts twice.
  if (idempotent) headers["Idempotency-Key"] = newKey();
  const read = method === "GET";
  let res: Response;
  let data;
  try {
    res = await fetch("/api/v1" + path, {
      method, headers, body: body === undefined ? undefined : JSON.stringify(body),
      signal: read ? AbortSignal.timeout(timeout) : undefined,
    });
    if (res.status === 204) return undefined as T;
    data = await res.json().catch((e) => { if (e instanceof DOMException) throw e; return null; });
  } catch (e) {
    if (e instanceof DOMException && e.name === "TimeoutError") throw new ApiError(0, "timeout", "Passify didn't answer in time");
    throw new ApiError(0, "network", "can't reach Passify", "check your connection; the panel keeps trying");
  }
  if (!res.ok) {
    const e = data?.error ?? {};
    if (res.status === 401 && e.code === "unauthorized") onUnauthorized();
    throw new ApiError(res.status, e.code ?? "http_" + res.status, e.message ?? (res.statusText || `Passify answered with error ${res.status}`), e.hint, e.operationId);
  }
  return data as T;
}
