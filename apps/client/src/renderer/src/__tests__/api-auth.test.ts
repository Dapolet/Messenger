import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

/**
 * The auth surface of api.ts: what is persisted, what is sent, and what happens
 * when a token goes stale.
 *
 * The module captures the preload bridge and the stored refresh token once, at
 * import time, into module-level state. Every test therefore re-imports it, and
 * installs its stubs *before* the import, or it would be reading the previous
 * test's token.
 */

afterEach(() => vi.unstubAllGlobals())

const REFRESH_KEY = "bloom.refresh"
const DEVICE_KEY = "bloom.device_id"

type FetchCall = { url: string; init: RequestInit }

/** A localStorage stand-in with the throwing mode the module guards against. */
function stubStorage(opts: { existing?: Record<string, string>; throws?: boolean } = {}): Map<
  string,
  string
> {
  const store = new Map<string, string>(Object.entries(opts.existing ?? {}))
  const impl = {
    getItem: (k: string) => (opts.throws ? null : (store.get(k) ?? null)),
    setItem: (k: string, v: string) => {
      if (opts.throws) throw new Error("QuotaExceeded")
      store.set(k, v)
    },
    removeItem: (k: string) => {
      store.delete(k)
    },
  }
  vi.stubGlobal("localStorage", impl)
  return store
}

function stubNavigator(): void {
  Object.defineProperty(globalThis, "navigator", {
    value: { userAgent: "Vitest/1.0", platform: "test-platform" },
    configurable: true,
    writable: true,
  })
}

interface StubResponse {
  status?: number
  body?: unknown
  /** Sent verbatim when the body is not valid JSON, to exercise the fallback. */
  rawBody?: string
  reject?: Error
}

function jsonResponse({ status = 200, body, rawBody }: StubResponse): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => {
      if (rawBody !== undefined) throw new SyntaxError("Unexpected token")
      return body
    },
    text: async () => (rawBody !== undefined ? rawBody : body === undefined ? "" : JSON.stringify(body)),
  } as unknown as Response
}

/**
 * Stubs fetch with a queue of responses, one per call. The recorded calls are
 * kept so tests can assert on what was actually sent.
 */
function stubFetch(responses: StubResponse[]): FetchCall[] {
  const calls: FetchCall[] = []
  let i = 0
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit = {}) => {
      calls.push({ url, init })
      const next = responses[i++] ?? { status: 200, body: {} }
      if (next.reject) throw next.reject
      return jsonResponse(next)
    }),
  )
  return calls
}

function headerOf(call: FetchCall | undefined, name: string): string | undefined {
  const headers = call?.init.headers as Record<string, string> | undefined
  return headers?.[name]
}

function pathOf(call: FetchCall | undefined): string {
  return (call?.url ?? "").replace("http://localhost:8080", "")
}

/** Proto3 JSON for bloom.v1.User -- fromJson rejects a payload missing a field. */
const USER_JSON = {
  id: "me",
  username: "ada",
  display_name: "Ada",
  bio: "",
  is_self: true,
  avatar_file_id: "",
}

const AUTH_OK = {
  access_token: "access-1",
  refresh_token: "refresh-1",
  expires_in: 900,
  user: USER_JSON,
}

async function freshApi(): Promise<typeof import("../api")> {
  vi.resetModules()
  return import("../api")
}

describe("token storage", () => {
  beforeEach(() => {
    stubNavigator()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("never treats a legacy localStorage token as a session", async () => {
    // The refresh token lives in the server's HttpOnly cookie, not in JS-visible
    // storage. A token readable by injected script is exactly the exposure
    // cookie mode removes, so finding one here must not report a session.
    stubStorage({ existing: { [REFRESH_KEY]: "stored-refresh" } })
    const api = await freshApi()

    expect(api.hasRefreshToken()).toBe(false)
  })

  it("removes a legacy localStorage token at boot", async () => {
    // The one cleanup window that needs no server: clearing an HttpOnly cookie
    // requires a request, but a JS-visible copy can be dropped the moment we
    // know we are in cookie mode.
    const store = stubStorage({ existing: { [REFRESH_KEY]: "stored-refresh" } })
    await freshApi()

    expect(store.has(REFRESH_KEY)).toBe(false)
  })

  it("reports no refresh token when storage is empty", async () => {
    stubStorage()
    const api = await freshApi()

    expect(api.hasRefreshToken()).toBe(false)
  })

  it("survives storage that throws on read", async () => {
    // Private-mode Safari throws on access rather than returning null, and a
    // module-level throw here would take the whole app down on boot.
    stubStorage({ throws: true })
    const api = await freshApi()

    expect(api.hasRefreshToken()).toBe(false)
  })

  it("returns a null access token until one is issued", async () => {
    stubStorage()
    const api = await freshApi()

    expect(api.getAccessToken()).toBeNull()
  })

  it("clears the access token without needing to touch storage", async () => {
    stubStorage()
    const api = await freshApi()

    api.clearTokens()

    expect(api.getAccessToken()).toBeNull()
    expect(api.hasRefreshToken()).toBe(false)
  })

  it("clears tokens without throwing when storage refuses to write", async () => {
    stubStorage({ throws: true })
    const api = await freshApi()

    expect(() => api.clearTokens()).not.toThrow()
    expect(api.hasRefreshToken()).toBe(false)
  })

  it("does not persist the refresh token issued by verify-code", async () => {
    // The cookie the server set on this response is the storage; duplicating
    // the value into localStorage would recreate the XSS-exposed long-lived
    // credential this whole mode exists to remove.
    const store = stubStorage()
    const calls = stubFetch([{ body: AUTH_OK }])
    const api = await freshApi()

    await api.verifyCode("ada@example.com", "123456")

    expect(store.has(REFRESH_KEY)).toBe(false)
    expect(api.getAccessToken()).toBe("access-1")
    // The request that earned the token ran with the cookie round-trip on.
    expect(calls[0]?.init.credentials).toBe("include")
  })

  it("refreshes with device info and the cookie, not the token, in the body", async () => {
    stubStorage()

    const calls = stubFetch([{ status: 401 }, { body: AUTH_OK }, { body: USER_JSON }])
    const api = await freshApi()

    await api.me()

    expect(JSON.parse(calls[1]?.init.body as string)).toEqual({
      device: {
        name: "Bloom Web",
        platform: "test-platform",
        user_agent: "Vitest/1.0",
        id: expect.any(String),
      },
    })
    expect(calls[1]?.init.credentials).toBe("include")
  })

})

/**
 * The desktop build keeps the refresh token in the OS keychain through the
 * preload bridge, and only there. localStorage would leave the long-lived
 * credential readable by any XSS in the renderer.
 */
describe("token storage on desktop", () => {
  const bridge = {
    getRefreshToken: vi.fn<() => string | null>(),
    setRefreshToken: vi.fn(),
    clearRefreshToken: vi.fn(),
  }

  beforeEach(() => {
    stubNavigator()
    vi.stubGlobal("bloom", bridge)
    // Reset rather than only re-stubbing the global: a test that makes
    // getRefreshToken throw would otherwise leak that implementation into every
    // later test in this block, so tests that never set a return value would
    // silently read as "no stored session" instead of exercising a token.
    bridge.getRefreshToken.mockReset()
    bridge.setRefreshToken.mockReset()
    bridge.clearRefreshToken.mockReset()
    bridge.getRefreshToken.mockReturnValue(null)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("reads the refresh token from the bridge, not localStorage", async () => {
    bridge.getRefreshToken.mockReturnValue("keychain-refresh")
    const store = stubStorage()
    const api = await freshApi()

    expect(api.hasRefreshToken()).toBe(true)
    expect(store.has(REFRESH_KEY)).toBe(false)
  })

  it("writes the refresh token to the bridge and never to localStorage", async () => {
    const store = stubStorage()
    bridge.getRefreshToken.mockReturnValue(null)
    stubFetch([{ body: AUTH_OK }])
    const api = await freshApi()

    await api.verifyCode("ada@example.com", "123456")

    expect(bridge.setRefreshToken).toHaveBeenCalledWith("refresh-1")
    expect(store.has(REFRESH_KEY)).toBe(false)
  })

  it("clears through the bridge on sign-out", async () => {
    bridge.getRefreshToken.mockReturnValue("keychain-refresh")
    const api = await freshApi()

    api.clearTokens()

    expect(bridge.clearRefreshToken).toHaveBeenCalled()
  })

  it("treats a keychain read that throws as no stored session", async () => {
    // The localStorage read was wrapped in try/catch precisely because a browser
    // can refuse it; the bridge read was not. refreshToken is initialised at
    // module scope, so a throw there happens during `import("../api")` and the
    // renderer fails to load at all rather than falling back to "no session".
    // The asymmetric guarding left the safer-looking desktop path as the one
    // without the guard.
    bridge.getRefreshToken.mockImplementation(() => {
      throw new Error("keychain unavailable")
    })

    const api = await freshApi()

    expect(api.hasRefreshToken()).toBe(false)
    // And the module is usable: this is a sign-in screen, not a blank window.
    stubFetch([{ body: { ok: true } }])
    await expect(api.requestCode("a@example.com")).resolves.toEqual({ ok: true })
  })

  it("refreshes and replays the original request once", async () => {
    // Set up the stored token this case needs: without one the first 401 is
    // terminal and the refresh path below is never reached, so the test would
    // pass (or fail) for a reason unrelated to what it is about.
    bridge.getRefreshToken.mockReturnValue("refresh-0")

    const calls = stubFetch([
      { status: 401, body: { error: "expired" } },
      { body: AUTH_OK },
      { body: { id: "me" } },
    ])
    const api = await freshApi()

    await expect(api.me()).resolves.toMatchObject({ id: "me" })

    expect(pathOf(calls[1])).toBe("/v1/auth/refresh")
    expect(pathOf(calls[2])).toBe("/v1/me")
    // The replay must carry the *new* access token, not the stale one that 401'd.
    expect(headerOf(calls[2], "Authorization")).toBe("Bearer access-1")
  })

  it("does not refresh when there is no refresh token to use", async () => {
    // A 401 with nothing to refresh with is a genuine auth failure; retrying
    // would just repeat the 401.
    const store = stubStorage()
    const calls = stubFetch([{ status: 401, body: { error: "nope" } }])
    const api = await freshApi()
    expect(store.has(REFRESH_KEY)).toBe(false)

    await expect(api.me()).rejects.toThrow(ApiError401(api))

    expect(calls).toHaveLength(1)
  })

  it("rejects with 'unauthorized' when the refresh itself fails", async () => {
    // Set up the stored token this case needs: without one the first 401 is
    // terminal and the refresh path below is never reached, so the test would
    // pass (or fail) for a reason unrelated to what it is about.
    bridge.getRefreshToken.mockReturnValue("refresh-0")

    const calls = stubFetch([{ status: 401 }, { status: 401, body: { error: "revoked" } }])
    const api = await freshApi()

    await expect(api.me()).rejects.toMatchObject({
      name: "ApiError",
      status: 401,
      message: "unauthorized",
    })
    // The original request is not replayed against a token that was not renewed.
    expect(calls).toHaveLength(2)
  })

  it("rejects with 'unauthorized' when the refresh call is unreachable", async () => {
    // Set up the stored token this case needs: without one the first 401 is
    // terminal and the refresh path below is never reached, so the test would
    // pass (or fail) for a reason unrelated to what it is about.
    bridge.getRefreshToken.mockReturnValue("refresh-0")

    stubFetch([{ status: 401 }, { reject: new Error("offline") }])
    const api = await freshApi()

    await expect(api.me()).rejects.toMatchObject({ status: 401, message: "unauthorized" })
  })

  it("retries at most once, so a persistently rejected token cannot loop", async () => {
    // Set up the stored token this case needs: without one the first 401 is
    // terminal and the refresh path below is never reached, so the test would
    // pass (or fail) for a reason unrelated to what it is about.
    bridge.getRefreshToken.mockReturnValue("refresh-0")

    // Guards the `retried` flag. Without it, a server that answers every request
    // with 401 would drive an unbounded refresh/replay loop.
    const calls = stubFetch([
      { status: 401 },
      { body: AUTH_OK },
      { status: 401 },
      { status: 401 },
    ])
    const api = await freshApi()

    await expect(api.me()).rejects.toMatchObject({ status: 401 })

    // me, refresh, me. The replay gets a 401 and is *not* retried again, so the
    // second refresh never happens.
    expect(calls).toHaveLength(3)
    expect(pathOf(calls[2])).toBe("/v1/me")
  })

  it("does not attempt a refresh for an unauthenticated request", async () => {
    const calls = stubFetch([{ status: 401 }])
    const api = await freshApi()

    await expect(api.requestCode("ada@example.com")).rejects.toMatchObject({ status: 401 })

    // requestCode is pre-session, so a 401 is a real answer, not a stale token.
    expect(calls).toHaveLength(1)
  })

  it("exposes the failure as an ApiError carrying the status", async () => {
    stubFetch([{ status: 403, body: { error: "not a member" } }])
    const api = await freshApi()

    const err = await api.me().catch((e: unknown) => e)

    expect(err).toBeInstanceOf(api.ApiError)
    expect(err).toBeInstanceOf(Error)
    expect((err as InstanceType<typeof api.ApiError>).status).toBe(403)
    expect((err as Error).message).toBe("not a member")
    expect((err as Error).name).toBe("ApiError")
  })
})

/** The message `request` throws for a 401 that survived its one retry. */
function ApiError401(api: typeof import("../api")): typeof api.ApiError {
  return api.ApiError
}

describe("error responses", () => {
  beforeEach(() => {
    stubNavigator()
    stubStorage()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("falls back to 'HTTP <status>' when the error body is not JSON", async () => {
    // A proxy or gateway in front of the API will not return our JSON shape, and
    // the raw body must not end up in the message.
    stubFetch([{ status: 502, rawBody: "<html>Bad Gateway</html>" }])
    const api = await freshApi()

    await expect(api.me()).rejects.toMatchObject({
      status: 502,
      message: "HTTP 502",
    })
  })

  it("falls back to 'HTTP <status>' when the body is JSON but has no error field", async () => {
    stubFetch([{ status: 500, body: { detail: "internal" } }])
    const api = await freshApi()

    await expect(api.me()).rejects.toMatchObject({ message: "HTTP 500" })
  })

  it("returns undefined for 204 so void endpoints need no special case", async () => {
    stubFetch([{ status: 204 }])
    const api = await freshApi()

    expect(await api.deleteChat("chat-a")).toBeUndefined()
  })

  it("returns undefined for 205", async () => {
    stubFetch([{ status: 205 }])
    const api = await freshApi()

    expect(await api.setChatMute("chat-a")).toBeUndefined()
  })

  it("returns undefined for an empty 200 body on a void endpoint", async () => {
    stubFetch([{ status: 200, rawBody: "" }])
    const api = await freshApi()

    // request() maps an empty body to undefined, and void endpoints do not look
    // at it, so this is the ordinary "nothing to say" response.
    expect(await api.setChatMute("chat-a")).toBeUndefined()
  })

  it("returns undefined from setMessagePin on a 204 rather than throwing", async () => {
    // request() maps an empty body to undefined and a 204 is the conventional
    // reply to a successful pin, so the function used to read res.message off
    // that undefined and throw a TypeError out of the caller -- instead of
    // returning the documented Promise<Message | undefined>.
    stubFetch([{ status: 204 }])
    const api = await freshApi()

    await expect(api.setMessagePin("chat-a", "m1", true)).resolves.toBeUndefined()
  })

  it("returns undefined from setMessagePin when the server omits the message", async () => {
    stubFetch([{ body: { message: null } }])
    const api = await freshApi()

    // The `null` case is handled; only the absent-body case above is not.
    expect(await api.setMessagePin("chat-a", "m1", false)).toBeUndefined()
  })

  it("sets a JSON content type only when there is a body", async () => {
    const calls = stubFetch([{ body: {} }, { body: [] }])
    const api = await freshApi()

    await api.requestCode("ada@example.com")
    await api.listContacts()

    expect(headerOf(calls[0], "Content-Type")).toBe("application/json")
    // A GET with no payload must not claim a content type it is not sending.
    expect(headerOf(calls[1], "Content-Type")).toBeUndefined()
  })

  it("sends no Authorization header for an unauthenticated call", async () => {
    const calls = stubFetch([{ body: {} }])
    const api = await freshApi()

    await api.requestCode("ada@example.com")

    expect(headerOf(calls[0], "Authorization")).toBeUndefined()
  })

  it("attaches a timeout signal so a hung request cannot hang the UI", async () => {
    const calls = stubFetch([{ body: USER_JSON }])
    const api = await freshApi()

    await api.me()

    expect(calls[0]?.init.signal).toBeInstanceOf(AbortSignal)
  })
})

describe("restoreSession", () => {
  beforeEach(() => {
    stubNavigator()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("probes the refresh once on boot even when no local token exists", async () => {
    // Web mode cannot see the cookie, so a signed-out boot costs one 401. That
    // is the price of not keeping the credential where injected script could
    // read it.
    stubStorage()
    const calls = stubFetch([{ status: 401, body: { error: "no cookie" } }])
    const api = await freshApi()

    expect(await api.restoreSession()).toBeNull()
    expect(calls).toHaveLength(1)
    expect(pathOf(calls[0])).toBe("/v1/auth/refresh")
  })

  it("refreshes, then loads the current user", async () => {
    stubStorage()
    const calls = stubFetch([{ body: AUTH_OK }, { body: USER_JSON }])
    const api = await freshApi()

    const user = await api.restoreSession()

    expect(user).toMatchObject({ id: "me", username: "ada" })
    expect(pathOf(calls[0])).toBe("/v1/auth/refresh")
    expect(pathOf(calls[1])).toBe("/v1/me")
  })

  it("returns null when the refresh is rejected", async () => {
    // A revoked or expired cookie would otherwise be retried on every boot,
    // leaving the app stuck in a failing restore loop instead of the sign-in
    // screen. There is no local token to clear: the server drops the cookie.
    stubStorage()
    stubFetch([{ status: 401, body: { error: "revoked" } }])
    const api = await freshApi()

    expect(await api.restoreSession()).toBeNull()
    expect(api.hasRefreshToken()).toBe(false)
  })

  it("clears local state when the follow-up /v1/me call fails", async () => {
    // A refresh that succeeds then a failing /v1/me -- a deleted or suspended
    // account, a proxy blip -- is still reported as "signed out" rather than an
    // exception, so the boot path lands on the sign-in screen next time.
    stubStorage()
    stubFetch([{ body: AUTH_OK }, { status: 403, body: { error: "banned" } }])
    const api = await freshApi()

    await expect(api.restoreSession()).resolves.toBeNull()
  })

  it("still restores normally when /v1/me succeeds", async () => {
    // The guard must not swallow a healthy session. The web build keeps no
    // JS-visible token afterwards -- the server's cookie is the state.
    stubStorage()
    stubFetch([{ body: AUTH_OK }, { body: USER_JSON }])
    const api = await freshApi()

    await expect(api.restoreSession()).resolves.toMatchObject({ id: "me" })
    expect(api.getAccessToken()).toBe("access-1")
    expect(api.hasRefreshToken()).toBe(false)
  })
})

/**
 * Sign-out must feel instant and must work with no network, so this is a
 * fire-and-forget: the access token is captured synchronously and the fetch is
 * never awaited.
 */
describe("logoutSession", () => {
  beforeEach(() => {
    stubNavigator()
    stubStorage()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("returns immediately without calling the server when there is no session", async () => {
    const calls = stubFetch([])
    const api = await freshApi()

    expect(api.logoutSession()).toBeUndefined()
    expect(calls).toHaveLength(0)
  })

  it("posts the captured access token without awaiting the response", async () => {
    const calls = stubFetch([{ body: AUTH_OK }])
    const api = await freshApi()
    await api.verifyCode("ada@example.com", "123456")
    calls.length = 0

    // Synchronous return is the contract: a slow logout must not block the UI.
    expect(api.logoutSession()).toBeUndefined()
    expect(pathOf(calls[0])).toBe("/v1/auth/logout")
    expect(headerOf(calls[0], "Authorization")).toBe("Bearer access-1")
    // The Set-Cookie that clears bloom_refresh on this response must be honored.
    expect(calls[0]?.init.credentials).toBe("include")
  })

  it("uses the token it captured, not one cleared before the response lands", async () => {
    const calls = stubFetch([{ body: AUTH_OK }])
    const api = await freshApi()
    await api.verifyCode("ada@example.com", "123456")
    calls.length = 0

    api.logoutSession()
    api.clearTokens()

    // The request was already built; clearing state afterwards must not rewrite
    // the header, or the server would see an unauthenticated logout and leave the
    // session row alive on the device list.
    expect(headerOf(calls[0], "Authorization")).toBe("Bearer access-1")
  })

  it("swallows a network failure instead of rejecting", async () => {
    stubFetch([{ body: AUTH_OK }, { reject: new Error("offline") }])
    const api = await freshApi()
    await api.verifyCode("ada@example.com", "123456")

    expect(() => api.logoutSession()).not.toThrow()
  })

  it("refreshes and retries once when the access token has expired", async () => {
    // A long-lived session can hold an access token that expired while the app
    // was closed, and the logout endpoint authenticates on it. Sending that
    // anyway is a 401, the session row survives, and the device stays in the
    // user's device list looking live. The 401 is therefore retried once behind
    // a refresh, which is the only way to actually revoke it.
    // stubFetch's own call log holds {url, init} records; the vi.fn mock holds
    // raw [url, init] tuples, which pathOf/headerOf cannot read.
    const calls = stubFetch([
      { body: AUTH_OK },
      { status: 401 },
      { body: AUTH_OK },
      { status: 204 },
    ])
    const api = await freshApi()
    await api.verifyCode("ada@example.com", "123456")

    const before = calls.length
    api.logoutSession()
    // Two sequential awaits inside the fire-and-forget IIFE.
    await new Promise((r) => setTimeout(r, 10))

    const made = calls.slice(before)
    expect(made).toHaveLength(3)
    expect(pathOf(made[0])).toBe("/v1/auth/logout")
    expect(pathOf(made[1])).toBe("/v1/auth/refresh")
    expect(pathOf(made[2])).toBe("/v1/auth/logout")
    // The retry must carry the renewed access token, or it 401s again.
    expect(headerOf(made[2], "Authorization")).toBe("Bearer access-1")
  })

  it("does not refresh when the logout itself succeeded", async () => {
    // A 204 needs no second attempt; refreshing here would burn the refresh
    // token rotation for nothing.
    stubFetch([{ body: AUTH_OK }, { status: 204 }])
    const api = await freshApi()
    await api.verifyCode("ada@example.com", "123456")

    const calls = vi.mocked(globalThis.fetch).mock.calls
    const before = calls.length
    api.logoutSession()
    await new Promise((r) => setTimeout(r, 10))

    expect(calls.length).toBe(before + 1)
  })

  it("does not retry when there is no refresh token left to use", async () => {
    // Sign-out clears the tokens, so a 401 here is terminal: there is nothing to
    // refresh with and the call is best-effort either way.
    stubFetch([{ body: AUTH_OK }, { status: 401 }])
    const api = await freshApi()
    await api.verifyCode("ada@example.com", "123456")
    api.clearTokens()

    const calls = vi.mocked(globalThis.fetch).mock.calls
    api.logoutSession()
    await new Promise((r) => setTimeout(r, 10))

    // Only the verify-code call was made at all: no token, no request.
    expect(calls).toHaveLength(1)
  })

  it("does not retry when the network is unavailable", async () => {
    // A failed fetch is not a 401; there is no signal that a refresh would help,
    // and the point of the call is that sign-out works offline.
    stubFetch([{ body: AUTH_OK }, { reject: new Error("offline") }])
    const api = await freshApi()
    await api.verifyCode("ada@example.com", "123456")

    const calls = vi.mocked(globalThis.fetch).mock.calls
    const before = calls.length
    api.logoutSession()
    await new Promise((r) => setTimeout(r, 10))

    expect(calls.length).toBe(before + 1)
  })
})

/**
 * The device row on the account's device list is keyed by a stable installation
 * id, so repeated logins reuse the row instead of stacking duplicates.
 */
describe("device identity", () => {
  beforeEach(() => {
    stubNavigator()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("generates an id once and reuses it", async () => {
    const store = stubStorage()
    const calls = stubFetch([{ body: AUTH_OK }, { body: AUTH_OK }])
    const api = await freshApi()

    await api.verifyCode("ada@example.com", "111111")
    await api.verifyCode("ada@example.com", "222222")

    const first = JSON.parse(calls[0]?.init.body as string).device.id
    const second = JSON.parse(calls[1]?.init.body as string).device.id
    expect(first).toBe(second)
    expect(first).not.toBe("")
    expect(store.get(DEVICE_KEY)).toBe(first)
  })

  it("sends an empty id when storage is unavailable", async () => {
    // Better an anonymous device row than a failed login: the session is still
    // usable, it just stacks a duplicate row.
    stubStorage({ throws: true })
    const calls = stubFetch([{ body: AUTH_OK }])
    const api = await freshApi()

    await api.verifyCode("ada@example.com", "123456")

    expect(JSON.parse(calls[0]?.init.body as string).device.id).toBe("")
  })

  it("labels the device by build", async () => {
    stubStorage()
    const calls = stubFetch([{ body: AUTH_OK }])
    const api = await freshApi()

    await api.verifyCode("ada@example.com", "123456")
    expect(JSON.parse(calls[0]?.init.body as string).device.name).toBe("Bloom Web")

    vi.stubGlobal("bloom", {
      getRefreshToken: () => null,
      setRefreshToken: () => undefined,
      clearRefreshToken: () => undefined,
    })
    const desktopCalls = stubFetch([{ body: AUTH_OK }])
    const desktopApi = await freshApi()

    await desktopApi.verifyCode("ada@example.com", "123456")
    expect(JSON.parse(desktopCalls[0]?.init.body as string).device.name).toBe(
      "Bloom Desktop",
    )
  })
})

describe("refreshTokens", () => {
  beforeEach(() => {
    stubNavigator()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("returns false when the cookie refresh is rejected", async () => {
    // Web mode has no local token to short-circuit on, so a signed-out call
    // costs one 401 round-trip to learn "no cookie".
    stubStorage()
    const calls = stubFetch([{ status: 401, body: { error: "no cookie" } }])
    const api = await freshApi()

    expect(await api.refreshTokens()).toBe(false)
    expect(calls).toHaveLength(1)
  })

  it("returns true and rotates the access token", async () => {
    stubStorage()
    stubFetch([{ body: AUTH_OK }])
    const api = await freshApi()

    expect(await api.refreshTokens()).toBe(true)
    expect(api.getAccessToken()).toBe("access-1")
  })

  it("returns false when the server rejects the token", async () => {
    stubStorage()
    stubFetch([{ status: 401, body: { error: "revoked" } }])
    const api = await freshApi()

    expect(await api.refreshTokens()).toBe(false)
  })

  it("returns false on a network failure", async () => {
    stubStorage()
    stubFetch([{ reject: new Error("offline") }])
    const api = await freshApi()

    expect(await api.refreshTokens()).toBe(false)
  })
})

it("preserves a desktop refresh token when restoration fails temporarily", async () => {
  const clear = vi.fn()
  vi.stubGlobal("bloom", { getRefreshToken: () => "persisted-refresh", setRefreshToken: vi.fn(), clearRefreshToken: clear })
  stubFetch([{ reject: new TypeError("offline") }])
  const api = await freshApi()
  await expect(api.restoreSession()).rejects.toThrow("offline")
  expect(clear).not.toHaveBeenCalled()
  expect(api.hasRefreshToken()).toBe(true)
})

it("does not restore tokens from a refresh completed after logout", async () => {
  let resolve!: (res: Response) => void
  vi.stubGlobal("bloom", { getRefreshToken: () => "persisted-refresh", setRefreshToken: vi.fn(), clearRefreshToken: vi.fn() })
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((done) => { resolve = done })))
  const api = await freshApi()
  const pending = api.refreshTokens()
  api.clearTokens()
  resolve(jsonResponse({ body: AUTH_OK }))
  expect(await pending).toBe(false)
  expect(api.getAccessToken()).toBeNull()
  expect(api.hasRefreshToken()).toBe(false)
  vi.unstubAllGlobals()
})
