import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import type {
  BloomBridge,
  DeepLinkPayload,
  NavigationCommand,
  NotificationReply,
} from "./api"

type Fake = typeof import("../test/electron")

/**
 * The preload script is the security boundary's hinge: it is the only code that
 * sees both the Electron API and the page, and the surface it exposes *is* what
 * the renderer is allowed to reach. So these tests are about two things:
 *
 *  - every bridge method maps to the channel it claims, with the payload
 *    forwarded unchanged; a typo here silently breaks a feature and a wrong
 *    channel silently reaches the wrong main-process handler;
 *  - nothing beyond that surface is exposed. The raw `ipcRenderer` must not leak
 *    through, or any XSS in the renderer becomes full IPC access.
 *
 * `index.ts` calls exposeInMainWorld at import time, so the import *is* the
 * setup; the bridge is read back off the recording.
 */

interface Loaded {
  bridge: BloomBridge
  calls: Fake["calls"]
  reset: () => void
}

/**
 * `vi.resetModules()` re-instantiates the electron fake, so the test must not
 * hold a reference to the copy it imported at file scope -- the preload would
 * record into the *new* one. Everything is therefore pulled from the same
 * registry generation.
 */
async function loadBridge(): Promise<Loaded> {
  vi.resetModules()
  const fake: Fake = await import("../test/electron")
  await import("./index")
  return {
    bridge: fake.calls.exposed["bloom"] as BloomBridge,
    calls: fake.calls,
    reset: fake.resetElectron,
  }
}

describe("exposed surface", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("exposes exactly the documented bridge under window.bloom", async () => {
    const { bridge } = await loadBridge()

    expect(Object.keys(bridge).sort()).toEqual([
      "clearRefreshToken",
      "getAppInfo",
      "getLoginItem",
      "getRefreshToken",
      "notify",
      "onCommand",
      "onDeepLink",
      "onNotificationReply",
      "setLoginItem",
      "setRefreshToken",
      "setUnreadCount",
    ])
  })

  it("exposes nothing else to the main world", async () => {
    const { calls } = await loadBridge()

    // A single `bloom` key. Anything added here is a channel the renderer can
    // reach that the renderer was never meant to.
    expect(Object.keys(calls.exposed)).toEqual(["bloom"])
  })

  it("does not leak the raw ipcRenderer", async () => {
    const { bridge: raw } = await loadBridge()
    const bridge = raw as unknown as Record<string, unknown>

    expect(bridge["ipcRenderer"]).toBeUndefined()
    expect(bridge["ipcMain"]).toBeUndefined()
    expect(bridge["require"]).toBeUndefined()
    expect(bridge["process"]).toBeUndefined()
  })

  it("exposes only functions, so no state can be read directly", async () => {
    const { bridge: raw } = await loadBridge()
    const bridge = raw as unknown as Record<string, unknown>

    for (const [name, value] of Object.entries(bridge)) {
      expect(typeof value, `${name} should be a function`).toBe("function")
    }
  })
})

describe("token lifecycle", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("reads the refresh token over a synchronous send", async () => {
    const { bridge, calls } = await loadBridge()
    calls.syncResults["bloom:get-refresh-token"] = "secret"

    // Synchronous on purpose: the token has to be available during the renderer's
    // first module evaluation, before any async work has resolved.
    expect(bridge.getRefreshToken()).toBe("secret")
    expect(calls.syncSends).toEqual([{ channel: "bloom:get-refresh-token", args: [] }])
  })

  it("returns the null the main process sent when there is no token", async () => {
    const { bridge, calls } = await loadBridge()
    calls.syncResults["bloom:get-refresh-token"] = null

    expect(bridge.getRefreshToken()).toBeNull()
  })

  it("forwards the new token verbatim", async () => {
    const { bridge, calls } = await loadBridge()
    calls.syncResults["bloom:set-refresh-token"] = true

    expect(bridge.setRefreshToken("secret-2")).toBe(true)
    expect(calls.syncSends).toEqual([
      { channel: "bloom:set-refresh-token", args: ["secret-2"] },
    ])
  })

  it("reports a refused keychain write by returning the main process answer", async () => {
    // A non-OS-keychain host must not leave the caller believing the token was
    // stored, or the next launch would silently sign the user out.
    const { bridge, calls } = await loadBridge()
    calls.syncResults["bloom:set-refresh-token"] = false

    expect(bridge.setRefreshToken("secret-2")).toBe(false)
  })

  it("clears with no arguments, since there is nothing to pass", async () => {
    const { bridge, calls } = await loadBridge()

    expect(bridge.clearRefreshToken()).toBeUndefined()
    expect(calls.syncSends).toEqual([{ channel: "bloom:clear-refresh-token", args: [] }])
  })
})

describe("app info and autostart", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("invokes the app-info handler", async () => {
    const { bridge, calls } = await loadBridge()
    const info = { platform: "darwin", version: "1.2.3", isPackaged: true }
    calls.invokeResults["bloom:app-info"] = info

    expect(await bridge.getAppInfo()).toEqual(info)
    expect(calls.invokes).toEqual([{ channel: "bloom:app-info", args: [] }])
  })

  it("reads the login-item setting", async () => {
    const { bridge, calls } = await loadBridge()
    calls.invokeResults["bloom:get-login-item"] = true

    expect(await bridge.getLoginItem()).toBe(true)
    expect(calls.invokes).toEqual([{ channel: "bloom:get-login-item", args: [] }])
  })

  it("forwards the requested autostart state and returns what it became", async () => {
    const { bridge, calls } = await loadBridge()
    calls.invokeResults["bloom:set-login-item"] = false

    // The return value matters: the OS can refuse to register the item, and the
    // Settings toggle has to reflect the refusal rather than the request.
    expect(await bridge.setLoginItem(true)).toBe(false)
    expect(calls.invokes).toEqual([{ channel: "bloom:set-login-item", args: [true] }])
  })

  it("propagates a rejected invoke instead of swallowing it", async () => {
    const { bridge, calls } = await loadBridge()
    calls.invokeResults["bloom:get-login-item"] = new Error("no login item api")

    await expect(bridge.getLoginItem()).rejects.toThrow("no login item api")
  })
})

describe("notifications", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("forwards the whole request, including the optional fields", async () => {
    const { bridge, calls } = await loadBridge()
    calls.invokeResults["bloom:notify"] = true
    const request = { title: "Ada", body: "hi", tag: "chat-a", chatId: "chat-a", silent: true }

    expect(await bridge.notify(request)).toBe(true)
    // Forwarded by reference, not field-by-field: a new field on the request type
    // has to reach the main process without a matching edit in the preload.
    expect(calls.invokes).toEqual([{ channel: "bloom:notify", args: [request] }])
    expect(calls.invokes[0]?.args[0]).toBe(request)
  })

  it("reports a notification the main process refused to show", async () => {
    const { bridge, calls } = await loadBridge()
    calls.invokeResults["bloom:notify"] = false

    expect(await bridge.notify({ title: "Ada" })).toBe(false)
  })

  it("sends a notification with no body or tag", async () => {
    const { bridge, calls } = await loadBridge()
    calls.invokeResults["bloom:notify"] = true

    expect(await bridge.notify({ title: "Ada" })).toBe(true)
    expect(calls.invokes[0]?.args).toEqual([{ title: "Ada" }])
  })
})

describe("unread badge", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("sends the count without awaiting anything", async () => {
    const { bridge, calls } = await loadBridge()

    // `send`, not `invoke`: the badge is a cosmetic side effect and must not make
    // the renderer's read path wait on a main-process round trip.
    expect(bridge.setUnreadCount(7)).toBeUndefined()
    expect(calls.sends).toEqual([{ channel: "bloom:set-unread-count", args: [7] }])
    expect(calls.invokes).toEqual([])
  })

  it("forwards a zero count, so the badge can be cleared", async () => {
    const { bridge, calls } = await loadBridge()

    bridge.setUnreadCount(0)

    expect(calls.sends[0]?.args).toEqual([0])
  })
})

/**
 * `ipcOn` wraps the raw listener so the page never sees the IpcRendererEvent.
 * That matters: the event object carries `sender`, and handing a renderer a
 * `sender` it can call methods on would be a sandbox escape.
 */
describe("main to renderer subscriptions", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("delivers only the payload, never the event object", async () => {
    const { bridge, calls } = await loadBridge()
    const seen: unknown[] = []
    bridge.onCommand((cmd) => seen.push(cmd))

    const listener = calls.rendererListeners.get("bloom:command")?.[0]
    listener?.({ sender: { postMessage: () => "owned" } }, { type: "search" })

    expect(seen).toEqual([{ type: "search" }])
  })

  it("delivers each navigation command variant unchanged", async () => {
    const { bridge, calls } = await loadBridge()
    const seen: NavigationCommand[] = []
    bridge.onCommand((cmd) => seen.push(cmd))
    const listener = calls.rendererListeners.get("bloom:command")?.[0]

    for (const cmd of [
      { type: "focus-switcher" },
      { type: "search" },
      { type: "nav", dir: "next" },
      { type: "open-chat", chatId: "chat-a" },
    ] as NavigationCommand[]) {
      listener?.({}, cmd)
    }

    expect(seen).toEqual([
      { type: "focus-switcher" },
      { type: "search" },
      { type: "nav", dir: "next" },
      { type: "open-chat", chatId: "chat-a" },
    ])
  })

  it("delivers a deep link with its url and chat id intact", async () => {
    const { bridge, calls } = await loadBridge()
    const seen: DeepLinkPayload[] = []
    bridge.onDeepLink((p) => seen.push(p))
    const listener = calls.rendererListeners.get("bloom:deep-link")?.[0]
    const payload: DeepLinkPayload = { url: "bloom://chat/chat-a", chatId: "chat-a" }

    listener?.({}, payload)

    expect(seen).toEqual([payload])
  })

  it("delivers an invite link's unparsed token", async () => {
    // The renderer is the only layer holding a session to redeem with, so the
    // main process must not consume the token.
    const { bridge, calls } = await loadBridge()
    const seen: DeepLinkPayload[] = []
    bridge.onDeepLink((p) => seen.push(p))
    const listener = calls.rendererListeners.get("bloom:deep-link")?.[0]
    const payload: DeepLinkPayload = { url: "bloom://join/abc.def", joinToken: "abc.def" }

    listener?.({}, payload)

    expect(seen[0]?.joinToken).toBe("abc.def")
  })

  it("delivers a notification reply", async () => {
    const { bridge, calls } = await loadBridge()
    const seen: NotificationReply[] = []
    bridge.onNotificationReply((r) => seen.push(r))
    const listener = calls.rendererListeners.get("bloom:notification-reply")?.[0]

    listener?.({}, { chatId: "chat-a", text: "on my way" })

    expect(seen).toEqual([{ chatId: "chat-a", text: "on my way" }])
  })

  it("removes only its own listener on unsubscribe", async () => {
    const { bridge, calls } = await loadBridge()
    const first: NavigationCommand[] = []
    const second: NavigationCommand[] = []
    const offFirst = bridge.onCommand((c) => first.push(c))
    bridge.onCommand((c) => second.push(c))

    offFirst()
    const listeners = calls.rendererListeners.get("bloom:command") ?? []
    listeners.forEach((l) => l({}, { type: "search" }))

    // The second subscriber is a different component (e.g. the chat list) and must
    // survive one component unmounting.
    expect(first).toEqual([])
    expect(second).toEqual([{ type: "search" }])
  })

  it("is idempotent enough to unsubscribe twice without throwing", async () => {
    const { bridge, calls } = await loadBridge()
    const off = bridge.onCommand(() => undefined)

    off()

    expect(() => off()).not.toThrow()
  })

  it("uses a distinct listener per subscription, so callbacks cannot cross over", async () => {
    const { bridge, calls } = await loadBridge()
    const a: unknown[] = []
    const b: unknown[] = []
    bridge.onDeepLink((p) => a.push(p))
    bridge.onDeepLink((p) => b.push(p))

    const listeners = calls.rendererListeners.get("bloom:deep-link") ?? []
    expect(new Set(listeners).size).toBe(2)

    // Emitting into only the first listener must not reach the second.
    listeners[0]?.({}, { url: "bloom://chat/x" })
    expect(a).toHaveLength(1)
    expect(b).toHaveLength(0)
  })

  it("registers nothing on a channel until a subscriber arrives", async () => {
    // Avoids a listener leak for features the renderer never uses.
    const { calls } = await loadBridge()

    expect(calls.rendererListeners.size).toBe(0)
  })

  it("keeps the three event channels separate", async () => {
    const { bridge, calls } = await loadBridge()
    bridge.onCommand(() => undefined)
    bridge.onDeepLink(() => undefined)
    bridge.onNotificationReply(() => undefined)

    expect([...calls.rendererListeners.keys()].sort()).toEqual([
      "bloom:command",
      "bloom:deep-link",
      "bloom:notification-reply",
    ])
  })
})

it("delivers cold-start links to the current subscriber after a remount", async () => {
  const { bridge, calls } = await loadBridge()
  let resolve!: (links: DeepLinkPayload[]) => void
  calls.invokeResults["bloom:deep-link-ready"] = new Promise<DeepLinkPayload[]>((done) => { resolve = done })
  const previous = vi.fn()
  const current = vi.fn()
  const off = bridge.onDeepLink(previous)
  off()
  calls.invokeResults["bloom:deep-link-ready"] = []
  bridge.onDeepLink(current)
  const link = { url: "bloom://join/token", joinToken: "token" }
  resolve([link])
  await Promise.resolve()
  await Promise.resolve()
  expect(previous).not.toHaveBeenCalled()
  expect(current).toHaveBeenCalledTimes(1)
  expect(current).toHaveBeenCalledWith(link)
})
