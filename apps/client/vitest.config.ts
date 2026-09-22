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
    include: ["src/renderer/src/**/*.test.ts"],
    environment: "node",
  },
})