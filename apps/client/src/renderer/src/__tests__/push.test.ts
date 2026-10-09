import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { decodeBase64Url } from "../push"

const apiMocks = vi.hoisted(() => ({
  pushKey: vi.fn(),
  pushSubscribe: vi.fn(),
  pushUnsubscribe: vi.fn(),
}))

vi.mock("../api", () => apiMocks)

/**
 * Installs just enough of a browser for pushSupported() to see a push-capable
 * environment, and optionally an Electron bridge so isDesktop() flips. The
 * renderer is tested under the "node" environment, so window/PushManager have to
 * be faked and `navigator` (a read-only global in modern Node) redefined.
 */
function stubBrowser(opts: { desktop?: boolean; push?: boolean } = {}): void {
  const { desktop = false, push = true } = opts
  const g = globalThis as Record<string, unknown>
  if (desktop) g.bloom = { notify: vi.fn() }
  else delete g.bloom

  // push.ts feature-detects through `in` but *calls* the bare globals, so both
  // have to exist for the module to behave as it does in a browser. Note the
  // keys must be deleted rather than set to undefined: `"X" in obj` is true for
  // an explicitly-undefined property, which would defeat the feature test.
  g.window = g
  if (push) {
    g.PushManager = class {}
    g.Notification = class {}
  } else {
    delete g.PushManager
    delete g.Notification
  }
  Object.defineProperty(globalThis, "navigator", {
    value: { serviceWorker: push ? {} : undefined },
    configurable: true,
    writable: true,
  })
}

/** Replaces the Notification global with a controllable permission stub. */
function stubNotification(permission: string, requestPermission = vi.fn()): void {
  Object.defineProperty(globalThis, "Notification", {
    value: { permission, requestPermission },
    configurable: true,
    writable: true,
  })
}

/** Replaces navigator.serviceWorker with a controllable registration stub. */
function stubServiceWorker(value: unknown): void {
  Object.defineProperty(globalThis.navigator, "serviceWorker", {
    value,
    configurable: true,
    writable: true,
  })
}

/** Fresh module graph so desktop.ts re-reads the bridge at import time. */
async function loadPush() {
  vi.resetModules()
  return await import("../push")
}

describe("decodeBase64Url", () => {
  it("decodes a padded base64 string", () => {
    expect(Array.from(decodeBase64Url("aGVsbG8="))).toEqual([...Buffer.from("hello")])
  })

  it("decodes the base64url alphabet (- and _)", () => {
    const bytes = decodeBase64Url("-_8=")
    expect(bytes).toBeInstanceOf(Uint8Array)
    expect(bytes[0]).toBe(0xfb)
    expect(bytes[1]).toBe(0xff)
  })

  it("handles input with no padding", () => {
    expect(Array.from(decodeBase64Url("aGk"))).toEqual([...Buffer.from("hi")])
  })

  it("returns an empty array for empty input", () => {
    expect(Array.from(decodeBase64Url(""))).toEqual([])
  })
})

/**
 * Regression: the desktop build showed a "Push notifications" toggle that could
 * only ever fail. The app:// scheme is not registered with `serviceWorkers` and
 * main/permissions.ts denies the "notifications" permission, so
 * Notification.requestPermission() always resolved "denied" and the user got
 * "Could not update push notifications." no matter what they clicked. The
 * desktop build uses native IPC notifications instead, so the whole module must
 * be inert there.
 */
describe("pushSupported", () => {
  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.bloom
    delete g.window
    delete g.Notification
    delete g.PushManager
    vi.unstubAllGlobals()
  })

  it("is true in a push-capable browser", async () => {
    stubBrowser()
    const push = await loadPush()
    expect(push.pushSupported()).toBe(true)
  })

  it("is false on the desktop build, even though the globals look push-capable", async () => {
    stubBrowser({ desktop: true })
    const push = await loadPush()
    expect(push.pushSupported()).toBe(false)
  })

  it("is false when the browser has no PushManager", async () => {
    stubBrowser({ push: false })
    const push = await loadPush()
    expect(push.pushSupported()).toBe(false)
  })

  it("reports 'unsupported' instead of a bare false on desktop", async () => {
    stubBrowser({ desktop: true })
    const push = await loadPush()
    expect(await push.enablePush()).toEqual({ ok: false, reason: "unsupported" })
    expect(await push.disablePush()).toEqual({ ok: false, reason: "unsupported" })
  })
})

describe("enablePush failure reasons", () => {
  beforeEach(() => {
    apiMocks.pushKey.mockReset()
    apiMocks.pushSubscribe.mockReset()
    apiMocks.pushUnsubscribe.mockReset()
  })

  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.bloom
    delete g.window
    delete g.Notification
    delete g.PushManager
    vi.unstubAllGlobals()
  })

  it("reports permission-denied when the user blocks the prompt", async () => {
    stubBrowser()
    const push = await loadPush()
    const reg = { pushManager: { getSubscription: vi.fn(), subscribe: vi.fn() } }
    stubServiceWorker({ register: vi.fn().mockResolvedValue(reg), getRegistration: vi.fn() })
    stubNotification("default", vi.fn().mockResolvedValue("denied"))

    expect(await push.enablePush()).toEqual({ ok: false, reason: "permission-denied" })
    expect(apiMocks.pushKey).not.toHaveBeenCalled()
  })

  it("reports service-worker-failed when registration is refused", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ register: vi.fn().mockRejectedValue(new Error("no sw")) })

    expect(await push.enablePush()).toEqual({ ok: false, reason: "service-worker-failed" })
  })

  it("reports server-disabled when the server has no VAPID key", async () => {
    stubBrowser()
    const push = await loadPush()
    const subscribe = vi.fn()
    const reg = {
      pushManager: { getSubscription: vi.fn().mockResolvedValue(undefined), subscribe },
    }
    stubServiceWorker({ register: vi.fn().mockResolvedValue(reg), getRegistration: vi.fn() })
    stubNotification("granted")
    apiMocks.pushKey.mockResolvedValue({ publicKey: "", enabled: false })

    expect(await push.enablePush()).toEqual({ ok: false, reason: "server-disabled" })
    expect(subscribe).not.toHaveBeenCalled()
  })

  it("reports request-failed when the server is unreachable", async () => {
    stubBrowser()
    const push = await loadPush()
    const reg = {
      pushManager: { getSubscription: vi.fn().mockResolvedValue(undefined), subscribe: vi.fn() },
    }
    stubServiceWorker({ register: vi.fn().mockResolvedValue(reg), getRegistration: vi.fn() })
    stubNotification("granted")
    apiMocks.pushKey.mockRejectedValue(new Error("offline"))

    expect(await push.enablePush()).toEqual({ ok: false, reason: "request-failed" })
  })

  it("succeeds and stores the subscription when everything is wired up", async () => {
    stubBrowser()
    const push = await loadPush()
    const sub = {
      toJSON: () => ({ endpoint: "https://push.example/x", keys: { p256dh: "a", auth: "b" } }),
    }
    const subscribe = vi.fn().mockResolvedValue(sub)
    const reg = {
      pushManager: { getSubscription: vi.fn().mockResolvedValue(undefined), subscribe },
    }
    stubServiceWorker({ register: vi.fn().mockResolvedValue(reg), getRegistration: vi.fn() })
    stubNotification("granted")
    apiMocks.pushKey.mockResolvedValue({ publicKey: "aGVsbG8=", enabled: true })
    apiMocks.pushSubscribe.mockResolvedValue(undefined)

    expect(await push.enablePush()).toEqual({ ok: true })
    expect(subscribe).toHaveBeenCalledOnce()
    expect(apiMocks.pushSubscribe).toHaveBeenCalledWith({
      endpoint: "https://push.example/x",
      keys: { p256dh: "a", auth: "b" },
    })
  })
})

describe("registerServiceWorker", () => {
  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.bloom
    delete g.window
    delete g.Notification
    delete g.PushManager
    vi.unstubAllGlobals()
  })

  it("registers /sw.js at the root scope and returns the registration", async () => {
    stubBrowser()
    const push = await loadPush()
    const reg = { pushManager: {} }
    const register = vi.fn().mockResolvedValue(reg)
    stubServiceWorker({ register })

    expect(await push.registerServiceWorker()).toBe(reg)
    // The root scope is required: the service worker is what the browser posts
    // push payloads to, and a worker registered at /sw.js is not in scope for /
    // otherwise.
    expect(register).toHaveBeenCalledWith("/sw.js", { scope: "/" })
  })

  it("waits for the freshly-registered worker to activate before returning", async () => {
    // Regression: pushManager.subscribe rejects with an InvalidStateError while
    // the worker is still installing — which surfaced as "Your browser could
    // not subscribe to push notifications." even though permission was granted.
    // register() resolves early on a first visit, so the registration must be
    // handed on only once ready resolves.
    stubBrowser()
    const push = await loadPush()
    const reg = { pushManager: {} }
    let settleReady: () => void = () => {}
    const ready = new Promise<typeof reg>((resolve) => {
      settleReady = () => resolve(reg)
    })
    stubServiceWorker({ register: vi.fn().mockResolvedValue(reg), ready })

    const pending = push.registerServiceWorker()
    let settled = false
    void pending.then(() => {
      settled = true
    })
    await new Promise((r) => setTimeout(r, 5))
    expect(settled).toBe(false)
    settleReady()
    expect(await pending).toBe(reg)
  })

  it("returns null instead of throwing when registration is refused", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ register: vi.fn().mockRejectedValue(new Error("blocked")) })

    // Callers treat null as "service-worker-failed" and surface a reason, so a
    // rejection escaping here would bypass the typed PushResult.
    expect(await push.registerServiceWorker()).toBeNull()
  })

  it("returns null without touching the browser on desktop", async () => {
    stubBrowser({ desktop: true })
    const push = await loadPush()
    const register = vi.fn()
    stubServiceWorker({ register })

    expect(await push.registerServiceWorker()).toBeNull()
    expect(register).not.toHaveBeenCalled()
  })
})

/**
 * The Settings toggle shows "on" when both the local browser and the server agree
 * a subscription exists. A false positive here leaves the user toggling a switch
 * that does nothing.
 */
describe("isPushActive", () => {
  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.bloom
    delete g.window
    delete g.Notification
    delete g.PushManager
    vi.unstubAllGlobals()
  })

  it("is true when permission is granted and a local subscription exists", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({
      getRegistration: vi.fn().mockResolvedValue({
        pushManager: { getSubscription: vi.fn().mockResolvedValue({ endpoint: "https://push/x" }) },
      }),
    })
    stubNotification("granted")

    expect(await push.isPushActive()).toBe(true)
  })

  it("is false when permission has not been granted", async () => {
    // Checked first and without touching the service worker: a denied permission
    // means the browser will not deliver anything even with a stored sub.
    stubBrowser()
    const push = await loadPush()
    const getRegistration = vi.fn()
    stubServiceWorker({ getRegistration })
    stubNotification("denied")

    expect(await push.isPushActive()).toBe(false)
    expect(getRegistration).not.toHaveBeenCalled()
  })

  it("is false when permission has never been asked for", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ getRegistration: vi.fn() })
    stubNotification("default")

    expect(await push.isPushActive()).toBe(false)
  })

  it("is false when there is no registration at all", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ getRegistration: vi.fn().mockResolvedValue(undefined) })
    stubNotification("granted")

    expect(await push.isPushActive()).toBe(false)
  })

  it("is false when the registration has no subscription", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({
      getRegistration: vi.fn().mockResolvedValue({
        pushManager: { getSubscription: vi.fn().mockResolvedValue(null) },
      }),
    })
    stubNotification("granted")

    expect(await push.isPushActive()).toBe(false)
  })

  it("is false when the browser throws, rather than rejecting the toggle", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ getRegistration: vi.fn().mockRejectedValue(new Error("no storage")) })
    stubNotification("granted")

    expect(await push.isPushActive()).toBe(false)
  })

  it("is false on desktop", async () => {
    stubBrowser({ desktop: true })
    const push = await loadPush()
    const getRegistration = vi.fn()
    stubServiceWorker({ getRegistration })
    stubNotification("granted")

    expect(await push.isPushActive()).toBe(false)
    expect(getRegistration).not.toHaveBeenCalled()
  })
})

describe("pushEnabledByServer", () => {
  beforeEach(() => {
    apiMocks.pushKey.mockReset()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("reports the server's enabled flag", async () => {
    stubBrowser()
    const push = await loadPush()
    apiMocks.pushKey.mockResolvedValue({ enabled: true, publicKey: "k" })

    expect(await push.pushEnabledByServer()).toBe(true)
  })

  it("is false when the server call fails", async () => {
    // Deliberately not an error: Settings uses this to pick its initial state,
    // and a network blip should not render the toggle as an error state.
    stubBrowser()
    const push = await loadPush()
    apiMocks.pushKey.mockRejectedValue(new Error("offline"))

    expect(await push.pushEnabledByServer()).toBe(false)
  })
})

describe("unsubscribePushLocal", () => {
  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.bloom
    delete g.window
    delete g.Notification
    delete g.PushManager
    vi.unstubAllGlobals()
  })

  it("unsubscribes the local subscription without calling the server", async () => {
    // The server side is handled separately by disablePush; this is the local
    // teardown for when the session goes away.
    stubBrowser()
    const push = await loadPush()
    const sub = { endpoint: "https://push/x", unsubscribe: vi.fn().mockResolvedValue(true) }
    stubServiceWorker({
      getRegistration: vi
        .fn()
        .mockResolvedValue({ pushManager: { getSubscription: vi.fn().mockResolvedValue(sub) } }),
    })

    await push.unsubscribePushLocal()

    expect(sub.unsubscribe).toHaveBeenCalledOnce()
    expect(apiMocks.pushUnsubscribe).not.toHaveBeenCalled()
  })

  it("is a no-op when there is no registration", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ getRegistration: vi.fn().mockResolvedValue(undefined) })

    await expect(push.unsubscribePushLocal()).resolves.toBeUndefined()
  })

  it("is a no-op when there is no subscription", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({
      getRegistration: vi
        .fn()
        .mockResolvedValue({ pushManager: { getSubscription: vi.fn().mockResolvedValue(null) } }),
    })

    await expect(push.unsubscribePushLocal()).resolves.toBeUndefined()
  })

  it("swallows a browser failure", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ getRegistration: vi.fn().mockRejectedValue(new Error("no storage")) })

    await expect(push.unsubscribePushLocal()).resolves.toBeUndefined()
  })

  it("does nothing on desktop", async () => {
    stubBrowser({ desktop: true })
    const push = await loadPush()
    const getRegistration = vi.fn()
    stubServiceWorker({ getRegistration })

    await push.unsubscribePushLocal()

    expect(getRegistration).not.toHaveBeenCalled()
  })
})

/**
 * The service worker posts this when a notification is clicked. The payload's
 * chatId is what decides which conversation opens, so an unrecognised message
 * type must be ignored rather than opening an arbitrary chat.
 */
describe("onServiceWorkerMessage", () => {
  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.bloom
    delete g.window
    delete g.Notification
    delete g.PushManager
    vi.unstubAllGlobals()
  })

  it("delivers the chat id for an open-chat message", async () => {
    stubBrowser()
    const push = await loadPush()
    const add = vi.fn()
    stubServiceWorker({ addEventListener: add, removeEventListener: vi.fn() })
    const cb = vi.fn()

    push.onServiceWorkerMessage(cb)
    const handler = add.mock.calls[0]?.[1] as (e: MessageEvent) => void
    handler({ data: { type: "bloom:open-chat", chatId: "chat-9" } } as MessageEvent)

    expect(cb).toHaveBeenCalledWith("chat-9")
  })

  it("delivers null when the message carries no chat id", async () => {
    // Reached when the notification had no conversation to open; the callback
    // still has to fire so the caller can fall back to the chat list.
    stubBrowser()
    const push = await loadPush()
    const add = vi.fn()
    stubServiceWorker({ addEventListener: add, removeEventListener: vi.fn() })
    const cb = vi.fn()

    push.onServiceWorkerMessage(cb)
    const handler = add.mock.calls[0]?.[1] as (e: MessageEvent) => void
    handler({ data: { type: "bloom:open-chat", chatId: null } } as MessageEvent)

    expect(cb).toHaveBeenCalledWith(null)
  })

  it("ignores other message types", async () => {
    stubBrowser()
    const push = await loadPush()
    const add = vi.fn()
    stubServiceWorker({ addEventListener: add, removeEventListener: vi.fn() })
    const cb = vi.fn()

    push.onServiceWorkerMessage(cb)
    const handler = add.mock.calls[0]?.[1] as (e: MessageEvent) => void
    handler({ data: { type: "bloom:something-else", chatId: "chat-9" } } as MessageEvent)

    expect(cb).not.toHaveBeenCalled()
  })

  it("ignores a message with no data at all", async () => {
    // A service worker can post anything on this channel, including null.
    stubBrowser()
    const push = await loadPush()
    const add = vi.fn()
    stubServiceWorker({ addEventListener: add, removeEventListener: vi.fn() })
    const cb = vi.fn()

    push.onServiceWorkerMessage(cb)
    const handler = add.mock.calls[0]?.[1] as (e: MessageEvent) => void
    handler({ data: null } as MessageEvent)

    expect(cb).not.toHaveBeenCalled()
  })

  it("removes the listener when unsubscribed", async () => {
    stubBrowser()
    const push = await loadPush()
    const remove = vi.fn()
    const add = vi.fn()
    stubServiceWorker({ addEventListener: add, removeEventListener: remove })

    const off = push.onServiceWorkerMessage(vi.fn())
    const handler = add.mock.calls[0]?.[1]
    off()

    // The same function reference, so React effect re-runs do not leak listeners.
    expect(remove).toHaveBeenCalledWith("message", handler)
  })

  it("returns a no-op unsubscribe when there is no service worker", async () => {
    stubBrowser()
    const push = await loadPush()
    Object.defineProperty(globalThis, "navigator", { value: {}, configurable: true, writable: true })

    const off = push.onServiceWorkerMessage(vi.fn())

    expect(() => off()).not.toThrow()
  })
})

describe("disablePush", () => {
  beforeEach(() => {
    apiMocks.pushUnsubscribe.mockReset()
  })

  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.bloom
    delete g.window
    delete g.Notification
    delete g.PushManager
    vi.unstubAllGlobals()
  })

  it("succeeds when there is no subscription to remove", async () => {
    stubBrowser()
    const push = await loadPush()
    stubServiceWorker({ getRegistration: vi.fn().mockResolvedValue(undefined) })

    expect(await push.disablePush()).toEqual({ ok: true })
    expect(apiMocks.pushUnsubscribe).not.toHaveBeenCalled()
  })

  it("unsubscribes server-side and locally, and still succeeds if the server call fails", async () => {
    stubBrowser()
    const push = await loadPush()
    const local = {
      endpoint: "https://push.example/abc",
      unsubscribe: vi.fn().mockResolvedValue(true),
    }
    stubServiceWorker({
      getRegistration: vi
        .fn()
        .mockResolvedValue({ pushManager: { getSubscription: vi.fn().mockResolvedValue(local) } }),
    })
    apiMocks.pushUnsubscribe.mockRejectedValue(new Error("row already gone"))

    expect(await push.disablePush()).toEqual({ ok: true })
    expect(apiMocks.pushUnsubscribe).toHaveBeenCalledWith("https://push.example/abc")
    expect(local.unsubscribe).toHaveBeenCalled()
  })
})
