import { app, safeStorage, BrowserWindow, ipcMain } from "electron";
import { join } from "node:path";
import { randomBytes } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import __cjs_mod__ from "node:module";
const __filename = import.meta.filename;
const __dirname = import.meta.dirname;
const require2 = __cjs_mod__.createRequire(import.meta.url);
const TOKEN_FILE = join(app.getPath("userData"), "refresh-token.bin");
function saveRefreshToken(token) {
  if (!safeStorage.isEncryptionAvailable()) {
    throw new Error("safeStorage unavailable; refusing to persist refresh token");
  }
  writeFileSync(TOKEN_FILE, safeStorage.encryptString(token));
}
function loadRefreshToken() {
  if (!existsSync(TOKEN_FILE) || !safeStorage.isEncryptionAvailable()) return null;
  try {
    return safeStorage.decryptString(readFileSync(TOKEN_FILE));
  } catch {
    return null;
  }
}
function clearRefreshToken() {
  try {
    if (existsSync(TOKEN_FILE)) writeFileSync(TOKEN_FILE, "");
    if (existsSync(TOKEN_FILE)) throw new Error("unable to clear token file");
  } catch {
    writeFileSync(TOKEN_FILE, randomBytes(0));
  }
}
let win = null;
function createWindow() {
  win = new BrowserWindow({
    width: 1200,
    height: 800,
    title: "Morse",
    webPreferences: {
      preload: join(__dirname, "./preload.mjs"),
      contextIsolation: true,
      sandbox: true
    },
    show: false
  });
  win.once("ready-to-show", () => win?.show());
  if (!app.isPackaged && process.env.ELECTRON_RENDERER_URL) {
    void win.loadURL(process.env.ELECTRON_RENDERER_URL);
  } else {
    void win.loadFile(join(__dirname, "../renderer/index.html"));
  }
}
app.whenReady().then(() => {
  createWindow();
  app.on("activate", () => {
    if (BrowserWindow.getAllWindows().length === 0) createWindow();
  });
});
app.on("window-all-closed", () => {
  if (process.platform !== "darwin") app.quit();
});
ipcMain.on("morse:get-refresh-token", (e) => {
  e.returnValue = loadRefreshToken();
});
ipcMain.on("morse:set-refresh-token", (e, token) => {
  try {
    saveRefreshToken(token);
    e.returnValue = true;
  } catch {
    e.returnValue = false;
  }
});
ipcMain.on("morse:clear-refresh-token", (e) => {
  clearRefreshToken();
  e.returnValue = true;
});
