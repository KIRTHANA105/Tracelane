"use client";

import { useCallback, useRef, useState } from "react";
import { describeFailure, request, type Failure, type FieldError, type Readable } from "@/lib/http";
import { fingerprintOf, keyFor, newKey, type KeyState } from "@/lib/idempotency";
import { mapServerFields, type Errors } from "@/lib/forms";

export type Done<T> = { status: number; body: T; replayed: boolean; key: string | null; n: number };

export type Submitter<T> = {
  busy: boolean;
  done: Done<T> | null;
  failure: Failure | null;
  problem: Readable | null;
  /** The server's field errors, by the form's input names. */
  serverErrors: Errors;
  /** Server field errors the form has no input for. */
  otherFields: FieldError[];
  problemKey: number;
  submit: (path: string, body: unknown, opts?: { idempotent?: boolean }) => Promise<Done<T> | null>;
  /** Forget the last answer and the request key: the next submit is a new request. */
  reset: () => void;
  /** Hide the last error (for example once the person edits a field). */
  clearProblem: () => void;
};

/**
 * One form's POSTs. With `idempotent`, the request carries an Idempotency-Key that stays the same while the
 * request (path and body) stays the same: submitting an unchanged form again is a safe retry that the server
 * answers with the original result and `Idempotency-Replayed: true`. Changing the body gives a new key.
 * `fieldMap` maps the server's field names to the form's inputs.
 */
export function useSubmit<T>(fieldMap: Record<string, string>): Submitter<T> {
  const keyRef = useRef<KeyState>(null);
  const counter = useRef(0);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<Done<T> | null>(null);
  const [fail, setFail] = useState<{ failure: Failure; n: number } | null>(null);

  const submit = useCallback(async (path: string, body: unknown, opts: { idempotent?: boolean } = {}) => {
    let key: string | null = null;
    if (opts.idempotent) {
      const k = keyFor(keyRef.current, fingerprintOf(path, body), newKey);
      keyRef.current = k.state;
      key = k.key;
    }
    setBusy(true);
    setFail(null);
    const res = await request<T>("POST", path, body, key ? { idempotencyKey: key } : {});
    setBusy(false);
    counter.current += 1;
    const n = counter.current;
    if (!res.ok) {
      setFail({ failure: res.failure, n });
      return null;
    }
    const d: Done<T> = { status: res.status, body: res.body, replayed: res.replayed, key, n };
    setDone(d);
    return d;
  }, []);

  const reset = useCallback(() => { keyRef.current = null; setDone(null); setFail(null); }, []);
  const clearProblem = useCallback(() => setFail(null), []);

  const failure = fail?.failure ?? null;
  const mapped = failure && failure.kind === "http" ? mapServerFields(failure.fields, fieldMap) : { byInput: {}, rest: [] };
  return {
    busy, done, failure,
    problem: failure ? describeFailure(failure) : null,
    serverErrors: mapped.byInput,
    otherFields: mapped.rest,
    problemKey: fail?.n ?? 0,
    submit, reset, clearProblem,
  };
}
