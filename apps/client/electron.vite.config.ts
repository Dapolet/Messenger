import { resolve } from "node:path";
import { defineConfig } from "electron-vite";
import { externalizeDepsPlugin } from "electron-vite";
import tailwindcss from "@tailwindcss/vite";

// electron-vite orchestrates the three build targets this repo needs: a Node
// main process, a sandboxed preload, and a Chromium renderer. The renderer
// bundle is emitted for plain web first (pnpm dev:web) so the same code runs
// in a browser tab during development, then repackaged into Electron with
// `pnpm dev:desktop`.
export default defineConfig({
  main: {
    plugins: [externalizeDepsPlugin()],
    build: {
      lib: {
        entry: resolve("src/main/index.ts"),
      },
    },
  },
  preload: {
    plugins: [externalizeDepsPlugin()],
    build: {
      lib: {
        entry: resolve("src/preload/index.ts"),
      },
      rollupOptions: {
        // Sandboxed preloads run through a CJS require() polyfill without an
        // ESM context, so the preload must be emitted as CommonJS even though
        // the rest of the package is "type": "module".
        output: {
          format: "cjs",
        },
      },
    },
  },
  renderer: {
    root: resolve("src/renderer"),
    plugins: [tailwindcss()],
    resolve: {
      alias: {
        "@shared": resolve("../../packages/shared/gen/ts"),
      },
    },
    server: {
      // Bind the dev renderer to loopback: Electron is the only client it
      // serves, and nothing on the LAN should be able to reach it.
      host: "127.0.0.1",
    },
    build: {
      rollupOptions: {
        input: resolve("src/renderer/index.html"),
      },
    },
  },
})
