import { app, BrowserWindow } from "electron"
import { join } from "node:path"
import { loadRefreshToken, saveRefreshToken, clearRefreshToken } from "./auth"

let win: BrowserWindow | null = null

function createWindow(): void {
  win = new BrowserWindow({
    width: 1200,
    height: 800,
    title: "Morse",
    webPreferences: {
      preload: join(__dirname, "./preload.mjs"),
      contextIsolation: true,
      sandbox: true,
    },
    show: false,
  })
  win.once("ready-to-show", () => win?.show())

  if (!app.isPackaged && process.env.ELECTRON_RENDERER_URL) {
    void win.loadURL(process.env.ELECTRON_RENDERER_URL)
  } else {
    void win.loadFile(join(__dirname, "../renderer/index.html"))
  }
}

app.whenReady().then(() => {
  createWindow()
  app.on("activate", () => {
    if (BrowserWindow.getAllWindows().length === 0) createWindow()
  })
})

app.on("window-all-closed", () => {
  if (process.platform !== "darwin") app.quit()
})

// IPC — token lifecycle is the only surface the preload exposes; every other
// privileged API stays inside the main process.
import { ipcMain } from "electron"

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
