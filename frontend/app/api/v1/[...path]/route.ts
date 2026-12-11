// Server-side proxy: browser -> Next.js (/api/v1/*) -> Go backend (/api/v1/*).
// BACKEND_URL is read at request time (not baked in at build time like
// next.config rewrites), so the same image works in Docker and locally, and the
// backend address is never exposed to the browser. No CORS needed.
//
// Every method is forwarded so the backend stays the single authority on
// routing: an unsupported method gets the backend's JSON 405, not a Next.js one.
import type { NextRequest } from "next/server";

// Above the backend's 25 s request deadline, so the backend answers first
// (with 503 service_busy if it ran out of time) and the proxy's own 502
// backend_unreachable is left for a backend that does not answer at all.
const TIMEOUT_MS = 30_000;
const MAX_BODY_BYTES = 64 * 1024; // same limit as the Go backend

// Only these headers cross the proxy. Cookies and auth headers are not forwarded yet.
const FORWARD_REQUEST_HEADERS = ["accept", "content-type", "idempotency-key"];
// retry-after: 429 run_capacity_reached and 503 service_busy tell clients when to retry.
const FORWARD_RESPONSE_HEADERS = ["content-type", "location", "allow", "idempotency-replayed", "retry-after"];

type Ctx = RouteContext<"/api/v1/[...path]">;

function backendURL(): string {
  return (process.env.BACKEND_URL ?? "http://localhost:8080").replace(/\/+$/, "");
}

function errorResponse(status: number, code: string, message: string): Response {
  return Response.json({ error: { code, message } }, { status, headers: { "Cache-Control": "no-store" } });
}

async function forward(request: NextRequest, ctx: Ctx): Promise<Response> {
  const { path } = await ctx.params;
  const target = `${backendURL()}/api/v1/${path.map(encodeURIComponent).join("/")}${request.nextUrl.search}`;

  const headers = new Headers();
  for (const name of FORWARD_REQUEST_HEADERS) {
    const value = request.headers.get(name);
    if (value !== null) headers.set(name, value);
  }

  let body: ArrayBuffer | undefined;
  if (request.method !== "GET" && request.method !== "HEAD") {
    const declared = Number(request.headers.get("content-length") ?? "0");
    if (declared > MAX_BODY_BYTES) {
      return errorResponse(413, "request_too_large", `request body must not exceed ${MAX_BODY_BYTES} bytes`);
    }
    body = await request.arrayBuffer();
    if (body.byteLength > MAX_BODY_BYTES) {
      return errorResponse(413, "request_too_large", `request body must not exceed ${MAX_BODY_BYTES} bytes`);
    }
  }

  try {
    const upstream = await fetch(target, {
      method: request.method,
      headers,
      body,
      cache: "no-store",
      redirect: "manual",
      signal: AbortSignal.timeout(TIMEOUT_MS),
    });
    const responseHeaders = new Headers({ "Cache-Control": "no-store" });
    for (const name of FORWARD_RESPONSE_HEADERS) {
      const value = upstream.headers.get(name);
      if (value !== null) responseHeaders.set(name, value);
    }
    return new Response(upstream.body, { status: upstream.status, headers: responseHeaders });
  } catch (err) {
    console.error("backend proxy error", { method: request.method, target, error: String(err) });
    return errorResponse(502, "backend_unreachable", "The ClearSet backend could not be reached.");
  }
}

export const GET = forward;
export const POST = forward;
export const PATCH = forward;
export const PUT = forward;
export const DELETE = forward;
