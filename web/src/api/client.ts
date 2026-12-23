export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string, public hint?: string, public operationId?: string) {
    super(message);
  }
}

// The panel signs people out when any request is refused.
let onUnauthorized: () => void = () => {};

export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

export async function call<T>(method: string, path: string, body?: unknown, idempotent = false): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  // A fresh key per user action: a retried request never acts twice.
  if (idempotent) headers["Idempotency-Key"] = crypto.randomUUID();
  const res = await fetch("/api/v1" + path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  if (res.status === 204) return undefined as T;
  const data = await res.json().catch(() => null);
  if (!res.ok) {
    const e = data?.error ?? {};
    if (res.status === 401 && e.code === "unauthorized") onUnauthorized();
    throw new ApiError(res.status, e.code ?? "http_" + res.status, e.message ?? res.statusText, e.hint, e.operationId);
  }
  return data as T;
}
