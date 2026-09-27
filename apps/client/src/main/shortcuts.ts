import { type BrowserWindow } from "electron"
import type { NavigationCommand } from "../preload/api"

/**
 * App-scoped keyboard shortcuts (Cmd/Ctrl+K switcher, Cmd/Ctrl+F search,
 * Alt+Up/Down chat navigation). Implemented with before-input-event so they
 * only fire while this window is focused — never stealing chords from other
 * apps — and they don't depend on the OS menu.
 */
export function attachShortcuts(win: BrowserWindow): void {
  win.webContents.on("before-input-event", (event, input) => {
    if (input.type !== "keyDown" || input.isAutoRepeat || input.isComposing) return
    const cmdKey = process.platform === "darwin" ? input.meta : input.control
    let command: NavigationCommand | undefined
    if (cmdKey && !input.shift && !input.alt) {
      const key = input.key.toLowerCase()
      if (key === "k") command = { type: "focus-switcher" }
      else if (key === "f") command = { type: "search" }
    } else if (input.alt && !input.control && !input.meta && !input.shift) {
      if (input.key === "ArrowUp") command = { type: "nav", dir: "prev" }
      else if (input.key === "ArrowDown") command = { type: "nav", dir: "next" }
    }
    if (command) {
      event.preventDefault()
      win.webContents.send("bloom:command", command)
    }
  })
}