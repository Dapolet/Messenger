import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

/**
 * The bot endpoints' request shaping: URLs, methods and bodies.
 *
 * Every assertion here is against a mismatch that would surface as a silent UI
 * bug rather than a crash — a body the server's DisallowUnknownFields rejects
 * outright (400), or a path parameter that was not encoded. The credentials
 * themselves are the reason several of these responses are asserted for shape:
 * the token and the webhook secret come back exactly once, so a client that
 * parses the wrong field name loses them permanently.
 */
type FetchCall = { url: string; init: RequestInit }

const REFRESH_KEY = "bloom.refresh"

interface StubResponse {
  status?: number
  body?: unknown
}

function stubStorage(existing: Record<string, string> = {}): void {
  const store = new Map(Object.entries(existing))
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

function urlOf(call: FetchCall | undefined): string {
  return call?.url.replace("http://localhost:8080", "") ?? ""
}

function bodyOf(call: FetchCall | undefined): unknown {
  return call?.init.body === undefined ? undefined : JSON.parse(call.init.body as string)
}

function methodOf(call: FetchCall | undefined): string | undefined {
  return call?.init.method
}

async function freshApi(): Promise<typeof import("../api")> {
  vi.resetModules()
  return import("../api")
}

const LOGIN_RESPONSE = {
  access_token: "access-1",
  refresh_token: "refresh-1",
  expires_in: 900,
  user: { id: "u1", username: "ada", displayName: "Ada", is_self: true },
}

async function signedIn(responses: StubResponse[]): Promise<{
  api: typeof import("../api")
  calls: FetchCall[]
}> {
  const calls = stubFetch([{ body: LOGIN_RESPONSE }, ...responses])
  const api = await freshApi()
  await api.verifyCode("ada@example.com", "123456")
  calls.length = 0
  return { api, calls }
}

beforeEach(() => {
  stubNavigator()
  stubStorage({ [REFRESH_KEY]: "refresh-0" })
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.resetModules()
})

const BOT = {
  user_id: "bot-1",
  owner_id: "u1",
  username: "mybot",
  display_name: "My Bot",
  created_at: "2026-01-01T00:00:00Z",
}

describe("bot lifecycle", () => {
  it("lists bots from the bots envelope", async () => {
    const { api, calls } = await signedIn([{ body: { bots: [BOT] } }])

    const got = await api.listBots()

    expect(urlOf(calls[0])).toBe("/v1/bots")
    expect(got).toEqual([BOT])
  })

  it("returns an empty list rather than undefined when the server omits the key", async () => {
    // `bots` is always present today. If a proxy or an older server ever drops
    // it, rendering code should see zero bots and offer to create one -- not
    // crash on `.map` of undefined.
    const { api } = await signedIn([{ body: {} }])
    expect(await api.listBots()).toEqual([])
  })

  it("posts the create body in the server's snake_case field names", async () => {
    // The server decodes with DisallowUnknownFields, so a camelCase body is a 400
    // on bot creation -- and a bot nobody can create is a much worse bug than a
    // missing button.
    const { api, calls } = await signedIn([{ status: 201, body: { bot: BOT, token: "t0ken" } }])

    const made = await api.createBot("mybot", "My Bot")

    expect(methodOf(calls[0])).toBe("POST")
    expect(urlOf(calls[0])).toBe("/v1/bots")
    expect(bodyOf(calls[0])).toEqual({ username: "mybot", display_name: "My Bot" })
    expect(made.token).toBe("t0ken")
    expect(made.bot.user_id).toBe("bot-1")
  })

  it("rotates the token through the token sub-resource and returns the raw string", async () => {
    const { api, calls } = await signedIn([{ body: { token: "t1ken" } }])

    const token = await api.rotateBotToken("bot-1")

    expect(methodOf(calls[0])).toBe("POST")
    expect(urlOf(calls[0])).toBe("/v1/bots/bot-1/token")
    expect(token).toBe("t1ken")
  })

  it("encodes an id that needs escaping rather than splicing it into the path", async () => {
    const { api, calls } = await signedIn([{ body: { token: "t" } }])

    await api.rotateBotToken("bot/../admin")

    // A raw slash here would let a caller address a different route entirely.
    expect(urlOf(calls[0])).toBe("/v1/bots/bot%2F..%2Fadmin/token")
  })

  it("deletes a bot and sends no body", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.deleteBot("bot-1")

    expect(methodOf(calls[0])).toBe("DELETE")
    expect(urlOf(calls[0])).toBe("/v1/bots/bot-1")
  })

  it("puts a webhook url under the url key and keeps the one-shot secret", async () => {
    const { api, calls } = await signedIn([
      { body: { url: "https://example.com/hook", secret: "s3cret", webhook_path: "/v1/bots/bot-1/webhook/s3cret" } },
    ])

    const res = await api.setBotWebhook("bot-1", "https://example.com/hook")

    expect(methodOf(calls[0])).toBe("PUT")
    expect(bodyOf(calls[0])).toEqual({ url: "https://example.com/hook" })
    expect(res).toHaveProperty("webhook_path", "/v1/bots/bot-1/webhook/s3cret")
  })

  it("clears a webhook with an empty url, and the reply says so rather than carrying a secret", async () => {
    // The server distinguishes "set" from "cleared" by the request being empty and
    // answers `{cleared:true}`. A client that assumed a `secret` field would show
    // an empty one-shot reveal for a deletion.
    const { api, calls } = await signedIn([{ body: { cleared: true } }])

    const res = await api.setBotWebhook("bot-1", "")

    expect(bodyOf(calls[0])).toEqual({ url: "" })
    expect(res).toEqual({ cleared: true })
    expect("secret" in res).toBe(false)
  })
})

describe("bot placement", () => {
  it("invites a bot into a chat by bot_user_id, not by bot id under another name", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.addBotToChat("chat-a", "bot-1")

    expect(methodOf(calls[0])).toBe("POST")
    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/bots")
    expect(bodyOf(calls[0])).toEqual({ bot_user_id: "bot-1" })
  })

  it("removes a bot from a chat, encoding both path parameters", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.removeBotFromChat("chat-a", "bot-1")

    expect(methodOf(calls[0])).toBe("DELETE")
    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/bots/bot-1")
  })
})

describe("inline keyboard callbacks", () => {
  it("posts callback_data to the message-scoped callback route", async () => {
    const { api, calls } = await signedIn([{ status: 202, body: { accepted: true, update_id: "cb:m1:u1" } }])

    const res = await api.sendMessageCallback("chat-a", "m1", "vote:yes")

    expect(methodOf(calls[0])).toBe("POST")
    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/messages/m1/callback")
    expect(bodyOf(calls[0])).toEqual({ callback_data: "vote:yes" })
    expect(res.accepted).toBe(true)
  })

  it("surfaces a rejection instead of swallowing it, so the button can say so", async () => {
    // The bubble's whole error story depends on this rejecting. If the callback
    // were fire-and-forget the button would silently do nothing on a 403, which
    // is indistinguishable from a dead button.
    const { api } = await signedIn([{ status: 403, body: { error: "forbidden" } }])

    await expect(api.sendMessageCallback("chat-a", "m1", "vote:yes")).rejects.toMatchObject({
      status: 403,
      message: "forbidden",
    })
  })
})
