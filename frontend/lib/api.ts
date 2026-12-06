// Typed client for the ClearSet backend (via the same-origin /api/v1 proxy).

export type HealthResponse = {
  status: string;
  service: string;
  simulated: boolean;
};

export type CheckResult = { status: "ok" | "fail"; detail?: string };

export type ReadyResponse = {
  status: "ready" | "not_ready";
  checks: Record<string, CheckResult>;
};

export type ApiErrorBody = { error: { code: string; message: string } };

/** Outcome of one request: either an HTTP response (any status) or a network failure. */
export type ApiResult<T> =
  | { kind: "response"; httpStatus: number; body: T | ApiErrorBody | null }
  | { kind: "network_error"; message: string };

export async function getJSON<T>(path: string): Promise<ApiResult<T>> {
  try {
    const res = await fetch(`/api/v1${path}`, { cache: "no-store", headers: { Accept: "application/json" } });
    let body: T | ApiErrorBody | null = null;
    try {
      body = (await res.json()) as T | ApiErrorBody;
    } catch {
      body = null;
    }
    return { kind: "response", httpStatus: res.status, body };
  } catch (err) {
    return { kind: "network_error", message: err instanceof Error ? err.message : String(err) };
  }
}

export function isApiError(body: unknown): body is ApiErrorBody {
  return typeof body === "object" && body !== null && "error" in body;
}
