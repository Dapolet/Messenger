import { resolve } from "node:path"
import { defineConfig } from "vitest/config"

// Renderer unit tests (Vitest). The renderer is plain TS + protobuf; the only
// aliases needed are the ones the renderer build already wires up.
export default defineConfig({
  resolve: {
    alias: {
      "@shared": resolve(__dirname, "../../packages/shared/gen/ts"),
    },
  },
  test: {
    // Main-process pure modules are included too: they are plain TS with no
    // Electron import, so they load under Vitest without a DOM.
    include: ["src/renderer/src/**/*.test.ts", "src/main/**/*.test.ts"],
    environment: "node",
  },
})