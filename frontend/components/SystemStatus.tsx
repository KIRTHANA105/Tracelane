"use client";

import { useCallback, useEffect, useState } from "react";
import { getJSON, isApiError, type ApiResult, type HealthResponse, type ReadyResponse } from "@/lib/api";
import { StatusCard, type Tone } from "@/components/StatusCard";

const POLL_MS = 5000;

type Snapshot = {
  health: ApiResult<HealthResponse>;
  ready: ApiResult<ReadyResponse>;
  checkedAt: Date;
};

function toneOf(r: ApiResult<unknown> | undefined, okStatus = 200): Tone {
  if (!r) return "pending";
  return r.kind === "response" && r.httpStatus === okStatus ? "ok" : "fail";
}

function ErrorLine({ result }: { result: ApiResult<unknown> }) {
  if (result.kind === "network_error") {
    return <p className="text-red-700">Network error: {result.message}</p>;
  }
  if (isApiError(result.body)) {
    return (
      <p className="text-red-700">
        <span className="font-mono">{result.body.error.code}</span>: {result.body.error.message}
      </p>
    );
  }
  return null;
}

export function SystemStatus() {
  const [snap, setSnap] = useState<Snapshot | null>(null);
  const [loading, setLoading] = useState(false);

  const refresh = useCallback(async () => {
    setLoading(true);
    const [health, ready] = await Promise.all([
      getJSON<HealthResponse>("/health"),
      getJSON<ReadyResponse>("/ready"),
    ]);
    setSnap({ health, ready, checkedAt: new Date() });
    setLoading(false);
  }, []);

  useEffect(() => {
    let cancelled = false;
    const tick = async () => {
      if (!cancelled) await refresh();
    };
    void tick();
    const id = setInterval(tick, POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(id);
    };
  }, [refresh]);

  const health = snap?.health;
  const ready = snap?.ready;
  const readyBody = ready?.kind === "response" && ready.body && !isApiError(ready.body) ? ready.body : null;
  const healthBody = health?.kind === "response" && health.body && !isApiError(health.body) ? health.body : null;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-sm text-slate-600">
          {snap ? (
            <>
              Last checked <time dateTime={snap.checkedAt.toISOString()}>{snap.checkedAt.toLocaleTimeString()}</time>
              {" · "}refreshes every {POLL_MS / 1000}s
            </>
          ) : (
            "Checking backend…"
          )}
        </p>
        <button
          type="button"
          onClick={() => void refresh()}
          disabled={loading}
          className="rounded-md bg-blue-700 px-3 py-1.5 text-sm font-medium text-white hover:bg-blue-800 disabled:cursor-not-allowed disabled:bg-slate-400"
        >
          {loading ? "Checking…" : "Check now"}
        </button>
      </div>

      <StatusCard
        title="API liveness"
        endpoint="/api/v1/health"
        tone={toneOf(health)}
        httpStatus={health?.kind === "response" ? health.httpStatus : undefined}
      >
        {healthBody && (
          <p>
            Service <span className="font-mono">{healthBody.service}</span> is up
            {healthBody.simulated && " (simulation environment)"}.
          </p>
        )}
        {health && !healthBody && <ErrorLine result={health} />}
      </StatusCard>

      <StatusCard
        title="Readiness (database and schema)"
        endpoint="/api/v1/ready"
        tone={toneOf(ready)}
        httpStatus={ready?.kind === "response" ? ready.httpStatus : undefined}
      >
        {readyBody && (
          <table className="w-full text-left text-sm">
            <thead>
              <tr className="border-b border-slate-200 text-xs uppercase tracking-wide text-slate-500">
                <th className="py-1.5 font-medium">Check</th>
                <th className="py-1.5 font-medium">Result</th>
                <th className="py-1.5 font-medium">Detail</th>
              </tr>
            </thead>
            <tbody>
              {Object.entries(readyBody.checks).map(([name, c]) => (
                <tr key={name} className="border-b border-slate-100 last:border-0">
                  <td className="py-1.5 font-mono">{name}</td>
                  <td className={`py-1.5 font-medium ${c.status === "ok" ? "text-emerald-700" : "text-red-700"}`}>
                    {c.status.toUpperCase()}
                  </td>
                  <td className="py-1.5 text-slate-600">{c.detail ?? "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {ready && !readyBody && <ErrorLine result={ready} />}
      </StatusCard>
    </div>
  );
}
