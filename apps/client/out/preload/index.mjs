import { contextBridge, ipcRenderer } from "electron";
contextBridge.exposeInMainWorld("morse", {
  getRefreshToken: () => ipcRenderer.sendSync("morse:get-refresh-token"),
  setRefreshToken: (token) => ipcRenderer.sendSync("morse:set-refresh-token", token),
  clearRefreshToken: () => ipcRenderer.sendSync("morse:clear-refresh-token")
});
