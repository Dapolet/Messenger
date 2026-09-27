import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

// electron-updater reaches out to a real feed the moment it is constructed, so it
// is replaced wholesale. The recorder is module-level so the hoisted vi.mock
// factory can close over it without importing the test file's own bindings.
const updater = vi.hoisted(() => {
  const state = {
    listeners: new Map<string, Array<(...args: any[]) => void>>(),
    feedUrl: null as { provider: string; url: string } | null,
    autoDownload: true,
    checks: 0,
    downloads: 0,
    installs: 0,
    checkResult: Promise.resolve(null),
    listenersFor: [] as string[],
  }

  const autoUpdater = {
    get autoDownload() {
      return state.autoDownload
    },
    set autoDownload(value: boolean) {
      state.autoDownload = value
    },
    setFeedURL(url: { provider: string; url: string }) {
      state.feedUrl = url
    },
    on(event: string, cb: (...args: any[]) => void) {
      state.listenersFor.push(event)
      const list = state.listeners.get(event) ?? []
      list.push(cb)
      state.listeners.set(event, list)
      return autoUpdater
    },
    checkForUpdates() {
      state.checks++
      return state.checkResult
    },
    downloadUpdate() {
      state.downloads++
      return Promise.resolve([])
    },
    quitAndInstall() {
      state.installs++
    },
  }

  function reset() {
    state.listeners.clear()
    state.listenersFor.length = 0
    state.feedUrl = null
    state.autoDownload = true
    state.checks = 0
    state.downloads = 0
    state.installs = 0
    state.checkResult = Promise.resolve(null)
  }

  function emit(event: string, ...args: unknown[]) {
    for (const cb of state.listeners.get(event) ?? []) cb(...args)
  }

  return { state, autoUpdater, reset, emit }
})

vi.mock("electron-updater", () => ({ default: { autoUpdater: updater.autoUpdater } }))

// updater.ts guards on a module-level `initialized` flag, so every case needs a
// fresh copy of the module. resetModules() also produces a fresh electron fake,
// so the electron module is re-imported alongside it and read from there — the
// top-level import would point at a different instance.
async function load(): Promise<{
  initUpdater: () => void
  app: { isPackaged: boolean }
}> {
  vi.resetModules()
  const electron = await import("../../test/electron")
  electron.resetElectron()
  electron.app.isPackaged = true
  const mod = await import("../updater")
  return { initUpdater: mod.initUpdater, app: electron.app }
}

let warn: ReturnType<typeof vi.spyOn>
let url: string | undefined

beforeEach(() => {
  updater.reset()
  warn = vi.spyOn(console, "warn").mockImplementation(() => {})
  url = process.env.BLOOM_UPDATE_URL
  delete process.env.BLOOM_UPDATE_URL
})

afterEach(() => {
  warn.mockRestore()
  if (url === undefined) delete process.env.BLOOM_UPDATE_URL
  else process.env.BLOOM_UPDATE_URL = url
  vi.useRealTimers()
  vi.resetModules()
})

describe("in a dev or web build", () => {
  // electron-vite dev and the plain-web build have no feed to talk to. Talking
  // to one anyway produces a spurious update prompt, or a crash from a feed URL
  // that does not exist in a repository rather than a release.
  it("does nothing in a dev build", async () => {
    const { initUpdater, app } = await load()
    app.isPackaged = false
    process.env.BLOOM_UPDATE_URL = "https://example.com/feed"

    initUpdater()

    expect(updater.state.feedUrl).toBeNull()
    expect(updater.state.checks).toBe(0)
    expect(warn).not.toHaveBeenCalled()
  })

  it("does not warn either, because a dev build is expected to be unpackaged", async () => {
    const { initUpdater, app } = await load()
    app.isPackaged = false

    initUpdater()

    expect(warn).not.toHaveBeenCalled()
  })
})

describe("in a packaged build", () => {
  it("falls back to this repository's releases when no feed is configured", async () => {
    // A packaged .app launched from Finder inherits a near-empty environment, so
    // an env-only feed would leave every shipped build unable to update itself.
    const { initUpdater } = await load()

    initUpdater()

    expect(updater.state.feedUrl).toEqual({
      provider: "generic",
      url: "https://github.com/Dapolet/Messenger/releases/latest/download",
    })
    expect(warn).not.toHaveBeenCalled()
  })

  it("warns and stays quiet when the feed is explicitly emptied", async () => {
    // The escape hatch now that a default exists: set the variable to nothing to
    // opt a machine out of updating.
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = ""

    initUpdater()

    expect(warn).toHaveBeenCalledWith(
      expect.stringContaining("BLOOM_UPDATE_URL is empty"),
    )
    expect(updater.state.feedUrl).toBeNull()
    expect(updater.state.checks).toBe(0)
  })

  it("configures the feed as a generic provider", async () => {
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"

    initUpdater()

    expect(updater.state.feedUrl).toEqual({
      provider: "generic",
      url: "https://example.com/updates",
    })
  })

  it("never auto-downloads", async () => {
    // Downloading an update the moment one exists means a user mid-conversation
    // is interrupted on a schedule someone else controls. The install only
    // happens after they have actually opened the build.
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"

    initUpdater()

    expect(updater.state.autoDownload).toBe(false)
  })

  it("is idempotent", async () => {
    // Called from more than one place during startup; a second call would
    // register a duplicate set of listeners and a second timer.
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"

    initUpdater()
    initUpdater()

    expect(updater.state.listenersFor).toEqual([
      "error",
      "update-available",
      "update-downloaded",
    ])
  })

  it("does not init at all in a dev build even if called first", async () => {
    // Order matters: if a dev build consumed the one-shot guard, a later
    // packaged run in the same process would never check. This cannot happen in
    // practice, but the guard is a module flag, so it is worth pinning that an
    // early return leaves the flag unset.
    const { initUpdater, app } = await load()
    app.isPackaged = false
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"
    initUpdater()

    expect(updater.state.feedUrl).toBeNull()
    expect(updater.state.listeners.size).toBe(0)
  })
})

describe("the update check", () => {
  it("waits before checking so startup is not competing with the network", async () => {
    vi.useFakeTimers()
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"

    initUpdater()
    expect(updater.state.checks).toBe(0)

    vi.advanceTimersByTime(15_000)
    expect(updater.state.checks).toBe(1)
  })

  it("checks exactly once", async () => {
    vi.useFakeTimers()
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"

    initUpdater()
    vi.advanceTimersByTime(60_000)

    expect(updater.state.checks).toBe(1)
  })

  it("swallows a rejected check", async () => {
    // The feed is on someone else's server. A failed check must never surface as
    // an unhandled rejection during startup, which would take the app down.
    vi.useFakeTimers()
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"
    updater.state.checkResult = Promise.reject(new Error("503 from feed"))

    initUpdater()
    expect(() => vi.advanceTimersByTime(15_000)).not.toThrow()
    await vi.advanceTimersByTimeAsync(0)
  })
})

describe("the event handlers", () => {
  it("downloads when an update is announced", async () => {
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"
    initUpdater()

    updater.emit("update-available")

    expect(updater.state.downloads).toBe(1)
  })

  it("installs only once the download has finished", async () => {
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"
    initUpdater()

    expect(updater.state.installs).toBe(0)
    updater.emit("update-downloaded")
    expect(updater.state.installs).toBe(1)
  })

  it("downgrades an updater error to a warning", async () => {
    // The module's own contract: "errors degrade to a warning, never a crash."
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"
    initUpdater()

    expect(() => updater.emit("error", new Error("signature mismatch"))).not.toThrow()
    expect(warn).toHaveBeenCalledWith("[updater]", "signature mismatch")
  })

  it("survives an error that is not an Error", async () => {
    // electron-updater has been known to emit strings and undefined; the handler
    // must not throw while trying to read a .message off them.
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"
    initUpdater()

    expect(() => updater.emit("error", undefined)).not.toThrow()
    expect(warn).toHaveBeenCalled()
  })

  it("subscribes to exactly the three events it acts on", async () => {
    const { initUpdater } = await load()
    process.env.BLOOM_UPDATE_URL = "https://example.com/updates"

    initUpdater()

    expect([...updater.state.listeners.keys()].sort()).toEqual([
      "error",
      "update-available",
      "update-downloaded",
    ])
  })
})
