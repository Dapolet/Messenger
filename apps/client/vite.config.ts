import { resolve } from "node:path"
import { defineConfig } from "vite"
import tailwindcss from "@tailwindcss/vite"

// Plain-web dev/build for `pnpm dev:web`. The renderer is normally compiled by
// electron-vite (see electron.vite.config.ts), but a bare `vite dev` in a
// browser tab would run without that config: the Tailwind plugin would be
// missing, `@import "tailwindcss"` in style.css would be emitted verbatim, and
// every rule would be dropped by the browser. Mirror the renderer build here so
// the web version gets the same CSS pipeline as the desktop app.
export default defineConfig({
  root: resolve("src/renderer"),
  plugins: [tailwindcss()],
  resolve: {
    alias: {
      "@shared": resolve("../../packages/shared/gen/ts"),
    },
  },
  server: {
    // A dev session must not advertise the renderer on the LAN; only the
    // developer's own browser (or Electron) may reach it.
    host: "127.0.0.1",
  },
  build: {
    // Kept out of out/ so electron-builder's `out/**` glob doesn't swallow it.
    outDir: resolve("dist-web"),
    emptyOutDir: true,
  },
})