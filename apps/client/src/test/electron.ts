// A stand-in for the `electron` module, wired in through a Vitest alias.
//
// The main-process modules are the ones that hold the security-relevant logic —
// the path-traversal guard in protocol.ts, the keychain refusal in auth.ts, the
// permission allowlist in permissions.ts — and none of them could be loaded
// under a unit test at all, because `import { app } from "electron"` resolves to
// a native module that only exists inside a running Electron process.
//
// This fake records what the code under test asked Electron to do, so a test can
// assert on the *effect* (which channels were registered, what origin was
// allowed, what bytes were written) rather than on internal call shapes.
//
// It is deliberately a fake rather than a spy library: each surface below is
// small enough to reimplement exactly, and a reimplementation that is wrong in
// an obvious way shows up as a failing test instead of a passing one.

/** What the fake recorded since the last `resetElectron()`. */
export const calls = {
  privilegedSchemes: [] as unknown[][],
  protocolHandlers: new Map<string, (request: { url: string }) => Promise<Response>>(),
  ipcListeners: new Map<string, Array<(event: any, ...args: any[]) => void>>(),
  ipcHandlers: new Map<string, (event: any, ...args: any[]) => any>(),
  notifications: [] as FakeNotification[],
  loginItem: { openAtLogin: false, openAsHidden: false, writes: 0 },
  dockBadges: [] as string[],
  quitCalls: 0,
  defaultProtocolClients: [] as string[],
  singleInstanceLock: true,
  trayCreated: 0,
  trayDestroyed: 0,
  trayShouldFail: false,
  trayToolTips: [] as string[],
  trayMenus: [] as unknown[],
  menuTemplates: [] as unknown[][],
  bitmaps: [] as { buffer: Buffer; options: unknown }[],
  appInfo: { version: "9.9.9", isPackaged: true },
  paths: { userData: "/tmp/bloom-test-userData", appData: "/tmp/bloom-test-appData" },
  permissionCheckHandler: undefined as
    | ((wc: unknown, permission: string, requestingOrigin: string) => boolean)
    | undefined,
  permissionRequestHandler: undefined as
    | ((wc: unknown, permission: string, callback: (allowed: boolean) => void, details: any) => void)
    | undefined,
  /** Renderer-side IPC recordings, for src/preload/index.ts. */
  syncSends: [] as { channel: string; args: unknown[] }[],
  sends: [] as { channel: string; args: unknown[] }[],
  invokes: [] as { channel: string; args: unknown[] }[],
  /** Per-channel canned answers for sendSync/invoke. */
  syncResults: {} as Record<string, unknown>,
  invokeResults: {} as Record<string, unknown>,
  rendererListeners: new Map<string, Array<(event: any, ...args: any[]) => void>>(),
  exposed: {} as Record<string, unknown>,
}

export class FakeNotification {
  static supported = true
  readonly options: Record<string, unknown>
  shown = 0
  closed = 0
  private readonly listeners = new Map<string, Array<(...args: any[]) => void>>()

  constructor(options: Record<string, unknown>) {
    this.options = options
    calls.notifications.push(this)
  }

  static isSupported(): boolean {
    return FakeNotification.supported
  }

  on(event: string, cb: (...args: any[]) => void): this {
    const list = this.listeners.get(event) ?? []
    list.push(cb)
    this.listeners.set(event, list)
    return this
  }

  show(): void {
    this.shown++
  }

  close(): void {
    this.closed++
  }

  /** Drives a handler the way Electron would, for asserting on the wiring. */
  emit(event: string, ...args: unknown[]): void {
    for (const cb of this.listeners.get(event) ?? []) cb(...args)
  }
}

/**
 * The name the `electron` module exports it under. Aliased rather than renamed
 * so tests can reach the class as FakeNotification for readability while the
 * code under test imports it as Notification.
 */
export const Notification = FakeNotification

export const app = {
  getPath(name: string): string {
    if (name === "userData") return calls.paths.userData
    if (name === "appData") return calls.paths.appData
    return `/tmp/bloom-test-${name}`
  },
  getVersion(): string {
    return calls.appInfo.version
  },
  isPackaged: true,
  requestSingleInstanceLock(): boolean {
    return calls.singleInstanceLock
  },
  setAsDefaultProtocolClient(scheme: string): void {
    calls.defaultProtocolClients.push(scheme)
  },
  getLoginItemSettings(): { openAtLogin: boolean } {
    return { openAtLogin: calls.loginItem.openAtLogin }
  },
  setLoginItemSettings(settings: { openAtLogin: boolean; openAsHidden: boolean }): void {
    calls.loginItem.openAtLogin = settings.openAtLogin
    calls.loginItem.openAsHidden = settings.openAsHidden
    calls.loginItem.writes++
  },
  quit(): void {
    calls.quitCalls++
  },
  on(): void {},
  whenReady(): Promise<void> {
    return Promise.resolve()
  },
  dock: {
    setBadge(text: string): void {
      calls.dockBadges.push(text)
    },
  },
}

// A reversible "encryption". Real safeStorage returns an opaque Buffer, but the
// round trip is the whole contract auth.ts depends on, so the fake keeps the
// plaintext under a magic prefix. That lets a test write a genuine token file and
// have loadRefreshToken() recover it, and lets a test corrupt one on purpose.
const MAGIC = Buffer.from("BLOOMSAFE\x00", "utf8")

export const safeStorage = {
  encryptionAvailable: true,
  storageBackend: "gnome_libsecret",
  getSelectedStorageBackend(): string { return safeStorage.storageBackend },
  isEncryptionAvailable(): boolean {
    return safeStorage.encryptionAvailable
  },
  encryptString(plain: string): Buffer {
    return Buffer.concat([MAGIC, Buffer.from(plain, "utf8")])
  },
  decryptString(cipher: Buffer): string {
    const buf = Buffer.isBuffer(cipher) ? cipher : Buffer.from(cipher)
    if (!buf.subarray(0, MAGIC.length).equals(MAGIC)) {
      throw new Error("safeStorage: not a Bloom ciphertext")
    }
    return buf.subarray(MAGIC.length).toString("utf8")
  },
}

export const protocol = {
  registerSchemesAsPrivileged(schemes: unknown[]): void {
    calls.privilegedSchemes.push(schemes)
  },
  handle(
    scheme: string,
    handler: (request: { url: string }) => Promise<Response>,
  ): void {
    calls.protocolHandlers.set(scheme, handler)
  },
}

export const ipcMain = {
  on(channel: string, listener: (event: any, ...args: any[]) => void): void {
    const list = calls.ipcListeners.get(channel) ?? []
    list.push(listener)
    calls.ipcListeners.set(channel, list)
  },
  handle(channel: string, listener: (event: any, ...args: any[]) => any): void {
    calls.ipcHandlers.set(channel, listener)
  },
  removeListener(channel: string, listener: (event: any, ...args: any[]) => void): void {
    const list = calls.ipcListeners.get(channel) ?? []
    calls.ipcListeners.set(
      channel,
      list.filter((l) => l !== listener),
    )
  },
}

/**
 * The renderer half of IPC, for exercising src/preload/index.ts. `sendSync`
 * returns whatever the test put in `calls.syncResults`; Electron's real one
 * blocks the renderer until the main process answers, which is why the three
 * token methods are synchronous at all.
 */
export const ipcRenderer = {
  sendSync(channel: string, ...args: unknown[]): unknown {
    calls.syncSends.push({ channel, args })
    return calls.syncResults[channel]
  },
  send(channel: string, ...args: unknown[]): void {
    calls.sends.push({ channel, args })
  },
  invoke(channel: string, ...args: unknown[]): Promise<unknown> {
    calls.invokes.push({ channel, args })
    const result = calls.invokeResults[channel]
    return result instanceof Error ? Promise.reject(result) : Promise.resolve(result)
  },
  on(channel: string, listener: (event: any, ...args: any[]) => void): void {
    const list = calls.rendererListeners.get(channel) ?? []
    list.push(listener)
    calls.rendererListeners.set(channel, list)
  },
  removeListener(channel: string, listener: (event: any, ...args: any[]) => void): void {
    const list = calls.rendererListeners.get(channel) ?? []
    calls.rendererListeners.set(
      channel,
      list.filter((l) => l !== listener),
    )
  },
}

export const contextBridge = {
  exposeInMainWorld(key: string, value: unknown): void {
    calls.exposed[key] = value
  },
}

export const session = {
  defaultSession: {
    setPermissionCheckHandler(
      handler: (wc: unknown, permission: string, requestingOrigin: string) => boolean,
    ): void {
      calls.permissionCheckHandler = handler
    },
    setPermissionRequestHandler(
      handler: (
        wc: unknown,
        permission: string,
        callback: (allowed: boolean) => void,
        details: any,
      ) => void,
    ): void {
      calls.permissionRequestHandler = handler
    },
  },
}

export const Menu = {
  buildFromTemplate(template: unknown[]): unknown {
    calls.menuTemplates.push(template)
    return { template }
  },
}

export const nativeImage = {
  createFromBitmap(buffer: Buffer, options: unknown): unknown {
    calls.bitmaps.push({ buffer, options })
    return { buffer, options }
  },
}

// Named rather than an anonymous class expression: a `composite` project infers
// declarations, and an exported anonymous class cannot carry a private member
// into a .d.ts.
export class FakeTray {
  destroyed = false
  constructor(readonly image: unknown) {
    // Lets a test exercise the caller's createTray() catch branch, which exists
    // because a tray can genuinely fail (no menu bar on some Linux desktops).
    if (calls.trayShouldFail) {
      calls.trayShouldFail = false
      throw new Error("tray unavailable")
    }
    calls.trayCreated++
  }
  setToolTip(text: string): void {
    calls.trayToolTips.push(text)
  }
  setContextMenu(menu: unknown): void {
    calls.trayMenus.push(menu)
  }
  destroy(): void {
    this.destroyed = true
    calls.trayDestroyed++
  }
}

/** The name the `electron` module exports it under. */
export const Tray = FakeTray

export const BrowserWindow = class {
  static getAllWindows(): unknown[] {
    return []
  }
}

export const shell = { openExternal: async (): Promise<void> => {} }
export const dialog = { showMessageBox: async (): Promise<number> => 0 }
export const globalShortcut = { register: (): boolean => true, unregisterAll: (): void => {} }

/** Clears every recording so each test starts from the same state. */
export function resetElectron(): void {
  calls.privilegedSchemes.length = 0
  calls.protocolHandlers.clear()
  calls.ipcListeners.clear()
  calls.ipcHandlers.clear()
  calls.syncSends.length = 0
  calls.sends.length = 0
  calls.invokes.length = 0
  calls.syncResults = {}
  calls.invokeResults = {}
  calls.rendererListeners.clear()
  for (const k of Object.keys(calls.exposed)) delete calls.exposed[k]
  calls.notifications.length = 0
  calls.loginItem = { openAtLogin: false, openAsHidden: false, writes: 0 }
  calls.dockBadges.length = 0
  calls.quitCalls = 0
  calls.defaultProtocolClients.length = 0
  calls.singleInstanceLock = true
  calls.trayCreated = 0
  calls.trayDestroyed = 0
  calls.trayShouldFail = false
  calls.trayToolTips.length = 0
  calls.trayMenus.length = 0
  calls.menuTemplates.length = 0
  calls.bitmaps.length = 0
  calls.appInfo = { version: "9.9.9", isPackaged: true }
  calls.permissionCheckHandler = undefined
  calls.permissionRequestHandler = undefined
  safeStorage.encryptionAvailable = true
  safeStorage.storageBackend = "gnome_libsecret"
  FakeNotification.supported = true
}

/**
 * A fake IPC event, defaulting to the trusted main frame the app runs in.
 * ipc.ts now validates `senderFrame`, so invokers have to hand it a frame the
 * way Electron would, or every channel would look untrusted. Passing a custom
 * url (or a non-main frame) exercises the sender gates instead.
 */
export function makeIpcEvent(
  url = "app://renderer/index.html",
  isMainFrame = true,
): { senderFrame: { parent: unknown; url: string } } {
  return {
    senderFrame: { parent: isMainFrame ? null : {}, url },
  }
}

/**
 * Invokes a recorded `ipcMain.on` listener the way Electron does, including the
 * synchronous `returnValue` handshake the token channels rely on.
 */
export function invokeIpcListener(
  channel: string,
  args: unknown[] = [],
): { returnValue?: unknown } | undefined {
  const listeners = calls.ipcListeners.get(channel)
  if (!listeners || listeners.length === 0) return undefined
  const event: { returnValue?: unknown } & ReturnType<typeof makeIpcEvent> = makeIpcEvent()
  for (const listener of listeners) listener(event, ...args)
  return event
}

/** Invokes a recorded `ipcMain.handle` callback. */
export function invokeIpcHandler(channel: string, args: unknown[] = []): unknown {
  const handler = calls.ipcHandlers.get(channel)
  if (!handler) throw new Error(`no ipcMain.handle registered for ${channel}`)
  return handler(makeIpcEvent(), ...args)
}
