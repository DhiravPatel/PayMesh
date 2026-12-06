// Size budget check (spec 13.4): the core checkout.js bundle must be <= 40 KB gzipped.
// Usage: node scripts/size.mjs [file]  (exits 1 when the budget is exceeded or the file is missing)
import { gzipSync } from "node:zlib";
import { readFileSync, existsSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

export const BUDGET_BYTES = 40 * 1024;

export function checkSize(file) {
  if (!existsSync(file)) {
    console.error(`size: ${file} not found; run "npm run build" first`);
    return false;
  }
  const raw = readFileSync(file);
  const gz = gzipSync(raw, { level: 9 }).length;
  const pct = ((gz / BUDGET_BYTES) * 100).toFixed(1);
  const ok = gz <= BUDGET_BYTES;
  console.log(`size: ${raw.length} B raw, ${gz} B gzipped (${pct}% of ${BUDGET_BYTES} B budget) ${ok ? "OK" : "OVER BUDGET"}`);
  return ok;
}

const self = fileURLToPath(import.meta.url);
if (process.argv[1] && resolve(process.argv[1]) === self) {
  const root = resolve(dirname(self), "..");
  const file = resolve(root, process.argv[2] || "dist/checkout.js");
  if (!checkSize(file)) process.exit(1);
}
