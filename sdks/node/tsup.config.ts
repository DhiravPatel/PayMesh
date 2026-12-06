import { defineConfig, type Options } from "tsup";

const shared: Options = {
  sourcemap: true,
  clean: false,
  target: "es2022",
  platform: "neutral",
  external: ["node:crypto", "node:buffer"],
  splitting: false,
  treeshake: true,
  removeNodeProtocol: false,
};

export default defineConfig([
  // ESM build + type declarations.
  { ...shared, entry: { index: "src/index.ts" }, format: ["esm"], dts: true },
  // CJS build: module.exports is the PayMesh class, with every named export attached.
  { ...shared, entry: { index: "src/cjs.ts" }, format: ["cjs"], dts: false },
]);
