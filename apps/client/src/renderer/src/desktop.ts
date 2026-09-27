import type {
  AppInfo,
  DeepLinkPayload,
  BloomBridge,
  BloomNotificationRequest,
  NavigationCommand,
  NotificationReply,
} from "../../preload/api"

/**
 * Thin, web-safe wrapper around the optional `window.bloom` Electron bridge.
 * Every call no-ops on the plain-web build (pnpm dev:web), so the UI never
 * has to branch on the runtime except where a desktop-only surface exists
 * (e.g. the "Launch at login" toggle in Settings).
 */
const bridge: BloomBridge | undefined = (globalThis as { bloom?: BloomBridge }).bloom

export function isDesktop(): boolean {
  return bridge !== undefined
}

export function notify(request: BloomNotificationRequest): void {
  void bridge?.notify(request)
}

export function setUnreadCount(count: number): void {
  bridge?.setUnreadCount(count)
}

export function getAppInfo(): Promise<AppInfo | undefined> {
  return bridge?.getAppInfo() ?? Promise.resolve(undefined)
}

export function getLoginItem(): Promise<boolean> {
  return bridge?.getLoginItem() ?? Promise.resolve(false)
}

export function setLoginItem(enabled: boolean): Promise<boolean> {
  return bridge?.setLoginItem(enabled) ?? Promise.resolve(false)
}

/** Returns an unsubscribe so callers can re-register against fresh closures. */
export function onCommand(cb: (cmd: NavigationCommand) => void): (() => void) | undefined {
  return bridge?.onCommand(cb)
}

export function onDeepLink(cb: (payload: DeepLinkPayload) => void): (() => void) | undefined {
  return bridge?.onDeepLink(cb)
}

export function onNotificationReply(cb: (reply: NotificationReply) => void): (() => void) | undefined {
  return bridge?.onNotificationReply(cb)
}