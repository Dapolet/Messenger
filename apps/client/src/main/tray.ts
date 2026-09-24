import { app, Menu, Tray, nativeImage } from "electron"

/** 22×22 amber dot in the tray; embedded so the app needs no asset pipeline. */
const TRAY_ICON_DATA_URL =
  "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAABYAAAAWCAYAAADEtGw7AAAAR0lEQVR4nO3NwQ0AIAhDUUZx/5Mb4gJG2yIHAz/p9dWsQ/M5fLfnYOgARSmcRWE8BVbRK97wx3AEP6KpsIJDKItTKHIgg/VauP9Hf0vba+QAAAAASUVORK5CYII="

let tray: Tray | null = null
let unread = 0
let onShow: () => void = () => {}

function rebuild(): void {
  if (!tray) return
  tray.setToolTip(unread > 0 ? `Morse — ${unread} unread` : "Morse")
  tray.setContextMenu(
    Menu.buildFromTemplate([
      {
        label: unread > 0 ? `${unread} unread message${unread === 1 ? "" : "s"}` : "No unread messages",
        enabled: false,
      },
      { type: "separator" },
      { label: "Show Morse", click: () => onShow() },
      { type: "separator" },
      { label: "Quit", click: () => app.quit() },
    ]),
  )
}

export function createTray(showWindow: () => void): Tray | null {
  onShow = showWindow
  try {
    tray = new Tray(nativeImage.createFromDataURL(TRAY_ICON_DATA_URL))
  } catch {
    tray = null
  }
  rebuild()
  return tray
}

/**
 * Reflects the total unread count on the tray tooltip/menu and the macOS dock
 * badge. Zero clears both. Nothing is cached app-side; the renderer owns the
 * source of truth and pushes every change.
 */
export function setUnreadCount(count: number): void {
  const n = Math.max(0, Math.round(count))
  if (unread === n) return
  unread = n
  rebuild()
  if (process.platform === "darwin" && app.dock) {
    app.dock.setBadge(n > 0 ? (n > 99 ? "99+" : String(n)) : "")
  }
}

export function disposeTray(): void {
  tray?.destroy()
  tray = null
}