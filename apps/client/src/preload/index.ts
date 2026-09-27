import { contextBridge, ipcRenderer, type IpcRendererEvent } from "electron"
import type {
  AppInfo,
  DeepLinkPayload,
  BloomBridge,
  BloomNotificationRequest,
  NavigationCommand,
  NotificationReply,
} from "./api"

type Unsubscribe = () => void

/**
 * Subscribes a callback to a main→renderer channel and returns an
 * unsubscribe. Context isolation keeps the raw event object out of the
 * page; the renderer only ever sees the payload.
 */
function ipcOn<T>(channel: string, cb: (payload: T) => void): Unsubscribe {
  const listener = (_e: IpcRendererEvent, payload: T): void => cb(payload)
  ipcRenderer.on(channel, listener)
  return () => ipcRenderer.removeListener(channel, listener)
}

const bridge: BloomBridge = {
  getRefreshToken: (): string | null => ipcRenderer.sendSync("bloom:get-refresh-token"),
  setRefreshToken: (token: string): boolean => ipcRenderer.sendSync("bloom:set-refresh-token", token),
  clearRefreshToken: (): void => {
    ipcRenderer.sendSync("bloom:clear-refresh-token")
  },

  getAppInfo: (): Promise<AppInfo> => ipcRenderer.invoke("bloom:app-info"),

  notify: (n: BloomNotificationRequest): Promise<boolean> => ipcRenderer.invoke("bloom:notify", n),
  onNotificationReply: (cb: (reply: NotificationReply) => void): Unsubscribe =>
    ipcOn<NotificationReply>("bloom:notification-reply", cb),

  setUnreadCount: (count: number): void => ipcRenderer.send("bloom:set-unread-count", count),

  onCommand: (cb: (cmd: NavigationCommand) => void): Unsubscribe =>
    ipcOn<NavigationCommand>("bloom:command", cb),
  onDeepLink: (cb: (payload: DeepLinkPayload) => void): Unsubscribe =>
    ipcOn<DeepLinkPayload>("bloom:deep-link", cb),

  getLoginItem: (): Promise<boolean> => ipcRenderer.invoke("bloom:get-login-item"),
  setLoginItem: (enabled: boolean): Promise<boolean> =>
    ipcRenderer.invoke("bloom:set-login-item", enabled),
}

contextBridge.exposeInMainWorld("bloom", bridge)