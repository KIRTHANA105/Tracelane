// Idempotency-Key handling for the forms that create things (POST /payments, POST /accounts/{id}/liquidity).
// The server replays an answer when the same key arrives with the same request, and refuses the same key with a
// different request. So a form keeps one key per request: the same contents reuse the key (a retry is safe, a
// double click cannot create twice), changed contents get a new key. Pure apart from newKey(), which an event
// handler calls (never render).

export type KeyState = { fingerprint: string; key: string } | null;

/** The key to send for this request, and the state to remember. `make` creates a fresh key. */
export function keyFor(prev: KeyState, fingerprint: string, make: () => string): { key: string; state: KeyState } {
  if (prev !== null && prev.fingerprint === fingerprint) return { key: prev.key, state: prev };
  const key = make();
  return { key, state: { fingerprint, key } };
}

/** What the server accepts: 1 to 255 printable ASCII characters, no spaces. */
export const KEY_PATTERN = /^[\x21-\x7e]{1,255}$/;

/** A random key from the browser's secure random source. getRandomValues also works on plain-http LAN addresses. */
export function newKey(): string {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return `tl-${Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("")}`;
}

/** The identity of a request: where it goes and exactly what it carries. */
export function fingerprintOf(path: string, body: unknown): string {
  return `${path}\n${JSON.stringify(body)}`;
}
