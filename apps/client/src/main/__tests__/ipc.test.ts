import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { existsSync, mkdirSync, rmSync, readFileSync } from "node:fs"
import { join } from "node:path"
import {
  safeStorage,
  calls,
  invokeIpcHandler,
  invokeIpcListener,
  resetElectron,
} from "../../test/electron"
import { registerIpc } from "../ipc"

// ipc.ts is the whole main/renderer trust boundary: every channel the preload
// bridge can reach. Two things it gets right that are easy to lose in a refactor:
// the token channels are synchronous (sendSync) so session restore can read the
// keychain in one tick, and the set-refresh-token channel reports failure by
// return value instead of throwing across the IPC boundary, where the renderer
// would only see a rejected promise.

// auth.ts resolves its token path from app.getPath("userData") at module load,
// so the directory has to exist before the first write or every set reports
// failure. Matching the fake's path keeps these tests off the real user profile.
const USER_DATA = "/tmp/bloom-test-userData"
const TOKEN_FILE = join(USER_DATA, "refresh-token.bin")

beforeEach(() => {
  resetElectron()
  mkdirSync(USER_DATA, { recursive: true })
  rmSync(TOKEN_FILE, { force: true })
  registerIpc(() => null)
})

afterEach(() => {
  rmSync(TOKEN_FILE, { force: true })
  resetElectron()
})

describe("token channels", () => {
  it("are registered as sendSync listeners, not handle()", () => {
    // If any of these became invoke/handle channels, the synchronous read at
    // startup would have to become async and session restore would race.
    for (const channel of [
      "bloom:get-refresh-token",
      "bloom:set-refresh-token",
      "bloom:clear-refresh-token",
    ]) {
      expect(calls.ipcListeners.get(channel)?.length).toBe(1)
      expect(calls.ipcHandlers.has(channel)).toBe(false)
    }
  })

  it("returns the stored token synchronously", () => {
    const written = invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])
    expect(written?.returnValue).toBe(true)

    const read = invokeIpcListener("bloom:get-refresh-token")
    expect(read?.returnValue).toBe("t0k3n")
  })

  it("reports success from set-refresh-token via returnValue", () => {
    expect(invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])?.returnValue).toBe(true)
  })

  it("reports failure by return value when the keychain refuses", () => {
    // The renderer's sign-in flow has to know the token was not persisted;
    // swallowing this leaves it believing the user is signed in on a machine
    // that will not remember them.
    safeStorage.encryptionAvailable = false

    expect(invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])?.returnValue).toBe(false)
  })

  it("still answers a get after a failed set, with nothing stored", () => {
    safeStorage.encryptionAvailable = false
    invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])

    expect(invokeIpcListener("bloom:get-refresh-token")?.returnValue).toBeNull()
  })

  it("clears the token and reports success", () => {
    invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])

    expect(invokeIpcListener("bloom:clear-refresh-token")?.returnValue).toBe(true)
    expect(invokeIpcListener("bloom:get-refresh-token")?.returnValue).toBeNull()
  })

  it("reports success from clear even when there was nothing to clear", () => {
    // Signing out has to be idempotent: a second logout, or a logout on a fresh
    // install, must not throw.
    expect(invokeIpcListener("bloom:clear-refresh-token")?.returnValue).toBe(true)
  })

  it("removes the token file rather than leaving an empty one", () => {
    // auth.ts's clearRefreshToken used to comment "zero then remove" and
    // re-check existsSync in order to throw and fall through to the
    // best-effort write. But writeFileSync had already created the file, so the
    // check always fired and the remove never happened: the ciphertext went
    // away, but the path stayed -- so every later launch walked the decrypt path
    // only to fail, and the legacy files were never cleaned up at all.
    invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])
    expect(readFileSync(TOKEN_FILE).length).toBeGreaterThan(0)

    invokeIpcListener("bloom:clear-refresh-token")

    expect(existsSync(TOKEN_FILE)).toBe(false)
    // And a cleared store still reads as no session, rather than throwing on a
    // zero-length payload.
    expect(invokeIpcListener("bloom:get-refresh-token")?.returnValue).toBeNull()
  })
})

describe("app-info", () => {
  it("reports the platform, version and packaged state", () => {
    expect(invokeIpcHandler("bloom:app-info")).toEqual({
      platform: process.platform,
      version: "9.9.9",
      isPackaged: true,
    })
  })

  it("takes the version from the running app rather than hardcoding it", () => {
    calls.appInfo.version = "1.2.3"

    expect(invokeIpcHandler("bloom:app-info")).toMatchObject({ version: "1.2.3" })
  })

  it("is a handle channel", () => {
    expect(calls.ipcHandlers.has("bloom:app-info")).toBe(true)
    expect(calls.ipcListeners.has("bloom:app-info")).toBe(false)
  })
})

describe("notify", () => {
  // The window accessor is resolved per call, not captured at registration:
  // the window does not exist yet when registerIpc runs, and it can be replaced
  // on macOS when the user closes and reopens the window.
  it("uses the window the accessor returns at call time", () => {
    resetElectron()
    const first = { webContents: { send: () => {} }, isMinimized: () => false, show: () => {}, focus: () => {} }
    const second = { webContents: { send: () => {} }, isMinimized: () => false, show: () => {}, focus: () => {} }
    let current: unknown = first
    registerIpc(() => current as never)

    expect(invokeIpcHandler("bloom:notify", [{ title: "one" }])).toBe(true)
    expect(calls.notifications).toHaveLength(1)

    current = second
    expect(invokeIpcHandler("bloom:notify", [{ title: "two" }])).toBe(true)
    expect(calls.notifications).toHaveLength(2)
  })

  it("reports false instead of throwing when the window is gone", () => {
    // A push arriving after the last window closed must not take the app down.
    resetElectron()
    registerIpc(() => null)

    expect(invokeIpcHandler("bloom:notify", [{ title: "orphaned" }])).toBe(false)
  })
})

describe("unread count", () => {
  it("is a sendSync channel", () => {
    expect(calls.ipcListeners.has("bloom:set-unread-count")).toBe(true)
    expect(calls.ipcHandlers.has("bloom:set-unread-count")).toBe(false)
  })

  it("drives the dock badge", () => {
    // On macOS the badge is what the user actually sees without opening the app.
    if (process.platform !== "darwin") return

    invokeIpcListener("bloom:set-unread-count", [3])
    expect(calls.dockBadges.at(-1)).toBe("3")
  })

  it("clears the badge at zero", () => {
    if (process.platform !== "darwin") return

    invokeIpcListener("bloom:set-unread-count", [5])
    invokeIpcListener("bloom:set-unread-count", [0])
    expect(calls.dockBadges.at(-1)).toBe("")
  })

  it("caps the badge display at 99+", () => {
    // A four-digit badge does not fit in the dock icon and gets truncated to
    // something meaningless by the OS.
    if (process.platform !== "darwin") return

    invokeIpcListener("bloom:set-unread-count", [1234])
    expect(calls.dockBadges.at(-1)).toBe("99+")
  })
})

describe("login item", () => {
  it("reports the current setting", () => {
    expect(invokeIpcHandler("bloom:get-login-item")).toBe(false)
  })

  it("enables launch at login and returns the new state", () => {
    // The return value is what the renderer uses to confirm, so it has to come
    // back from the OS rather than echoing the request.
    expect(invokeIpcHandler("bloom:set-login-item", [true])).toBe(true)
    expect(invokeIpcHandler("bloom:get-login-item")).toBe(true)
  })

  it("disables launch at login", () => {
    invokeIpcHandler("bloom:set-login-item", [true])
    expect(invokeIpcHandler("bloom:set-login-item", [false])).toBe(false)
  })

  it("always sets openAsHidden", () => {
    // Otherwise the app opens a full window on every boot, which on a machine
    // the user only wants running in the tray is a regression.
    invokeIpcHandler("bloom:set-login-item", [true])
    expect(calls.loginItem.openAsHidden).toBe(true)
  })
})

describe("channel coverage", () => {
  it("registers exactly the eight request channels the preload bridge can call", () => {
    // A guard on the two halves drifting apart: a bridge method with no handler
    // rejects at runtime, and a handler with no bridge method is dead weight
    // reachable from any renderer.
    //
    // The bridge exposes eleven methods; these eight are the request/response
    // ones registered here. The other three (onCommand, onDeepLink,
    // onNotificationReply) are push-only and are served by webContents.send
    // rather than an ipcMain handler, so they are covered by the preload bridge
    // test and by notifications.test.ts / shortcuts.test.ts.
    const registered = new Set([
      ...calls.ipcListeners.keys(),
      ...calls.ipcHandlers.keys(),
    ])

    expect(registered.size).toBe(8)
    expect([...registered].sort()).toEqual([
      "bloom:app-info",
      "bloom:clear-refresh-token",
      "bloom:get-login-item",
      "bloom:get-refresh-token",
      "bloom:notify",
      "bloom:set-login-item",
      "bloom:set-refresh-token",
      "bloom:set-unread-count",
    ])
  })

  it("keeps the three token channels synchronous and the rest asynchronous", () => {
    // The split is deliberate: getRefreshToken is called during session restore
    // and cannot await without deferring first paint, whereas notify and the
    // login-item calls have no such constraint.
    const sync = [...calls.ipcListeners.keys()].sort()
    expect(sync).toEqual([
      "bloom:clear-refresh-token",
      "bloom:get-refresh-token",
      "bloom:set-refresh-token",
      "bloom:set-unread-count",
    ])
  })
})

describe("sender gate", () => {
  // ipc.ts answers only the app's own top-level frame. The fake's invokers hand
  // every channel a trusted event by default, so these cases drive the
  // listeners with a spoofed frame — a navigated window or a foreign origin —
  // and assert that the privileged work never happens.
  type FakeIpcEvent = { senderFrame: { parent: unknown; url: string }; returnValue?: unknown }

  function foreignEvent(): FakeIpcEvent {
    return { senderFrame: { parent: null, url: "https://evil.example/index.html" } }
  }

  function subFrameEvent(): FakeIpcEvent {
    return { senderFrame: { parent: {}, url: "app://renderer/popup.html" } }
  }

  function rawListener(channel: string, event: FakeIpcEvent, ...args: unknown[]): void {
    const listeners = calls.ipcListeners.get(channel)
    expect(listeners?.length).toBe(1)
    listeners?.[0]?.(event, ...args)
  }

  function rawHandler(channel: string, event: FakeIpcEvent, ...args: unknown[]): unknown {
    const handler = calls.ipcHandlers.get(channel)
    expect(handler).toBeDefined()
    return handler?.(event, ...args)
  }

  it("refuses the refresh token to a foreign main frame", () => {
    const stored = invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])
    expect(stored?.returnValue).toBe(true)

    const read = foreignEvent()
    rawListener("bloom:get-refresh-token", read)
    expect(read.returnValue).toBeUndefined()
  })

  it("reports set-refresh-token failure to a foreign main frame without writing", () => {
    // The keychain must not be touched by a page that is not ours.
    const denied = foreignEvent()
    rawListener("bloom:set-refresh-token", denied, "injected")
    expect(denied.returnValue).toBe(false)
    expect(existsSync(TOKEN_FILE)).toBe(false)
    expect(invokeIpcListener("bloom:get-refresh-token")?.returnValue).toBeNull()
  })

  it("refuses the token to a non-main frame even on the app origin", () => {
    const read = subFrameEvent()
    rawListener("bloom:get-refresh-token", read)
    expect(read.returnValue).toBeUndefined()
  })

  it("rejects every handle channel from a foreign frame", () => {
    for (const channel of [
      "bloom:app-info",
      "bloom:notify",
      "bloom:get-login-item",
      "bloom:set-login-item",
    ]) {
      expect(() => rawHandler(channel, foreignEvent(), ["title"])).toThrow(/untrusted sender/)
    }
  })

  it("records no notification when the sender is untrusted", () => {
    expect(() => rawHandler("bloom:notify", foreignEvent(), [{ title: "spam" }])).toThrow()
    expect(calls.notifications).toHaveLength(0)
  })

  it("does not touch the dock badge from a foreign frame", () => {
    if (process.platform !== "darwin") return
    rawListener("bloom:set-unread-count", foreignEvent(), 7)
    expect(calls.dockBadges).toEqual([])
  })

  it("accepts a trusted request after a foreign one", () => {
    rawListener("bloom:set-refresh-token", foreignEvent(), "injected")
    expect(invokeIpcListener("bloom:set-refresh-token", ["t0k3n"])?.returnValue).toBe(true)
  })
})
