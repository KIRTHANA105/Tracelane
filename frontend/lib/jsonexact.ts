// JSON.parse reads every number as a double, which holds integers exactly only up to 2^53 - 1 (about 9.007e15 paise,
// 90 trillion rupees). The API can send larger sums (a total of a few maximum-size payments), and a double would round
// them silently. This parser keeps such integers exact as BigInt.
//
// Two ways, same result:
//   * native: the reviver is given the source text of each number (Chrome 114+, Firefox 135+, Safari 18.4+, Node 21+);
//   * scanner: where that is missing, the text is scanned once, outside of strings, and every integer literal beyond the
//     safe range is rewritten as a tagged string that the reviver turns into a BigInt.
// Only if neither can work (the tag already appears in the input, which a real API never sends) does a value stay a
// double; it is then counted in `unsafe`, so the caller can say that it may be off.

export type ReviverContext = { source?: string };
/** `tagged`: the text went through tagBigIntegers, so strings that start with the tag are ours. */
export type ExactState = { unsafe: number; tagged?: boolean };

const TAG = "\\u0000big:"; // as it is written inside JSON text: six characters, then "big:"
const TAG_VALUE = "\u0000big:"; // as the parsed string starts

/** The reviver; exported so each path can be tested. */
export function exactReviver(state: ExactState) {
  return (_key: string, value: unknown, context?: ReviverContext): unknown => {
    if (state.tagged && typeof value === "string" && value.startsWith(TAG_VALUE)) return BigInt(value.slice(TAG_VALUE.length));
    if (typeof value === "number" && Number.isInteger(value) && !Number.isSafeInteger(value)) {
      if (context?.source !== undefined && /^-?\d+$/.test(context.source)) return BigInt(context.source);
      state.unsafe++;
    }
    return value;
  };
}

/** Whether this runtime hands the reviver the source text of numbers. */
export const NATIVE_SOURCE: boolean = (() => {
  try {
    let seen = false;
    JSON.parse("1", (_k, v, c?: ReviverContext) => { seen = c?.source === "1"; return v; });
    return seen;
  } catch {
    return false;
  }
})();

const NUMBER = /-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/y;
const MAX_SAFE = BigInt(Number.MAX_SAFE_INTEGER);

/**
 * Rewrites every integer literal outside of a string that a double cannot hold as the tagged string "\u0000big:<digits>".
 * Strings, decimals and exponent forms are left alone. Returns null if the tag is already in the text.
 */
export function tagBigIntegers(text: string): string | null {
  if (text.includes(TAG)) return null;
  const out: string[] = [];
  let last = 0;
  for (let i = 0; i < text.length; ) {
    const ch = text.charCodeAt(i);
    if (ch === 0x22 /* " */) {
      i++;
      while (i < text.length && text.charCodeAt(i) !== 0x22) i += text.charCodeAt(i) === 0x5c /* \ */ ? 2 : 1;
      i++;
    } else if (ch === 0x2d || (ch >= 0x30 && ch <= 0x39)) {
      NUMBER.lastIndex = i;
      const m = NUMBER.exec(text);
      if (!m) { i++; continue; }
      const token = m[0];
      if (/^-?\d{16,}$/.test(token)) {
        const n = BigInt(token);
        if (n > MAX_SAFE || n < -MAX_SAFE) { out.push(text.slice(last, i), `"${TAG}${token}"`); last = i + token.length; }
      }
      i += token.length;
    } else {
      i++;
    }
  }
  out.push(text.slice(last));
  return out.join("");
}

/**
 * Parses JSON keeping integers above 2^53 exact (as bigint). `unsafe` counts integers that could not be kept exact.
 * Integers within the safe range stay plain numbers, so callers see no change for ordinary values.
 * `native` picks the path; the default is whatever this runtime supports.
 */
export function parseJsonExact(text: string, native: boolean = NATIVE_SOURCE): { value: unknown; unsafe: number } {
  const state: ExactState = { unsafe: 0 };
  const tagged = native ? null : tagBigIntegers(text);
  state.tagged = tagged !== null;
  const value = JSON.parse(tagged ?? text, exactReviver(state));
  return { value, unsafe: state.unsafe };
}
