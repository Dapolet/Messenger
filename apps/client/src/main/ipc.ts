import { app, ipcMain, type BrowserWindow } from "electron"
import { clearRefreshToken, loadRefreshToken, saveRefreshToken } from "./auth"
import { showNotification } from "./notifications"
import { setUnreadCount } from "./tray"
import type { BloomNotificationRequest } from "../preload/api"

/**
 * Registers every IPC channel the preload bridges. Token channels stay
 * synchronous (sendSync) so session restore can read the keychain in a single
 * tick; everything bulkier uses invoke/handle. The window accessor is wired
 * lazily because the window may not exist yet when handlers register.
 */
export function registerIpc(getWindow: () => BrowserWindow | null): void {
  ipcMain.on("bloom:get-refresh-token", (e) => {
    e.returnValue = loadRefreshToken()
  })
  ipcMain.on("bloom:set-refresh-token", (e, token: string) => {
    try {
      saveRefreshToken(token)
      e.returnValue = true
    } catch {
      e.returnValue = false
    }
  })
  ipcMain.on("bloom:clear-refresh-token", (e) => {
    clearRefreshToken()
    e.returnValue = true
  })

  ipcMain.handle("bloom:app-info", () => ({
    platform: process.platform,
    version: app.getVersion(),
    isPackaged: app.isPackaged,
  }))

  ipcMain.handle("bloom:notify", (_e, request: BloomNotificationRequest) =>
    showNotification(getWindow(), request),
  )

  // The renderer computes this total, so a bad value is its bug, not the user's.
  // setUnreadCount throws on a non-finite count rather than silently reporting
  // zero unread, but this handler is synchronous: letting that escape would take
  // the whole main process down over a cosmetic badge. Log it and keep the last
  // good count, which is the truthful thing to display.
  ipcMain.on("bloom:set-unread-count", (_e, count: number) => {
    try {
      setUnreadCount(count)
    } catch (err) {
      console.error("[ipc] bloom:set-unread-count rejected", err)
    }
  })

  ipcMain.handle("bloom:get-login-item", () => app.getLoginItemSettings().openAtLogin)

  ipcMain.handle("bloom:set-login-item", (_e, enabled: boolean) => {
    app.setLoginItemSettings({ openAtLogin: enabled, openAsHidden: true })
    return app.getLoginItemSettings().openAtLogin
  })
}