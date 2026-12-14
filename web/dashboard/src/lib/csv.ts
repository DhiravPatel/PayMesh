import { downloadText } from './recoveryCodes';

/** A file that cannot be read as CSV. */
export class CsvError extends Error {}

const SEPARATORS = [',', ';', '\t'];

/** The separator that the first line uses most, outside quotes. */
function separatorOf(text: string): string {
  const count = new Map(SEPARATORS.map((s) => [s, 0]));
  let quoted = false;
  for (const c of text) {
    if (c === '"') quoted = !quoted;
    else if (!quoted && (c === '\n' || c === '\r')) break;
    else if (!quoted && count.has(c)) count.set(c, count.get(c)! + 1);
  }
  return SEPARATORS.reduce((best, s) => (count.get(s)! > count.get(best)! ? s : best));
}

/**
 * Parses CSV (RFC 4180): quoted fields, doubled quotes, and separators and line ends inside quotes.
 * Lines end with LF, CRLF or CR; a byte order mark is skipped; the separator is a comma, a
 * semicolon or a tab, whichever the first line uses. Lines without any text are left out.
 */
export function parseCsv(input: string): string[][] {
  // Empty lines before the first one with text, which says the separator.
  const text = input.replace(/^\ufeff/, '').replace(/^(?:[ \t]*(?:\r\n|\n|\r))+/, '');
  const sep = separatorOf(text);
  const records: string[][] = [];
  let record: string[] = [];
  let field = '';
  let quoted = false;
  let start = true; // of a field, or after spaces only: only here does a quote begin a quoted one
  const endField = () => {
    record.push(field);
    field = '';
    start = true;
  };
  const endRecord = () => {
    endField();
    if (record.some((f) => f.trim())) records.push(record);
    record = [];
  };
  for (let i = 0; i < text.length; i++) {
    const c = text[i]!;
    if (quoted) {
      if (c !== '"') field += c;
      else if (text[i + 1] === '"') {
        field += '"';
        i++;
      } else quoted = false;
    } else if (c === '"' && start) {
      // Spaces typed after a separator, as in `499, "Invoice, 7"`, are not part of the text.
      field = '';
      quoted = true;
      start = false;
    } else if (c === sep) endField();
    else if (c === '\n' || c === '\r') {
      if (c === '\r' && text[i + 1] === '\n') i++;
      endRecord();
    } else {
      field += c;
      if (c !== ' ' && c !== '\t') start = false;
    }
  }
  if (quoted) throw new CsvError('A quoted text is not closed. Check the quotes ( " ) in the file.');
  endRecord();
  return records;
}

export type Cell = string | number | null | undefined;

/** One cell. A spreadsheet would run text that starts like a formula; the quote in front keeps it text. */
function csvCell(v: Cell): string {
  if (v === null || v === undefined) return '';
  let s = String(v);
  if (/^[=+\-@\t\r]/.test(s) && !/^-?\d+(\.\d+)?$/.test(s)) s = `'${s}`;
  return /[",;\t\r\n]|^\s|\s$/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
}

/** CSV text that is safe to open in a spreadsheet. */
export function toCsv(rows: Cell[][]): string {
  return rows.map((r) => `${r.map(csvCell).join(',')}\r\n`).join('');
}

/** Saves rows as a CSV file. The byte order mark tells spreadsheets that it is UTF-8. */
export function downloadCsv(filename: string, rows: Cell[][]): void {
  downloadText(filename, `\ufeff${toCsv(rows)}`, 'text/csv');
}
