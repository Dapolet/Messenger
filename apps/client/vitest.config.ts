import { resolve } from "node:path"
import { defineConfig } from "vitest/config"

// Unit tests (Vitest) for the renderer and the main process.
//
// Two aliases matter here. `@shared` is the one the renderer build already
// wires up. `electron` points at a recording fake: the main-process modules hold
// the path-traversal guard, the keychain refusal and the permission allowlist,
// and none of them can be imported under a test at all without it, because the
// real module only resolves inside a running Electron process.
export default defineConfig({
  resolve: {
    alias: {
      "@shared": resolve(__dirname, "../../packages/shared/gen/ts"),
      electron: resolve(__dirname, "src/test/electron.ts"),
    },
  },
  test: {
    // `.tsx` is included for the component suites, which select jsdom with a
    // per-file `@vitest-environment` docblock so the node-env suites below are
    // unaffected.
    include: [
      "src/renderer/src/**/*.test.ts",
      "src/renderer/src/**/*.test.tsx",
      "src/main/**/*.test.ts",
      "src/preload/**/*.test.ts",
    ],
    environment: "node",
    setupFiles: ["./src/test/setup-dom.ts"],
    exclude: ["node_modules/**", "out/**", "out-dist/**"],
  },
})
