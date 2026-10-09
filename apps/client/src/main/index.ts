import { app, BrowserWindow, shell } from "electron"
import { join, resolve } from "node:path"
import { registerIpc } from "./ipc"
import { isAllowedPageUrl, isOpenableExternal } from "./navigation"
import { registerPermissions } from "./permissions"
import { DEEP_LINK_SCHEMES, parseDeepLink } from "./deeplink"
import { registerAppProtocol, registerAppSchemePrivileges } from "./protocol"
import { createTray } from "./tray"
import { attachShortcuts } from "./shortcuts"
import { initUpdater } from "./updater"
import { queueDeepLink, resetDeepLinkDelivery } from "./deep-link-queue"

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

function handleDeepLink(url: string): void {
  const payload = parseDeepLink(url)
  if (!queueDeepLink(payload)) sendToWindow("bloom:deep-link", payload)
  focusMainWindow()
}

function createWindow(): void {
  resetDeepLinkDelivery()
  win = new BrowserWindow({
    width: 1200,
    height: 800,
    title: "Bloom",
    webPreferences: {
      preload: join(__dirname, "../preload/index.cjs"),
      contextIsolation: true,
      sandbox: true,
      // Lock in Electron's secure defaults explicitly so a future default
      // drift or a refactor that flips a flag cannot silently widen the
      // boundary: no Node in the page, real origins only, no privileged
      // https→http downgrade.
      nodeIntegration: false,
      webSecurity: true,
      allowRunningInsecureContent: false,
    },
    show: false,
  })

  // Window-open and navigation lock. The renderer renders remote message
  // content, so an outbound link is an untrusted request: it must not navigate
  // the main window away from the app or spawn a child BrowserWindow (a child
  // would share the session and this same preload surface). http(s) targets are
  // the user clicking an external link, so those are handed to the OS browser;
  // every other URL is refused outright. The renderer opens message links with
  // target="_blank", which is exactly what setWindowOpenHandler mediates.
  win.webContents.setWindowOpenHandler(({ url }) => {
    if (isOpenableExternal(url)) void shell.openExternal(url)
    return { action: "deny" }
  })
  win.webContents.on("will-navigate", (event, url) => {
    if (isAllowedPageUrl(url)) return
    event.preventDefault()
    if (isOpenableExternal(url)) void shell.openExternal(url)
  })

  attachShortcuts(win)
  win.once("ready-to-show", () => win?.show())
  win.webContents.on("did-start-loading", resetDeepLinkDelivery)
  win.on("closed", () => {
    resetDeepLinkDelivery()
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

// ---- bloom:// deep links + single instance (register before ready) --------
// macOS delivers protocol opens through "open-url"; Windows/Linux re-invoke
// the binary with the URL in argv, which the single-instance lock funnels to
// the running instance's second-instance handler. Every scheme in
// DEEP_LINK_SCHEMES is registered, not just the current one, so invite links
// shared under the old name still resolve to this app.
if (process.defaultApp) {
  const entry = process.argv[1]
  if (entry) {
    for (const scheme of DEEP_LINK_SCHEMES) {
      app.setAsDefaultProtocolClient(scheme, process.execPath, [resolve(entry)])
    }
  }
} else {
  for (const scheme of DEEP_LINK_SCHEMES) {
    app.setAsDefaultProtocolClient(scheme)
  }
}

const gotLock = app.requestSingleInstanceLock()
if (!gotLock) {
  app.quit()
} else {
  const initialUrl = process.argv.find((arg) => DEEP_LINK_SCHEMES.some((s) => arg.startsWith(`${s}://`)))
  if (initialUrl) handleDeepLink(initialUrl)
  app.on("second-instance", (_event, argv) => {
    focusMainWindow()
    const url = argv.find((arg) => DEEP_LINK_SCHEMES.some((s) => arg.startsWith(`${s}://`)))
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