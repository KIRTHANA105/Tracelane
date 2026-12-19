"use client";

import { useEffect, useState } from "react";
import type { Readable } from "@/lib/http";

/** A pulsing block while something loads. */
export function LoadingBlock({ text = "Loading…" }: { text?: string }) {
  return (
    <div role="status" aria-live="polite" className="flex min-h-24 items-center justify-center gap-3 rounded-2xl border border-dashed border-ink/15 px-6 py-6 text-sm text-ink/55">
      <span className="h-2.5 w-2.5 animate-pulse rounded-full bg-lime" aria-hidden />{text}
    </div>
  );
}

const TONE = {
  error: "border-clay/40 bg-[#f6e0d8] text-[#7d3520]",
  warn: "border-[#e0a458]/60 bg-[#fbf1dd] text-[#6f4a10]",
  info: "border-ink/10 bg-white text-ink/70",
} as const;

/**
 * A readable error with an optional Retry button. With a Retry-After wait the button counts down and stays
 * disabled until the wait is over. `problemKey` must change for every new error so the countdown restarts.
 */
export function ProblemBanner({ problem, problemKey, onRetry, onNewScenario }: {
  problem: Readable; problemKey: string | number; onRetry?: () => void; onNewScenario?: () => void;
}) {
  return (
    <div role="alert" className={`rounded-2xl border px-4 py-3.5 text-[13px] leading-relaxed ${TONE[problem.tone]}`}>
      <p className="text-[14px] font-semibold">{problem.title}</p>
      <p className="mt-1">{problem.detail}</p>
      {(problem.action === "retry" && onRetry) || (problem.action === "new_scenario" && onNewScenario) ? (
        <div className="mt-3 flex flex-wrap gap-2">
          {problem.action === "retry" && onRetry && <RetryButton key={problemKey} wait={problem.retryAfterSec ?? 0} onClick={onRetry} />}
          {problem.action === "new_scenario" && onNewScenario && (
            <button type="button" onClick={onNewScenario} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Copy to a new scenario</button>
          )}
        </div>
      ) : null}
    </div>
  );
}

function RetryButton({ wait, onClick }: { wait: number; onClick: () => void }) {
  const [left, setLeft] = useState(wait);
  useEffect(() => {
    if (wait <= 0) return;
    const id = setInterval(() => setLeft((s) => (s > 0 ? s - 1 : 0)), 1000);
    return () => clearInterval(id);
  }, [wait]);
  return (
    <button type="button" onClick={onClick} disabled={left > 0}
      className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive disabled:opacity-40">
      {left > 0 ? `Try again in ${left} s` : "Try again"}
    </button>
  );
}
