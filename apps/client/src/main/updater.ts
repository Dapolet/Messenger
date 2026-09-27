import { app } from "electron"
import electronUpdater from "electron-updater"

const { autoUpdater } = electronUpdater

// GitHub's `releases/latest/download` endpoint serves the electron-builder
// metadata (latest-mac.yml, latest.yml, latest-linux.yml) that the release
// workflow uploads next to each installer, so a shipped build can find its own
// channel with no configuration. BLOOM_UPDATE_URL overrides it for a staging
// feed or a self-hosted mirror; setting it empty disables updates.
const DEFAULT_UPDATE_FEED = "https://github.com/Dapolet/Messenger/releases/latest/download"

let initialized = false

/**
 * Auto-update wiring (electron-updater). Guarded to packaged builds only —
 * electron-vite dev and the plain-web build have no feed to talk to. The feed is
 * this repository's releases unless BLOOM_UPDATE_URL says otherwise. Errors
 * degrade to a warning, never a crash.
 */
export function initUpdater(): void {
  if (!app.isPackaged || initialized) return
  initialized = true
  const feed = process.env.BLOOM_UPDATE_URL ?? DEFAULT_UPDATE_FEED
  if (!feed) {
    console.warn("[updater] BLOOM_UPDATE_URL is empty; update checks disabled")
    return
  }
  autoUpdater.autoDownload = false
  autoUpdater.setFeedURL({ provider: "generic", url: feed })
  autoUpdater.on("error", (err) => console.warn("[updater]", err?.message ?? err))
  autoUpdater.on("update-available", () => void autoUpdater.downloadUpdate())
  autoUpdater.on("update-downloaded", () => autoUpdater.quitAndInstall())
  setTimeout(() => {
    void autoUpdater.checkForUpdates().catch(() => {
      /* the error event already logged it */
    })
  }, 15_000)
}