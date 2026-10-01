import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

type FetchCall = { url: string; init: RequestInit }

interface StubResponse {
  status?: number
  body?: unknown
}

function stubStorage(): void {
  const store = new Map<string, string>()
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  })
}

function stubNavigator(): void {
  Object.defineProperty(globalThis, "navigator", {
    value: { userAgent: "Vitest/1.0", platform: "test-platform" },
    configurable: true,
    writable: true,
  })
}

function stubFetch(responses: StubResponse[]): FetchCall[] {
  const calls: FetchCall[] = []
  let i = 0
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit = {}) => {
      calls.push({ url, init })
      const next = responses[i++] ?? { status: 200, body: {} }
      return {
        ok: (next.status ?? 200) < 300,
        status: next.status ?? 200,
        json: async () => next.body,
        text: async () => (next.body === undefined ? "" : JSON.stringify(next.body)),
      } as unknown as Response
    }),
  )
  return calls
}

async function signedIn(responses: StubResponse[]): Promise<{
  api: typeof import("../api")
  calls: FetchCall[]
}> {
  stubStorage()
  stubNavigator()
  const calls = stubFetch([
    {
      body: {
        access_token: "access-1",
        refresh_token: "refresh-1",
        expires_in: 900,
        user: { id: "u1", username: "ada", displayName: "Ada", is_self: true },
      },
    },
    ...responses,
  ])
  vi.resetModules()
  const api = await import("../api")
  await api.verifyCode("ada@example.com", "123456")
  calls.length = 0
  return { api, calls }
}

beforeEach(() => {
  vi.unstubAllGlobals()
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("searchGifs", () => {
  it("requests the search route with the term encoded", async () => {
    const { api, calls } = await signedIn([{ body: { results: [] } }])

    await api.searchGifs("cat & dog")

    // The provider's own name would do the same work; the point is that the term
    // cannot escape into the query string and change what is being asked for.
    expect(calls[0]!.url).toContain("/v1/gifs?q=cat%20%26%20dog")
    expect(calls[0]!.init.method).toBe("GET")
  })

  it("sends the bearer token", async () => {
    // The route sits in the authenticated group, so an unauthenticated request
    // is a 401 the caller would report as a provider outage.
    const { api, calls } = await signedIn([{ body: { results: [] } }])

    await api.searchGifs("cat")

    const headers = calls[0]!.init.headers as Record<string, string>
    expect(headers.Authorization).toBe("Bearer access-1")
  })

  it("maps the snake_case result shape", async () => {
    const { api } = await signedIn([
      {
        body: {
          results: [
            {
              id: "g1",
              preview_url: "https://preview.example/g1.gif",
              media_url: "https://media.example/g1.gif",
              width: 480,
              height: 270,
            },
          ],
        },
      },
    ])

    const [r] = await api.searchGifs("cat")

    expect(r).toEqual({
      id: "g1",
      preview_url: "https://preview.example/g1.gif",
      media_url: "https://media.example/g1.gif",
      width: 480,
      height: 270,
    })
  })

  it("returns an array even when the body carries no results key", async () => {
    // The panel iterates this directly; a bare undefined would throw inside a
    // render rather than show "no results".
    const { api } = await signedIn([{ body: {} }])

    await expect(api.searchGifs("cat")).resolves.toEqual([])
  })

  it("rejects with status 404 when no provider is configured", async () => {
    // This rejection is the tab-hiding signal, so it has to stay a 404 with the
    // status intact rather than being flattened into a generic Error.
    const { api } = await signedIn([{ status: 404, body: { error: "not found" } }])

    const err = await api.searchGifs("cat").catch((e) => e)

    expect(err).toBeInstanceOf(api.ApiError)
    expect(err.status).toBe(404)
  })
})
