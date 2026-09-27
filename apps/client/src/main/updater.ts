import { app } from "electron"
import electronUpdater from "electron-updater"

const { autoUpdater } = electronUpdater

let initialized = false

/**
 * Auto-update wiring (electron-updater). Guarded to packaged builds only —
 * electron-vite dev and the plain-web build have no feed to talk to. When
 * BLOOM_UPDATE_URL is set it is used as a generic-provider feed; without it
 * we log and stay quiet. Errors degrade to a warning, never a crash.
 */
export function initUpdater(): void {
  if (!app.isPackaged || initialized) return
  initialized = true
  const feed = process.env.BLOOM_UPDATE_URL
  if (!feed) {
    console.warn("[updater] BLOOM_UPDATE_URL not set; update checks disabled")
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