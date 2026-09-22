// Types for the `window.morse` bridge injected by the preload. The renderer
// tsconfig does not see Node types, so the ambient declaration lives here.
export interface MorseBridge {
  platform: NodeJS.Platform
  version: string
}

declare global {
  interface Window {
    morse?: MorseBridge
  }
}

export {}
