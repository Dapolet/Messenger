import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { BloomBridge, DeepLinkPayload, NavigationCommand } from "../../../preload/api"

// desktop.ts is the renderer's only view of the Electron bridge, and the same
// renderer bundle also ships as a plain web app (pnpm dev:web) where the bridge
// does not exist. Every function here has to work in both worlds, which is why
// the file exists at all — the UI should never branch on the runtime.
//
// The module reads globalThis.bloom once, at load. So which world a test is in
// is decided by the state of that global *before* the import, and each case needs
// its own module instance. `loads` below is the only way to get one.

type BridgeCall = { name: string; args: unknown[] }

function fakeBridge(): { bridge: BloomBridge; calls: BridgeCall[] } {
  const calls: BridgeCall[] = []
  const record =
    (name: string, result?: unknown) =>
    (...args: unknown[]) => {
      calls.push({ name, args })
      return result
    }

  const bridge = {
    getRefreshToken: record("getRefreshToken", "token"),
    setRefreshToken: record("setRefreshToken", true),
    clearRefreshToken: record("clearRefreshToken"),
    getAppInfo: record("getAppInfo", Promise.resolve({ platform: "darwin", version: "1.0.0", isPackaged: true })),
    notify: record("notify", Promise.resolve(true)),
    onNotificationReply: record("onNotificationReply", () => () => {}),
    setUnreadCount: record("setUnreadCount"),
    onCommand: record("onCommand", () => () => {}),
    onDeepLink: record("onDeepLink", () => () => {}),
    getLoginItem: record("getLoginItem", Promise.resolve(false)),
    setLoginItem: record("setLoginItem", Promise.resolve(true)),
  } as unknown as BloomBridge

  return { bridge, calls }
}

/** Loads desktop.ts with `bloom` either present or absent. */
async function loads(
  present: boolean,
): Promise<{ mod: typeof import("../desktop"); calls: BridgeCall[] }> {
  vi.resetModules()
  const g = globalThis as { bloom?: BloomBridge }
  if (present) {
    const fake = fakeBridge()
    g.bloom = fake.bridge
    const mod = await import("../desktop")
    return { mod, calls: fake.calls }
  }
  delete g.bloom
  const mod = await import("../desktop")
  return { mod, calls: [] }
}

afterEach(() => {
  delete (globalThis as { bloom?: BloomBridge }).bloom
  vi.resetModules()
})

describe("on the plain web build", () => {
  // The important half. A missing bridge must degrade to a no-op, not a crash:
  // pnpm dev:web and the browser build load this same bundle.
  it("reports that it is not desktop", async () => {
    const { mod } = await loads(false)
    expect(mod.isDesktop()).toBe(false)
  })

  it("resolves app info to undefined", async () => {
    // The caller cannot distinguish "web" from "desktop that failed", so
    // undefined is the signal, and the About panel hides itself on it.
    const { mod } = await loads(false)
    await expect(mod.getAppInfo()).resolves.toBeUndefined()
  })

  it("resolves the login item to false", async () => {
    // Settings only renders the launch-at-login toggle when isDesktop(), but
    // resolving false means a race cannot show a toggle that does nothing.
    const { mod } = await loads(false)
    await expect(mod.getLoginItem()).resolves.toBe(false)
  })

  it("resolves setLoginItem to false without claiming success", async () => {
    const { mod } = await loads(false)
    await expect(mod.setLoginItem(true)).resolves.toBe(false)
  })

  it("no-ops notify and setUnreadCount", async () => {
    const { mod } = await loads(false)
    expect(() => mod.notify({ title: "hi" })).not.toThrow()
    expect(() => mod.setUnreadCount(4)).not.toThrow()
  })

  it("returns undefined from the subscriptions, so callers skip cleanup", async () => {
    // The subscribe functions return an unsubscribe. On the web there is nothing
    // to unsubscribe, and returning a no-op function instead would imply a
    // subscription exists.
    const { mod } = await loads(false)
    expect(mod.onCommand(() => {})).toBeUndefined()
    expect(mod.onDeepLink(() => {})).toBeUndefined()
    expect(mod.onNotificationReply(() => {})).toBeUndefined()
  })
})

describe("on the desktop build", () => {
  it("reports that it is desktop", async () => {
    const { mod } = await loads(true)
    expect(mod.isDesktop()).toBe(true)
  })

  it("forwards the app info promise", async () => {
    const { mod } = await loads(true)
    await expect(mod.getAppInfo()).resolves.toEqual({
      platform: "darwin",
      version: "1.0.0",
      isPackaged: true,
    })
  })

  it("forwards notify", async () => {
    const { mod, calls } = await loads(true)
    mod.notify({ title: "Ada", body: "see you at 6", chatId: "chat-1" })

    expect(calls.at(-1)).toEqual({
      name: "notify",
      args: [{ title: "Ada", body: "see you at 6", chatId: "chat-1" }],
    })
  })

  it("fires and forgets notify rather than making the caller await it", async () => {
    // notify returns void, not a promise. That is deliberate: showing a
    // notification should not make a message-send await the OS, and a failure
    // here must not become an unhandled rejection in the send path.
    const { mod, calls } = await loads(true)
    expect(mod.notify({ title: "hi" })).toBeUndefined()
    expect(calls.some((c) => c.name === "notify")).toBe(true)
  })

  it("forwards the unread count", async () => {
    const { mod, calls } = await loads(true)
    mod.setUnreadCount(9)
    expect(calls.at(-1)).toEqual({ name: "setUnreadCount", args: [9] })
  })

  it("forwards the login item reads and writes", async () => {
    const { mod, calls } = await loads(true)
    await mod.getLoginItem()
    await mod.setLoginItem(true)

    expect(calls.filter((c) => c.name === "getLoginItem")).toHaveLength(1)
    expect(calls.at(-1)).toEqual({ name: "setLoginItem", args: [true] })
  })
})

describe("subscriptions", () => {
  // The unsubscribe return is what makes a re-register safe: a component that
  // re-renders with a new closure can drop the old listener instead of leaking
  // one per render.

  for (const [name, channel] of [
    ["onCommand", "onCommand"],
    ["onDeepLink", "onDeepLink"],
    ["onNotificationReply", "onNotificationReply"],
  ] as const) {
    it(`${name} returns the bridge's unsubscribe function`, async () => {
      vi.resetModules()
      const unsubscribe = vi.fn()
      const g = globalThis as { bloom?: BloomBridge }
      g.bloom = {
        [channel]: () => unsubscribe,
      } as unknown as BloomBridge
      const mod = await import("../desktop")

      const cb = () => {}
      expect(mod[name](cb)).toBe(unsubscribe)
    })

    it(`${name} passes the callback through`, async () => {
      vi.resetModules()
      const seen: unknown[] = []
      const g = globalThis as { bloom?: BloomBridge }
      g.bloom = {
        [channel]: (cb: unknown) => {
          seen.push(cb)
          return () => {}
        },
      } as unknown as BloomBridge
      const mod = await import("../desktop")

      const cb = () => {}
      mod[name](cb as never)
      expect(seen).toEqual([cb])
    })
  }

  it("delivers a command to the registered callback", async () => {
    // End to end through the fake: what the main process sends is what the UI
    // callback receives, with the payload untouched.
    let handler: ((cmd: NavigationCommand) => void) | undefined
    vi.resetModules()
    const g = globalThis as { bloom?: BloomBridge }
    g.bloom = {
      onCommand: (cb: (cmd: NavigationCommand) => void) => {
        handler = cb
        return () => {}
      },
    } as unknown as BloomBridge
    const mod = await import("../desktop")

    const received: NavigationCommand[] = []
    mod.onCommand((c) => received.push(c))
    handler?.({ type: "focus-switcher" })

    expect(received).toEqual([{ type: "focus-switcher" }])
  })

  it("delivers a deep link to the registered callback", async () => {
    let handler: ((p: DeepLinkPayload) => void) | undefined
    vi.resetModules()
    const g = globalThis as { bloom?: BloomBridge }
    g.bloom = {
      onDeepLink: (cb: (p: DeepLinkPayload) => void) => {
        handler = cb
        return () => {}
      },
    } as unknown as BloomBridge
    const mod = await import("../desktop")

    const received: DeepLinkPayload[] = []
    mod.onDeepLink((p) => received.push(p))
    handler?.({ url: "bloom://chat/chat-1", chatId: "chat-1" })

    expect(received).toHaveLength(1)
    expect(received[0]?.chatId).toBe("chat-1")
  })

  it("stops delivering after the unsubscribe is called", async () => {
    // The leak this guards: a Settings pane that re-registers on every render
    // would otherwise leave a listener per render, and a shortcut would fire
    // dozens of times.
    let handler: ((cmd: NavigationCommand) => void) | undefined
    vi.resetModules()
    const g = globalThis as { bloom?: BloomBridge }
    g.bloom = {
      onCommand: (cb: (cmd: NavigationCommand) => void) => {
        handler = cb
        return () => {
          handler = undefined
        }
      },
    } as unknown as BloomBridge
    const mod = await import("../desktop")

    const received: NavigationCommand[] = []
    const stop = mod.onCommand((c) => received.push(c))
    handler?.({ type: "search" })
    stop?.()
    handler?.({ type: "search" })

    expect(received).toHaveLength(1)
  })
})
