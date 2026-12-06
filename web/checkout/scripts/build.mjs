// Bundles src/index.ts into a single minified IIFE (dist/checkout.js), writes the
// Subresource Integrity hash (dist/checkout.js.sri, sha384) and enforces the size budget.
import { build } from "esbuild";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync, mkdirSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { checkSize } from "./size.mjs";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const pkg = JSON.parse(readFileSync(resolve(root, "package.json"), "utf8"));
const outfile = resolve(root, "dist/checkout.js");
mkdirSync(dirname(outfile), { recursive: true });

await build({
  entryPoints: [resolve(root, "src/index.ts")],
  bundle: true,
  format: "iife",
  platform: "browser",
  target: ["es2018"],
  minify: true,
  legalComments: "none",
  charset: "utf8",
  define: { __PAYMESH_CHECKOUT_VERSION__: JSON.stringify(pkg.version) },
  outfile,
});

const bytes = readFileSync(outfile);
const sri = "sha384-" + createHash("sha384").update(bytes).digest("base64");
writeFileSync(outfile + ".sri", sri + "\n");
console.log(`dist/checkout.js ${bytes.length} bytes, ${sri}`);

if (!checkSize(outfile)) process.exit(1);
