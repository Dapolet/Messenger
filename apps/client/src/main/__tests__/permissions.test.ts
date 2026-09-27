import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { calls, resetElectron } from "../../test/electron"
import { registerPermissions } from "../permissions"

// permissions.ts is the renderer's capability gate. The renderer loads remote
// content (a web page in a WebPush-invoked notification, an avatar fetched from
// someone else's server, a link preview), so this allowlist is the boundary
// between "Bloom needs the microphone to record a voice message" and "any page
// loaded in this window can turn on the camera and read the clipboard".

const APP_ORIGIN = "app://renderer"

beforeEach(() => {
  resetElectron()
  delete process.env.ELECTRON_RENDERER_URL
})

afterEach(() => {
  delete process.env.ELECTRON_RENDERER_URL
})

function check(permission: string, requestingOrigin: string): boolean {
  if (!calls.permissionCheckHandler) throw new Error("no permission check handler registered")
  return calls.permissionCheckHandler(null, permission, requestingOrigin)
}

function request(
  permission: string,
  requestingUrl: string,
  isMainFrame = true,
): boolean {
  if (!calls.permissionRequestHandler) throw new Error("no permission request handler registered")
  let allowed: boolean | undefined
  calls.permissionRequestHandler(
    null,
    permission,
    (value: boolean) => {
      allowed = value
    },
    { requestingUrl, isMainFrame },
  )
  if (allowed === undefined) throw new Error("handler never called the callback")
  return allowed
}

describe("registerPermissions", () => {
  beforeEach(() => {
    registerPermissions()
  })

  it("registers both a check handler and a request handler", () => {
    // Chromium uses the check handler for synchronous queries and the request
    // handler for the prompt flow. Registering only one leaves a path open.
    expect(calls.permissionCheckHandler).toBeTypeOf("function")
    expect(calls.permissionRequestHandler).toBeTypeOf("function")
  })

  describe("permissions the UI actually needs", () => {
    // Each maps to a real feature: press-and-hold voice recording, and
    // share-my-location in a chat. Anything not on this list is denied.
    it("allows the microphone from the app's own origin", () => {
      expect(check("media", APP_ORIGIN)).toBe(true)
    })

    it("allows geolocation from the app's own origin", () => {
      expect(check("geolocation", APP_ORIGIN)).toBe(true)
    })

    it("allows a permission request from the packaged origin", () => {
      // The prompt path used to deny everything in a packaged build. The two
      // handlers disagreed: setPermissionCheckHandler compared strings
      // ("app://renderer" === "app://renderer") and allowed, while
      // setPermissionRequestHandler compared parsed origins -- and `app` is not
      // a WHATWG *special* scheme, so new URL("app://renderer/index.html").origin
      // is the literal string "null", which never equals "app://renderer".
      //
      // The practical effect was that the two features this allowlist exists for
      // -- press-and-hold voice recording (getUserMedia) and share-my-location --
      // could not work once the app was packaged. It stayed invisible in
      // `pnpm dev:desktop`, where ELECTRON_RENDERER_URL is an http:// URL and
      // http IS special, so its origin parses and the comparison succeeded.
      expect(request("media", `${APP_ORIGIN}/index.html`)).toBe(true)
      expect(request("geolocation", `${APP_ORIGIN}/index.html`)).toBe(true)
      // A path or query on the app's own origin is still the app.
      expect(request("media", `${APP_ORIGIN}/conversation/123?x=1`)).toBe(true)
    })

    it("keeps the two handlers in agreement", () => {
      // They answer the same question on two different Chromium paths, so they
      // must not disagree. The old mismatch was worse than a consistent refusal:
      // the check handler is what navigator.permissions.query() consults, so the
      // UI was told the microphone was available and then silently denied when
      // it asked, with nothing reporting an error.
      for (const permission of ["media", "geolocation"]) {
        expect(request(permission, `${APP_ORIGIN}/index.html`)).toBe(
          check(permission, APP_ORIGIN),
        )
      }
    })

    it("denies a file: request when the app is served over app://", () => {
      // appOrigin() is "app://renderer" in a packaged build, never "file://", so
      // the file: branch must not become a way in. The dev-server tests below
      // cover the opposite arrangement.
      expect(request("media", "file:///tmp/index.html")).toBe(false)
      expect(request("media", "file:///private/var/app/index.html")).toBe(false)
    })
  })

  describe("everything else is denied", () => {
    // The allowlist is explicit rather than a denylist, so a capability Chromium
    // adds in a future release is off until someone adds it on purpose.
    for (const permission of [
      "notifications",
      "clipboard-read",
      "clipboard-sanitized-write",
      "fullscreen",
      "openExternal",
      "pointerLock",
      "midi",
      "hid",
      "serial",
      "idle-detection",
      "display-capture",
      "background-sync",
    ]) {
      it(`denies ${permission}`, () => {
        expect(check(permission, APP_ORIGIN)).toBe(false)
        expect(request(permission, `${APP_ORIGIN}/index.html`)).toBe(false)
      })
    }

    it("denies an unknown permission name", () => {
      // Guards against a typo in an existing name silently disabling a feature:
      // if the allowlist and the caller's string ever disagree, the feature
      // breaks silently rather than erroring.
      expect(check("mdeia", APP_ORIGIN)).toBe(false)
    })
  })

  describe("a foreign origin is denied even for an allowed permission", () => {
    // The load-bearing case. A page in an iframe, a link preview, or anything
    // else that ends up in this window must not be able to reach the
    // allowlisted capabilities.
    for (const origin of [
      "https://evil.example",
      "https://app-renderer.evil.example",
      "http://app://renderer",
      "app://renderer.evil.example",
      "file://",
      "https://app-renderer",
      "null",
    ]) {
      it(`denies the microphone for ${origin}`, () => {
        expect(check("media", origin)).toBe(false)
        expect(request("media", `${origin}/index.html`)).toBe(false)
      })
    }
  })

  it("denies an allowed permission requested from a subframe", () => {
    // Even on the right origin: only the top-level document is the app. A
    // third-party iframe embedded in a conversation should not inherit the
    // host's microphone grant.
    expect(request("media", `${APP_ORIGIN}/index.html`, false)).toBe(false)
  })

  it("denies a request whose URL cannot be parsed", () => {
    // A malformed URL must fail closed rather than throwing inside the handler,
    // which Chromium would surface as an unhandled error in the permission flow.
    expect(request("media", "not a url at all")).toBe(false)
  })

  it("treats the origin as exact, not as a prefix", () => {
    // "app://renderer.evil.example" and "app://rendererX" both start with the
    // real origin as a string but are different origins. Comparing parsed
    // origins rather than prefixes is what stops that.
    expect(check("media", "app://rendererX")).toBe(false)
    expect(check("media", "app://renderer:1234")).toBe(false)
  })
})

describe("registerPermissions in a dev build", () => {
  // electron-vite dev serves the renderer from a Vite URL, so the gate has to
  // follow it or the dev build would have no microphone at all.

  afterEach(() => {
    delete process.env.ELECTRON_RENDERER_URL
  })

  it("uses the dev server origin when one is set", () => {
    process.env.ELECTRON_RENDERER_URL = "http://localhost:5173/index.html"
    registerPermissions()

    expect(check("media", "http://localhost:5173")).toBe(true)
    // And the packaged origin is no longer the trusted one.
    expect(check("media", APP_ORIGIN)).toBe(false)
  })

  it("keeps the path out of the trusted origin", () => {
    // The origin is what gets compared, so a dev URL with a path must not make
    // the whole host trusted under a different origin string.
    process.env.ELECTRON_RENDERER_URL = "http://localhost:5173/conversation/123"
    registerPermissions()

    expect(check("media", "http://localhost:5173")).toBe(true)
    expect(check("media", "http://localhost:5173/conversation/123")).toBe(false)
  })

  it("allows a permission request in a dev build, where the origin parses", () => {
    // The counterpart to the finding above: with an http:// dev URL the same
    // comparison succeeds, which is precisely why the packaged-build failure
    // is easy to ship without noticing.
    process.env.ELECTRON_RENDERER_URL = "http://localhost:5173/index.html"
    registerPermissions()

    expect(request("media", "http://localhost:5173/index.html")).toBe(true)
    expect(request("geolocation", "http://localhost:5173/index.html")).toBe(true)
  })

  it("denies everything when the dev URL is unparseable", () => {
    // A typo in ELECTRON_RENDERER_URL should not fall back to trusting the
    // packaged origin, and should certainly not trust a garbage string.
    process.env.ELECTRON_RENDERER_URL = "::::not a url"
    registerPermissions()

    expect(check("media", "::::not a url")).toBe(false)
    expect(check("media", APP_ORIGIN)).toBe(false)
  })

  it("denies a foreign origin in a dev build too", () => {
    process.env.ELECTRON_RENDERER_URL = "http://localhost:5173"
    registerPermissions()

    expect(check("media", "https://evil.example")).toBe(false)
  })
})
