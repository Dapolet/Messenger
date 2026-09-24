import type { MorseBridge } from "./api"

// Ambient declaration for the `window.morse` bridge injected by the preload.
// Lives here so the preload's own project types the bridge it implements;
// tsconfig.web.json also includes this file so the renderer sees the exact
// same shape (and api.ts never has to cast through `any`).
declare global {
  interface Window {
    morse?: MorseBridge
  }
}

export {}