import { app, ipcMain, type BrowserWindow } from "electron"
import { clearRefreshToken, loadRefreshToken, saveRefreshToken } from "./auth"
import { showNotification } from "./notifications"
import { setUnreadCount } from "./tray"
import type { MorseNotificationRequest } from "../preload/api"

/**
 * Registers every IPC channel the preload bridges. Token channels stay
 * synchronous (sendSync) so session restore can read the keychain in a single
 * tick; everything bulkier uses invoke/handle. The window accessor is wired
 * lazily because the window may not exist yet when handlers register.
 */
export function registerIpc(getWindow: () => BrowserWindow | null): void {
  ipcMain.on("morse:get-refresh-token", (e) => {
    e.returnValue = loadRefreshToken()
  })
  ipcMain.on("morse:set-refresh-token", (e, token: string) => {
    try {
      saveRefreshToken(token)
      e.returnValue = true
    } catch {
      e.returnValue = false
    }
  })
  ipcMain.on("morse:clear-refresh-token", (e) => {
    clearRefreshToken()
    e.returnValue = true
  })

  ipcMain.handle("morse:app-info", () => ({
    platform: process.platform,
    version: app.getVersion(),
    isPackaged: app.isPackaged,
  }))

  ipcMain.handle("morse:notify", (_e, request: MorseNotificationRequest) =>
    showNotification(getWindow(), request),
  )

  ipcMain.on("morse:set-unread-count", (_e, count: number) => setUnreadCount(count))

  ipcMain.handle("morse:get-login-item", () => app.getLoginItemSettings().openAtLogin)

  ipcMain.handle("morse:set-login-item", (_e, enabled: boolean) => {
    app.setLoginItemSettings({ openAtLogin: enabled, openAsHidden: true })
    return app.getLoginItemSettings().openAtLogin
  })
}