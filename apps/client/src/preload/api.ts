/**
 * The typed surface the sandboxed renderer sees as `window.bloom`. This file
 * is a pure type module — no Electron or Node imports — so both tsconfig
 * projects (web and node) can compile it and the renderer never touches the
 * Electron runtime.
 */

/** Platform-tagged command dispatched from the main process to the UI. */
export type NavigationCommand =
  | { type: "focus-switcher" }
  | { type: "search" }
  | { type: "nav"; dir: "next" | "prev" }
  | { type: "open-chat"; chatId: string }

/** A `bloom://` URL parsed into a navigation target by the main process. */
export interface DeepLinkPayload {
  url: string
  /** Populated for `bloom://chat/<id>`. */
  chatId?: string
  /**
   * Populated for `bloom://join/<token>` — an invite link. The token is carried
   * through unparsed and redeemed by the renderer, which is the only layer that
   * holds a session to redeem it with.
   */
  joinToken?: string
}

/** Native notification request, forwarded by the main process. */
export interface BloomNotificationRequest {
  title: string
  body?: string
  /**
   * Grouping key the main process may use to replace earlier notifications
   * from the same chat.
   */
  tag?: string
  /** When set, the macOS inline-reply action is attached; replies carry it. */
  chatId?: string
  /** Suppress the OS notification sound on non-macOS… and on macOS too. */
  silent?: boolean
}

/** Text the user typed into a macOS notification's inline reply. */
export interface NotificationReply {
  chatId: string
  text: string
}

export interface AppInfo {
  platform: string
  version: string
  isPackaged: boolean
}

/** The full `window.bloom` bridge exposed by the preload when present. */
export interface BloomBridge {
  // Token lifecycle — synchronous, backed by the encrypted keychain file.
  getRefreshToken: () => string | null
  setRefreshToken: (token: string) => boolean
  clearRefreshToken: () => void

  // App metadata.
  getAppInfo: () => Promise<AppInfo>

  // Native notifications.
  notify: (n: BloomNotificationRequest) => Promise<boolean>
  onNotificationReply: (cb: (reply: NotificationReply) => void) => () => void

  // Dock / tray unread badge.
  setUnreadCount: (count: number) => void

  // Main → renderer events (shortcut accelerators + deep links).
  onCommand: (cb: (cmd: NavigationCommand) => void) => () => void
  onDeepLink: (cb: (payload: DeepLinkPayload) => void) => () => void

  // Autostart.
  getLoginItem: () => Promise<boolean>
  setLoginItem: (enabled: boolean) => Promise<boolean>
}