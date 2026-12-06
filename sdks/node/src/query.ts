/**
 * Query-string encoding used by PayMesh:
 * scalars `k=v`, booleans `true|false`, arrays `k[]=v`, nested objects `k[sub]=v`
 * (e.g. `expand[]=attempts`, `created[gte]=2026-12-01T00:00:00Z`). `undefined`/`null` are skipped.
 */
export function encodeQuery(params: Record<string, unknown> | undefined): string {
  if (!params) return "";
  const parts: string[] = [];
  const add = (key: string, value: unknown): void => {
    if (value === undefined || value === null) return;
    if (Array.isArray(value)) {
      for (const v of value) add(`${key}[]`, v);
      return;
    }
    if (value instanceof Date) {
      parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(value.toISOString())}`);
      return;
    }
    if (typeof value === "object") {
      for (const [k, v] of Object.entries(value as Record<string, unknown>)) add(`${key}[${k}]`, v);
      return;
    }
    parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(String(value))}`);
  };
  for (const [k, v] of Object.entries(params)) add(k, v);
  return parts.join("&");
}
