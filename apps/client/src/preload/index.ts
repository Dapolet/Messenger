import { contextBridge, ipcRenderer } from "electron"

// The preload is the ONLY bridge between the sandboxed renderer and Electron.
// contextIsolation keeps Node out of the page; the renderer sees a fixed,
// narrow promise api instead of raw ipcRenderer.
contextBridge.exposeInMainWorld("morse", {
  getRefreshToken: (): string | null => ipcRenderer.sendSync("morse:get-refresh-token"),
  setRefreshToken: (token: string): boolean => ipcRenderer.sendSync("morse:set-refresh-token", token),
  clearRefreshToken: (): void => ipcRenderer.sendSync("morse:clear-refresh-token"),
})
