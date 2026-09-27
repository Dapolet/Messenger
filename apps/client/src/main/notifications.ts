import { Notification, type BrowserWindow } from "electron"
import type { BloomNotificationRequest } from "../preload/api"

// Notifications with the same tag replace one another (a per-chat "latest
// message" style), which keeps the Notification Center from stacking dozens
// of tiles for one conversation.
const byTag = new Map<string, Notification>()

/**
 * Fires a native OS notification. On macOS with a chatId we enable the
 * inline-reply action; replies and clicks are forwarded to the renderer so
 * the conversation store stays the single source of truth.
 */
export function showNotification(
  win: BrowserWindow | null,
  request: BloomNotificationRequest,
): boolean {
  if (!win) return false
  if (!Notification.isSupported()) return false

  if (request.tag) {
    byTag.get(request.tag)?.close()
  }
  const replyable = process.platform === "darwin" && Boolean(request.chatId)
  const n = new Notification({
    title: request.title,
    body: request.body ?? "",
    silent: request.silent ?? false,
    ...(replyable ? { hasReply: true, replyPlaceholder: "Reply" } : {}),
  })
  if (request.tag) byTag.set(request.tag, n)

  if (request.chatId) {
    n.on("click", () => {
      if (win.isMinimized()) win.restore()
      win.show()
      win.focus()
      win.webContents.send("bloom:command", { type: "open-chat", chatId: request.chatId })
    })
    n.on("reply", (_event, reply: string) => {
      const text = reply.trim()
      if (text) {
        win.webContents.send("bloom:notification-reply", {
          chatId: request.chatId,
          text,
        })
      }
    })
  }
  n.show()
  return true
}