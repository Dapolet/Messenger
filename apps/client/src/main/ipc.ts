import { app, ipcMain, type BrowserWindow, type IpcMainEvent, type IpcMainInvokeEvent } from "electron"
import { clearRefreshToken, loadRefreshToken, saveRefreshToken } from "./auth"
import { isAllowedPageUrl } from "./navigation"
import { showNotification } from "./notifications"
import { takePendingDeepLinks } from "./deep-link-queue"
import { setUnreadCount } from "./tray"
import type { BloomNotificationRequest } from "../preload/api"

// Every channel is gated on the sender being the app's own top-level frame.
// The renderer is sandboxed and context-isolated and the preload only exposes
// this bridge to the main frame, so today only the trusted page can ever call
// in — but the gate stays so that a future change (a navigated window, a
// sub-frame bridge, a broken sandbox flag) cannot widen the boundary silently.
// sendSync channels fall back to their falsy "no" default; handle channels
// reject, which the renderer sees as a rejected promise.
function isTrustedSender(e: IpcMainEvent | IpcMainInvokeEvent): boolean {
  const frame = e.senderFrame
  // A child frame is `parent !== null`; only the top frame may call in.
  if (!frame || frame.parent !== null) return false
  try {
    return isAllowedPageUrl(frame.url)
  } catch {
    return false
  }
}

/**
 * Registers every IPC channel the preload bridges. Token channels stay
 * synchronous (sendSync) so session restore can read the keychain in a single
 * tick; everything bulkier uses invoke/handle. The window accessor is wired
 * lazily because the window may not exist yet when handlers register.
 */
export function registerIpc(getWindow: () => BrowserWindow | null): void {
  ipcMain.on("bloom:get-refresh-token", (e) => {
    if (!isTrustedSender(e)) return
    e.returnValue = loadRefreshToken()
  })
  ipcMain.on("bloom:set-refresh-token", (e, token: string) => {
    if (!isTrustedSender(e)) {
      e.returnValue = false
      return
    }
    // The token is an opaque base64url value (43 chars today). A length bound
    // keeps a buggy or compromised renderer from writing garbage into the
    // keychain file; it is a sanity guard, not a security boundary.
    if (typeof token !== "string" || token.length === 0 || token.length > 1024) {
      e.returnValue = false
      return
    }
    try {
      saveRefreshToken(token)
      e.returnValue = true
    } catch {
      e.returnValue = false
    }
  })
  ipcMain.on("bloom:clear-refresh-token", (e) => {
    if (!isTrustedSender(e)) return
    clearRefreshToken()
    e.returnValue = true
  })

  ipcMain.handle("bloom:deep-link-ready", (e) => {
    if (!isTrustedSender(e)) throw new Error("Untrusted deep-link subscriber")
    return takePendingDeepLinks()
  })

  ipcMain.handle("bloom:app-info", (e) => {
    if (!isTrustedSender(e)) throw new Error("bloom:app-info rejected: untrusted sender")
    return {
      platform: process.platform,
      version: app.getVersion(),
      isPackaged: app.isPackaged,
    }
  })

  ipcMain.handle("bloom:notify", (e, request: BloomNotificationRequest) => {
    if (!isTrustedSender(e)) throw new Error("bloom:notify rejected: untrusted sender")
    return showNotification(getWindow(), request)
  })

  // The renderer computes this total, so a bad value is its bug, not the user's.
  // setUnreadCount throws on a non-finite count rather than silently reporting
  // zero unread, but this handler is synchronous: letting that escape would take
  // the whole main process down over a cosmetic badge. Log it and keep the last
  // good count, which is the truthful thing to display.
  ipcMain.on("bloom:set-unread-count", (_e, count: number) => {
    if (!isTrustedSender(_e)) return
    try {
      setUnreadCount(count)
    } catch (err) {
      console.error("[ipc] bloom:set-unread-count rejected", err)
    }
  })

  ipcMain.handle("bloom:get-login-item", (e) => {
    if (!isTrustedSender(e)) throw new Error("bloom:get-login-item rejected: untrusted sender")
    return app.getLoginItemSettings().openAtLogin
  })

  ipcMain.handle("bloom:set-login-item", (e, enabled: boolean) => {
    if (!isTrustedSender(e)) throw new Error("bloom:set-login-item rejected: untrusted sender")
    app.setLoginItemSettings({ openAtLogin: enabled, openAsHidden: true })
    return app.getLoginItemSettings().openAtLogin
  })
}