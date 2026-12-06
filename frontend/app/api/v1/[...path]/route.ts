// Server-side proxy: browser -> Next.js (/api/v1/*) -> Go backend (/api/v1/*).
// BACKEND_URL is read at request time (not baked in at build time like
// next.config rewrites), so the same image works in Docker and locally, and the
// backend address is never exposed to the browser. No CORS needed.
import type { NextRequest } from "next/server";

const TIMEOUT_MS = 5000;

function backendURL(): string {
  return (process.env.BACKEND_URL ?? "http://localhost:8080").replace(/\/+$/, "");
}

export async function GET(request: NextRequest, ctx: RouteContext<"/api/v1/[...path]">) {
  const { path } = await ctx.params;
  const target = `${backendURL()}/api/v1/${path.map(encodeURIComponent).join("/")}${request.nextUrl.search}`;

  try {
    const upstream = await fetch(target, {
      method: "GET",
      headers: { Accept: "application/json" },
      cache: "no-store",
      signal: AbortSignal.timeout(TIMEOUT_MS),
    });
    return new Response(upstream.body, {
      status: upstream.status,
      headers: {
        "Content-Type": upstream.headers.get("Content-Type") ?? "application/json",
        "Cache-Control": "no-store",
      },
    });
  } catch (err) {
    console.error("backend proxy error", { target, error: String(err) });
    return Response.json(
      { error: { code: "backend_unreachable", message: "The ClearSet backend could not be reached." } },
      { status: 502, headers: { "Cache-Control": "no-store" } },
    );
  }
}
