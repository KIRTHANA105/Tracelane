// A small CSV writer (RFC 4180) for the report exports. Pure functions, unit-tested.
//
// Two kinds of cell exist, on purpose:
//   * text   - any string. It is quoted when needed, and neutralised if a spreadsheet could read it as a formula.
//   * number - built only by num() or decimal(), which accept integers and plain decimals and nothing else. These are
//              written as they are, so a negative amount such as -500 stays a number and is not mistaken for text.
// Text can therefore never be turned into a "number" cell by accident, which is what keeps the formula guard sound.

export type NumberCell = { readonly number: string };
export type Cell = string | NumberCell;

/** An integer amount or count (number or bigint) as a number cell. Never a float. */
export function num(value: bigint | number): NumberCell {
  if (typeof value === "number" && !Number.isSafeInteger(value)) throw new RangeError(`${value} is not a safe integer`);
  return { number: String(value) };
}

/** A plain decimal string such as "1234.50" or "-0.07" (the rupee form of an amount) as a number cell. */
export function decimal(text: string): NumberCell {
  if (!/^-?\d+(\.\d+)?$/.test(text)) throw new RangeError(`"${text}" is not a plain decimal number`);
  return { number: text };
}

// Characters that make Excel, LibreOffice and Google Sheets read a cell as a formula (OWASP "CSV injection"), plus
// line feed. Checked on the first character that is not a space, because some importers trim leading spaces.
const FORMULA_START = /^[ ]*[=+\-@\t\r\n]/;

/**
 * Stops a text cell being run as a formula by putting an apostrophe in front of it. A spreadsheet then shows the
 * original text; the apostrophe is the price of that and is visible in the raw file.
 */
export function guardFormula(text: string): string {
  return FORMULA_START.test(text) ? `'${text}` : text;
}

/** RFC 4180 field: wrapped in quotes when it holds a comma, quote, CR or LF, and quotes doubled. */
export function quoteField(text: string): string {
  return /[",\r\n]/.test(text) ? `"${text.replaceAll('"', '""')}"` : text;
}

export function cellText(cell: Cell): string {
  return typeof cell === "string" ? quoteField(guardFormula(cell)) : cell.number;
}

/**
 * Rows to CSV text. Records end with CRLF (RFC 4180). Short rows are padded with empty fields up to the widest row, so
 * every record has the same number of fields, as the RFC asks and as importers prefer.
 */
export function toCsv(rows: readonly (readonly Cell[])[]): string {
  const width = rows.reduce((w, r) => Math.max(w, r.length), 0);
  return rows
    .map((r) => [...r.map(cellText), ...Array<string>(width - r.length).fill("")].join(",") + "\r\n")
    .join("");
}

/** The UTF-8 byte order mark. Excel needs it to read non-ASCII text (a bank name) as UTF-8 and not as ANSI. */
export const BOM = "﻿";
