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
  if (desktop) g.morse = { notify: vi.fn() }
  else delete g.morse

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
    delete g.morse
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
    delete g.morse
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

describe("disablePush", () => {
  beforeEach(() => {
    apiMocks.pushUnsubscribe.mockReset()
  })

  afterEach(() => {
    const g = globalThis as Record<string, unknown>
    delete g.morse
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
