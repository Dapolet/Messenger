import { afterEach, describe, expect, it } from "vitest"
import { isAllowedPageUrl, isOpenableExternal } from "../navigation"

// navigation.ts is the window's steering guard: what a page frame may load in
// the main window, and which refused URLs are real external links worth
// handing to the OS browser. The allow-list is deliberately tiny — the app's
// own origin plus about:blank — so these cases are the ones that keep a link
// in a message from navigating the app somewhere it should not go.

const DEV_URL = "http://localhost:5173"

afterEach(() => {
  delete process.env.ELECTRON_RENDERER_URL
})

describe("isAllowedPageUrl (packaged)", () => {
  it("allows the app's own origin and anything under it", () => {
    expect(isAllowedPageUrl("app://renderer/")).toBe(true)
    expect(isAllowedPageUrl("app://renderer/index.html")).toBe(true)
    expect(isAllowedPageUrl("app://renderer/assets/app.js")).toBe(true)
  })

  it("allows the about:blank placeholder Chromium pops for in-page downloads", () => {
    expect(isAllowedPageUrl("about:blank")).toBe(true)
  })

  it("refuses a remote origin", () => {
    // The main window must never be navigated to a website — it would carry the
    // keychain/token bridge with it.
    expect(isAllowedPageUrl("https://example.com/")).toBe(false)
    expect(isAllowedPageUrl("http://localhost:5173/")).toBe(false)
  })

  it("refuses a foreign app:// host", () => {
    // Only app://renderer is the app's page; anything else claiming the scheme
    // is another payload.
    expect(isAllowedPageUrl("app://evil/index.html")).toBe(false)
  })

  it("refuses file:, javascript: and data: payloads", () => {
    expect(isAllowedPageUrl("file:///etc/hosts")).toBe(false)
    expect(isAllowedPageUrl("javascript:alert(1)")).toBe(false)
    expect(isAllowedPageUrl("data:text/html,<script>alert(1)</script>")).toBe(false)
  })

  it("refuses a string that is not a URL at all", () => {
    expect(isAllowedPageUrl("not a url")).toBe(false)
    expect(isAllowedPageUrl("")).toBe(false)
  })
})

describe("isAllowedPageUrl (dev)", () => {
  it("allows the Vite dev server origin when ELECTRON_RENDERER_URL is set", () => {
    process.env.ELECTRON_RENDERER_URL = DEV_URL
    expect(isAllowedPageUrl(`${DEV_URL}/`)).toBe(true)
    expect(isAllowedPageUrl(`${DEV_URL}/index.html`)).toBe(true)
  })

  it("still refuses every other origin in dev, including a different port", () => {
    process.env.ELECTRON_RENDERER_URL = DEV_URL
    expect(isAllowedPageUrl("https://example.com/")).toBe(false)
    expect(isAllowedPageUrl("http://localhost:5174/")).toBe(false)
    expect(isAllowedPageUrl("http://192.168.0.2:5173/")).toBe(false)
  })

  it("keeps app://renderer allowed even while running dev", () => {
    process.env.ELECTRON_RENDERER_URL = DEV_URL
    expect(isAllowedPageUrl("app://renderer/index.html")).toBe(true)
  })

  it("refuses dev with a malformed ELECTRON_RENDERER_URL rather than crashing", () => {
    process.env.ELECTRON_RENDERER_URL = "not a url"
    expect(isAllowedPageUrl("http://localhost:5173/")).toBe(false)
    expect(isAllowedPageUrl("app://renderer/")).toBe(true)
  })
})

describe("isOpenableExternal", () => {
  it("accepts https and http links as genuinely external", () => {
    expect(isOpenableExternal("https://example.com/path?q=1")).toBe(true)
    expect(isOpenableExternal("http://example.com/")).toBe(true)
  })

  it("refuses schemes that must stay inside the app", () => {
    expect(isOpenableExternal("app://renderer/index.html")).toBe(false)
    expect(isOpenableExternal("file:///etc/hosts")).toBe(false)
    expect(isOpenableExternal("javascript:alert(1)")).toBe(false)
    expect(isOpenableExternal("data:text/html,hi")).toBe(false)
  })

  it("refuses garbage", () => {
    expect(isOpenableExternal("not a url")).toBe(false)
    expect(isOpenableExternal("")).toBe(false)
  })
})