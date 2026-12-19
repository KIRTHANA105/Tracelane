"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { activitySignature, decide, progressOf, type Batch, type PollState, type Progress, type Results } from "@/lib/clearing";
import { describeFailure, request, type Readable } from "@/lib/http";

export type RunPhase = "idle" | "polling" | "finished" | "lost_contact" | "gave_up" | "not_found";

export type BatchRun = {
  phase: RunPhase;
  batch: Batch | null;
  progress: Progress | null;
  elapsedSec: number;
  /** Seconds since the run last did anything (a new attempt or a changed count) that this page saw. */
  idleSec: number;
  problem: Readable | null;
  /** Start polling again (after lost contact or giving up). */
  resume: () => void;
};

/**
 * Polls one batch while it runs: GET /clearing/batches/{id} every second for its status, and every other
 * poll GET /settlement/batches/{id}/results for progress by pass. Stops when the batch is COMPLETED, FAILED or
 * CANCELLED, after three failed polls in a row ("lost contact"), or after ten minutes ("gave up": the batch keeps
 * running on the server). `onFinished` is called once with the final batch. The decisions come from `decide`,
 * which is unit-tested; this hook only does the requests and the timers.
 */
export function useBatchRun(batchId: string | null, onFinished: (b: Batch) => void): BatchRun {
  // Results are tagged with the batch (and polling round) they belong to, so switching batches never shows old ones.
  const [ended, setEnded] = useState<{ key: string; phase: RunPhase } | null>(null);
  const [batch, setBatch] = useState<Batch | null>(null);
  const [progress, setProgress] = useState<{ id: string; value: Progress } | null>(null);
  const [problem, setProblem] = useState<Readable | null>(null);
  const [elapsedSec, setElapsedSec] = useState(0);
  const [idle, setIdle] = useState<{ id: string; sec: number }>({ id: "", sec: 0 });
  const [round, setRound] = useState(0);
  const finishedRef = useRef(onFinished);
  useEffect(() => { finishedRef.current = onFinished; });

  useEffect(() => {
    if (!batchId) return;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let state: PollState = { failures: 0, startedAt: Date.now() };
    let tick = 0;
    const startedAt = state.startedAt;
    let lastSig = "";
    let lastChange = startedAt;

    const poll = async () => {
      tick++;
      const res = await request<Batch>("GET", `/clearing/batches/${batchId}`);
      if (stopped) return;
      let ev: Parameters<typeof decide>[1];
      if (!res.ok) {
        const notFound = res.failure.kind === "http" && res.failure.status === 404;
        setProblem(describeFailure(res.failure));
        ev = { kind: "error", notFound };
      } else {
        setBatch(res.body);
        setProblem(null);
        ev = res.body.status === "RUNNING" ? { kind: "running" } : { kind: "finished" };
        if (res.body.status === "RUNNING" && tick % 2 === 1) {
          const r = await request<Results>("GET", `/settlement/batches/${batchId}/results`);
          if (stopped) return;
          if (r.ok) {
            setProgress({ id: batchId, value: progressOf(r.body.summary) });
            const sig = activitySignature(r.body);
            if (sig !== lastSig) { lastSig = sig; lastChange = Date.now(); }
          }
        }
      }
      const next = decide(state, ev, Date.now());
      state = next.state;
      if (next.decision.action === "continue") { timer = setTimeout(poll, next.decision.delayMs); return; }
      setElapsedSec(Math.floor((Date.now() - startedAt) / 1000));
      setEnded({ key: `${batchId}:${round}`, phase: next.decision.reason });
      if (next.decision.reason === "finished" && res.ok) finishedRef.current(res.body);
    };

    timer = setTimeout(poll, 0);
    const clock = setInterval(() => {
      if (stopped) return;
      const now = Date.now();
      setElapsedSec(Math.floor((now - startedAt) / 1000));
      setIdle({ id: `${batchId}:${round}`, sec: Math.floor((now - lastChange) / 1000) });
    }, 1000);
    return () => { stopped = true; if (timer) clearTimeout(timer); clearInterval(clock); };
  }, [batchId, round]);

  const resume = useCallback(() => { setProblem(null); setRound((r) => r + 1); }, []);
  if (batchId === null) return { phase: "idle", batch: null, progress: null, elapsedSec: 0, idleSec: 0, problem: null, resume };
  const phase: RunPhase = ended?.key === `${batchId}:${round}` ? ended.phase : "polling";
  return {
    phase,
    batch: batch?.id === batchId ? batch : null,
    progress: progress?.id === batchId ? progress.value : null,
    elapsedSec,
    idleSec: idle.id === `${batchId}:${round}` ? idle.sec : 0,
    problem,
    resume,
  };
}
