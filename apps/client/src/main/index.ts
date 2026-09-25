import { app, BrowserWindow } from "electron"
import { join, resolve } from "node:path"
import { registerIpc } from "./ipc"
import { registerPermissions } from "./permissions"
import { registerAppProtocol, registerAppSchemePrivileges } from "./protocol"
import { createTray } from "./tray"
import { attachShortcuts } from "./shortcuts"
import { initUpdater } from "./updater"
import type { DeepLinkPayload } from "../preload/api"

// Must run before the app is ready so `app://` is a privileged (secure,
// standard) scheme by the time any window loads.
registerAppSchemePrivileges()

let win: BrowserWindow | null = null

function getMainWindow(): BrowserWindow | null {
  return win
}

function sendToWindow(channel: string, payload?: unknown): void {
  win?.webContents.send(channel, payload)
}

function focusMainWindow(): void {
  if (!win) return
  if (win.isMinimized()) win.restore()
  win.show()
  win.focus()
}

/** morse://chat/<id> → an open-chat target; anything else just focuses. */
function parseDeepLink(url: string): DeepLinkPayload {
  const payload: DeepLinkPayload = { url }
  if (!url.startsWith("morse://")) return payload
  const parts = url.slice("morse://".length).split("/").filter(Boolean)
  if (parts[0]?.toLowerCase() === "chat" && parts[1]) payload.chatId = parts[1]
  return payload
}

function handleDeepLink(url: string): void {
  const payload = parseDeepLink(url)
  sendToWindow("morse:deep-link", payload)
  focusMainWindow()
}

function createWindow(): void {
  win = new BrowserWindow({
    width: 1200,
    height: 800,
    title: "Morse",
    webPreferences: {
      preload: join(__dirname, "../preload/index.cjs"),
      contextIsolation: true,
      sandbox: true,
    },
    show: false,
  })
  attachShortcuts(win)
  win.once("ready-to-show", () => win?.show())
  win.on("closed", () => {
    win = null
  })

  const devUrl = process.env.ELECTRON_RENDERER_URL
  if (!app.isPackaged && devUrl) {
    void win.loadURL(devUrl)
  } else {
    // Serve the built renderer from a real origin so service workers (Web
    // Push) and a stable localStorage partition work in the packaged app.
    void win.loadURL("app://renderer/index.html")
  }
}

// ---- morse:// deep links + single instance (register before ready) --------
// macOS delivers protocol opens through "open-url"; Windows/Linux re-invoke
// the binary with the URL in argv, which the single-instance lock funnels to
// the running instance's second-instance handler.
if (process.defaultApp) {
  const entry = process.argv[1]
  if (entry) {
    app.setAsDefaultProtocolClient("morse", process.execPath, [resolve(entry)])
  }
} else {
  app.setAsDefaultProtocolClient("morse")
}

const gotLock = app.requestSingleInstanceLock()
if (!gotLock) {
  app.quit()
} else {
  app.on("second-instance", (_event, argv) => {
    focusMainWindow()
    const url = argv.find((arg) => arg.startsWith("morse://"))
    if (url) handleDeepLink(url)
  })
  app.on("open-url", (event, url) => {
    event.preventDefault()
    handleDeepLink(url)
  })

  app.whenReady().then(() => {
    registerAppProtocol(join(__dirname, "../renderer"))
    registerPermissions()
    createWindow()
    registerIpc(getMainWindow)
    createTray(focusMainWindow)
    initUpdater()
    app.on("activate", () => {
      if (BrowserWindow.getAllWindows().length === 0) createWindow()
    })
  })

  app.on("window-all-closed", () => {
    if (process.platform !== "darwin") app.quit()
  })
}