import { contextBridge, ipcRenderer, type IpcRendererEvent } from "electron"
import type {
  AppInfo,
  DeepLinkPayload,
  MorseBridge,
  MorseNotificationRequest,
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

const bridge: MorseBridge = {
  getRefreshToken: (): string | null => ipcRenderer.sendSync("morse:get-refresh-token"),
  setRefreshToken: (token: string): boolean => ipcRenderer.sendSync("morse:set-refresh-token", token),
  clearRefreshToken: (): void => {
    ipcRenderer.sendSync("morse:clear-refresh-token")
  },

  getAppInfo: (): Promise<AppInfo> => ipcRenderer.invoke("morse:app-info"),

  notify: (n: MorseNotificationRequest): Promise<boolean> => ipcRenderer.invoke("morse:notify", n),
  onNotificationReply: (cb: (reply: NotificationReply) => void): Unsubscribe =>
    ipcOn<NotificationReply>("morse:notification-reply", cb),

  setUnreadCount: (count: number): void => ipcRenderer.send("morse:set-unread-count", count),

  onCommand: (cb: (cmd: NavigationCommand) => void): Unsubscribe =>
    ipcOn<NavigationCommand>("morse:command", cb),
  onDeepLink: (cb: (payload: DeepLinkPayload) => void): Unsubscribe =>
    ipcOn<DeepLinkPayload>("morse:deep-link", cb),

  getLoginItem: (): Promise<boolean> => ipcRenderer.invoke("morse:get-login-item"),
  setLoginItem: (enabled: boolean): Promise<boolean> =>
    ipcRenderer.invoke("morse:set-login-item", enabled),
}

contextBridge.exposeInMainWorld("morse", bridge)