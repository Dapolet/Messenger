import { create, toJson } from "@bufbuild/protobuf"
import { MessageSchema, UserSchema } from "@bloom/shared"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

/**
 * The request-shaping half of api.ts: the URLs it builds, the bodies it sends and
 * the wire shapes it parses back.
 *
 * These are the places where a silent mismatch shows up as a UI bug rather than
 * an exception -- a cursor sent as a number, a default the server does not
 * share, a field parsed from the wrong name. The auth/token half lives in
 * api-auth.test.ts.
 */

const REFRESH_KEY = "bloom.refresh"

type FetchCall = { url: string; init: RequestInit }

/**
 * Built through the schema and serialised with toJson, rather than hand-written.
 * The wire shape is a nested oneof (content.text.body) with uint64 fields carried
 * as decimal strings, and a hand-written literal drifted from it immediately --
 * which is exactly the class of bug this file is meant to catch.
 */
function messageJSON(): Record<string, unknown> {
  return toJson(
    MessageSchema,
    create(MessageSchema, {
      id: "m1",
      conversationId: "chat-a",
      senderId: "peer-1",
      clientMessageId: "c1",
      seq: 7n,
      kind: 1,
      content: { type: { case: "text", value: { text: "hello" } } },
      createdAt: BigInt(Date.UTC(2026, 0, 1)),
    }),
  ) as unknown as Record<string, unknown>
}

const USER_JSON = toJson(
  UserSchema,
  create(UserSchema, {
    id: "peer-1",
    username: "ada",
    displayName: "Ada",
    isSelf: false,
  }),
) as unknown as Record<string, unknown>

/** The snake_case shape /v1/chats returns, as parseChatDTO expects it. */
const CHAT_RAW = {
  id: "chat-a",
  kind: "direct",
  title: null,
  peer: USER_JSON,
  last_seq: "12",
  last_message: messageJSON(),
  last_message_at: "2026-01-01T00:00:00.000Z",
  unread_count: "3",
  delivered_seq: "11",
  read_seq: "10",
  is_pinned: true,
  is_archived: false,
  muted_until: null,
  draft: null,
}

function stubStorage(existing: Record<string, string> = {}): Map<string, string> {
  const store = new Map(Object.entries(existing))
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  })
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
  rawBody?: string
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
        json: async () => {
          if (next.rawBody !== undefined) throw new SyntaxError("not json")
          return next.body
        },
        text: async () =>
          next.rawBody !== undefined
            ? next.rawBody
            : next.body === undefined
              ? ""
              : JSON.stringify(next.body),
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
  user: USER_JSON,
}

/**
 * Signs in so the module holds an access token, then hands back the recorder with
 * the login exchange trimmed off, so each test asserts only on its own requests.
 */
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

describe("chat read cursors", () => {
  it("sends the difference cursor as a decimal string, not a JS number", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [], watermark: "12" } }])

    // A bigint cannot be JSON-encoded, and a number would lose precision above 2^53
    // -- which a per-chat seq reaches in normal use. The server parses a decimal.
    await api.chatDifference("chat-a", 9007199254740993n)

    // 2^53+1 as a JS number would come back as ...992. The exact match is the
    // assertion: a lossy encoding would end in 992.
    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/difference?after_seq=9007199254740993&limit=1000")
    expect(urlOf(calls[0])).toContain("9007199254740993")
  })

  it("asks for a large page on difference, since a sync is not paginated by hand", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [], watermark: "0" } }])

    await api.chatDifference("chat-a", 0n)

    expect(urlOf(calls[0])).toContain("limit=1000")
  })

  it("defaults the messages cursor to the max seq for an initial open", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [], watermark: "0" } }])

    // Max uint64 = "newest", so the first page is the latest page.
    await api.chatMessages("chat-a")

    expect(urlOf(calls[0])).toContain("before_seq=18446744073709551615")
    expect(urlOf(calls[0])).toContain("limit=50")
  })

  it("carries an explicit cursor and page size for a scroll back", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [], watermark: "0" } }])

    await api.chatMessages("chat-a", 500n, 20)

    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/messages?before_seq=500&limit=20")
  })

  it("decodes each returned message", async () => {
    const { api } = await signedIn([{ body: { messages: [messageJSON()], watermark: "7" } }])

    const page = await api.chatDifference("chat-a", 0n)

    expect(page.messages).toHaveLength(1)
    expect(page.messages[0]?.id).toBe("m1")
    expect(page.watermark).toBe(7n)
  })

  it("reads the watermark from a JSON number as well as a string", async () => {
    const { api } = await signedIn([{ body: { messages: [], watermark: 7 } }])

    // Go marshals int64 as a JSON number; a smaller server or a proxy may quote it.
    expect((await api.chatDifference("chat-a", 0n)).watermark).toBe(7n)
  })

  it("defaults a missing watermark to zero", async () => {
    const { api } = await signedIn([{ body: { messages: [] } }])

    expect((await api.chatDifference("chat-a", 0n)).watermark).toBe(0n)
  })

  it("carries the peer read and delivered cursors, which drive the tick marks", async () => {
    const { api } = await signedIn([
      { body: { messages: [], watermark: "7", peer_delivered_seq: "6", peer_read_seq: "5" } },
    ])

    const page = await api.chatDifference("chat-a", 0n)

    expect(page.peerDeliveredSeq).toBe(6n)
    expect(page.peerReadSeq).toBe(5n)
  })

  it("defaults the peer cursors to zero when the page omits them", async () => {
    // A difference page hydrates into an already-open conversation, so the server
    // omits these; the UI must not read undefined as "unknown".
    const { api } = await signedIn([{ body: { messages: [], watermark: "7" } }])

    const page = await api.chatDifference("chat-a", 0n)

    expect(page.peerDeliveredSeq).toBe(0n)
    expect(page.peerReadSeq).toBe(0n)
  })
})

describe("globalSearch", () => {
  it("queries the global endpoint and returns decoded messages", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [messageJSON()] } }])

    const hits = await api.globalSearch("harbour cam")

    expect(urlOf(calls[0])).toContain("/v1/search/messages?q=harbour+cam")
    expect(hits).toHaveLength(1)
    expect(hits[0]?.conversationId).toBe("chat-a")
  })

  it("percent-encodes a query carrying punctuation", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [] } }])

    // Filenames are the main reason this search exists, and they are full of
    // dots, dashes and underscores.
    await api.globalSearch("harbour-cam.webm")

    expect(urlOf(calls[0])).toContain("q=harbour-cam.webm")
  })

  it("omits the kind filter by default so every row kind is searched", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [] } }])

    await api.globalSearch("report")

    expect(urlOf(calls[0])).not.toContain("kind=")
  })

  it("narrows to a kind when one is given, so the server validates it", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [] } }])

    await api.globalSearch("report", "video")

    expect(urlOf(calls[0])).toContain("kind=video")
  })

  it("sends the opaque created_at + id cursor for backwards pagination", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [] } }])

    // Global hits are ordered by (created_at, id), not by the per-chat seq that
    // chatSearch pages on, so the cursor is a different shape entirely.
    await api.globalSearch("report", "", 1700000000000n, "m-9")

    const url = urlOf(calls[0])
    expect(url).toContain("before_ts=1700000000000")
    expect(url).toContain("before_id=m-9")
  })

  it("sends no cursor on the first page", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [] } }])

    await api.globalSearch("report")

    const url = urlOf(calls[0])
    expect(url).not.toContain("before_ts")
    expect(url).not.toContain("before_id")
  })
})

describe("chatSearch", () => {
  it("percent-encodes the query so punctuation cannot break the URL", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [], watermark: "0" } }])

    // An unencoded "&" or "#" would truncate the query or turn the rest into a
    // fragment, silently searching for the wrong text.
    await api.chatSearch("chat-a", "a & b #c?d=e")

    expect(urlOf(calls[0])).toContain("q=a%20%26%20b%20%23c%3Fd%3De")
  })

  it("encodes a non-ASCII query as UTF-8", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [], watermark: "0" } }])

    await api.chatSearch("chat-a", "café")

    expect(urlOf(calls[0])).toContain("q=caf%C3%A9")
  })

  it("reports zero peer cursors, so a search hit cannot overwrite the read marks", async () => {
    const { api } = await signedIn([{ body: { messages: [], watermark: "0" } }])

    // The search panel hydrates hits through the message list. If this returned a
    // real peer cursor it would mark the conversation read up to the newest hit.
    const page = await api.chatSearch("chat-a", "hello")

    expect(page.peerDeliveredSeq).toBe(0n)
    expect(page.peerReadSeq).toBe(0n)
  })

  it("keeps the search page's shape identical to a messages page", async () => {
    const { api } = await signedIn([{ body: { messages: [messageJSON()], watermark: "9" } }])

    const page = await api.chatSearch("chat-a", "hello")

    // SearchPage extends MessagesPage so the panel reuses one hydration path.
    expect(page).toHaveProperty("messages")
    expect(page).toHaveProperty("watermark")
    expect(page).toHaveProperty("peerDeliveredSeq")
    expect(page).toHaveProperty("peerReadSeq")
  })

  it("paginates backwards with the same before_seq the messages page uses", async () => {
    const { api, calls } = await signedIn([{ body: { messages: [], watermark: "0" } }])

    await api.chatSearch("chat-a", "hello", 400n, 25)

    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/search?q=hello&before_seq=400&limit=25")
  })
})

describe("chat mutations", () => {
  it("saves a draft as a PUT with the draft in the body", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.saveChatDraft("chat-a", "half a thought")

    expect(methodOf(calls[0])).toBe("PUT")
    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/draft")
    expect(bodyOf(calls[0])).toEqual({ draft: "half a thought" })
  })

  it("sends an empty draft to clear it, rather than omitting the field", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    // Omitting `draft` would be a no-op server-side and the draft would come back
    // on the next chat-list load.
    await api.saveChatDraft("chat-a", "")

    expect(bodyOf(calls[0])).toEqual({ draft: "" })
  })

  it("encodes a chat id that needs escaping", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.saveChatDraft("chat/../admin", "x")

    // Without encodeURIComponent the path would traverse to a different endpoint.
    expect(urlOf(calls[0])).toBe("/v1/chats/chat%2F..%2Fadmin/draft")
  })

  it("deletes a chat for everyone with DELETE on the chat itself", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.deleteChat("chat-a")

    expect(methodOf(calls[0])).toBe("DELETE")
    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a")
  })

  it("encodes a chat id on delete too", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.deleteChat("chat/../admin")

    expect(urlOf(calls[0])).toBe("/v1/chats/chat%2F..%2Fadmin")
  })

  it("sends a mute expiry as an ISO timestamp", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])
    const until = new Date("2026-03-01T12:00:00.000Z")

    await api.setChatMute("chat-a", until)

    expect(bodyOf(calls[0])).toEqual({ until: "2026-03-01T12:00:00.000Z" })
  })

  it("sends an explicit null to unmute, rather than omitting the field", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.setChatMute("chat-a")

    expect(bodyOf(calls[0])).toEqual({ until: null })
  })

  it("pins and unpins with the same endpoint and a boolean body", async () => {
    const { api, calls } = await signedIn([{ status: 204 }, { status: 204 }])

    await api.setChatPin("chat-a", true)
    await api.setChatPin("chat-a", false)

    expect(bodyOf(calls[0])).toEqual({ pinned: true })
    expect(bodyOf(calls[1])).toEqual({ pinned: false })
  })

  it("archives with its own endpoint, not the pin one", async () => {
    const { api, calls } = await signedIn([{ status: 204 }])

    await api.setChatArchive("chat-a", true)

    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/archive")
  })

  it("requests the pinned message for the chat", async () => {
    const { api, calls } = await signedIn([{ body: { message: messageJSON() } }])

    const pinned = await api.pinnedMessage("chat-a")

    expect(urlOf(calls[0])).toBe("/v1/chats/chat-a/pinned")
    expect(pinned?.id).toBe("m1")
  })

  it("returns undefined when a chat has no pinned message", async () => {
    const { api } = await signedIn([{ body: {} }])

    expect(await api.pinnedMessage("chat-a")).toBeUndefined()
  })
})

describe("parseChatDTO", () => {
  it("turns the snake_case wire shape into the camelCase DTO the UI uses", async () => {
    const { api } = await signedIn([{ body: [CHAT_RAW] }])

    const chat = (await api.listChats())[0]

    expect(chat).toMatchObject({
      id: "chat-a",
      kind: "direct",
      lastSeq: 12n,
      unreadCount: 3n,
      deliveredSeq: 11n,
      readSeq: 10n,
      isPinned: true,
      isArchived: false,
    })
  })

  it("parses a timestamp into a Date, not a string", async () => {
    const { api } = await signedIn([{ body: [CHAT_RAW] }])

    const chat = (await api.listChats())[0]

    // A string here would compare unequal to another Date for the same instant
    // and break the mute/sort comparisons the chat list does.
    expect(chat?.lastMessageAt).toBeInstanceOf(Date)
    expect(chat?.mutedUntil).toBeUndefined()
  })

  it("leaves an absent mute undefined rather than making it the epoch", async () => {
    const { api } = await signedIn([{ body: [{ ...CHAT_RAW, muted_until: null }] }])

    // new Date(null) is 1970, and isMutedUntil would then be false but every
    // "is this chat muted?" check would go down the not-muted path by accident.
    expect((await api.listChats())[0]?.mutedUntil).toBeUndefined()
  })

  it("defaults every count to zero when the server omits it", async () => {
    const { api } = await signedIn([{ body: [{ id: "chat-a", kind: "direct" }] }])

    const chat = (await api.listChats())[0]

    expect(chat?.lastSeq).toBe(0n)
    expect(chat?.unreadCount).toBe(0n)
    expect(chat?.isPinned).toBe(false)
  })

  it("preserves a zero count rather than treating it as absent", async () => {
    const { api } = await signedIn([{ body: [{ ...CHAT_RAW, unread_count: "0" }] }])

    expect((await api.listChats())[0]?.unreadCount).toBe(0n)
  })

  it("accepts a null title, which is normal for a direct chat", async () => {
    const { api } = await signedIn([{ body: [{ ...CHAT_RAW, title: null }] }])

    expect((await api.listChats())[0]?.title).toBeUndefined()
  })

  it("decodes the peer for a direct chat", async () => {
    const { api } = await signedIn([{ body: [CHAT_RAW] }])

    const chat = (await api.listChats())[0]

    expect(chat?.peer?.username).toBe("ada")
  })
})

describe("createGroup", () => {
  it("defaults the kind to group and sends the rest of the fields", async () => {
    const { api, calls } = await signedIn([{ body: CHAT_RAW }])

    await api.createGroup({ title: "Team", memberIds: ["peer-1", "peer-2"] })

    expect(methodOf(calls[0])).toBe("POST")
    expect(urlOf(calls[0])).toBe("/v1/chats/group")
    expect(bodyOf(calls[0])).toEqual({
      title: "Team",
      kind: "group",
      description: "",
      member_ids: ["peer-1", "peer-2"],
    })
  })

  it("can create a channel instead of a group", async () => {
    const { api, calls } = await signedIn([{ body: CHAT_RAW }])

    await api.createGroup({ title: "News", kind: "channel" })

    expect((bodyOf(calls[0]) as { kind: string }).kind).toBe("channel")
  })

  it("sends an empty member list rather than omitting it", async () => {
    const { api, calls } = await signedIn([{ body: CHAT_RAW }])

    await api.createGroup({ title: "Team" })

    expect(bodyOf(calls[0])).toMatchObject({ member_ids: [], description: "" })
  })

  it("returns the created chat already parsed", async () => {
    const { api } = await signedIn([{ body: { ...CHAT_RAW, id: "chat-new", kind: "group" } }])

    const chat = await api.createGroup({ title: "Team" })

    expect(chat.id).toBe("chat-new")
    expect(chat.lastSeq).toBe(12n)
  })
})

describe("redeemInvite", () => {
  it("sends the token unparsed and maps the response to camelCase", async () => {
    const { api, calls } = await signedIn([
      { body: { chat_id: "chat-a", pending: true, already_member: false } },
    ])

    const result = await api.redeemInvite("abc.def")

    expect(bodyOf(calls[0])).toEqual({ token: "abc.def" })
    expect(result).toEqual({
      chatId: "chat-a",
      pending: true,
      alreadyMember: false,
      chat: undefined,
    })
  })

  it("includes the chat when the caller is already a member", async () => {
    const { api } = await signedIn([
      { body: { chat_id: "chat-a", already_member: true, chat: CHAT_RAW } },
    ])

    const result = await api.redeemInvite("abc.def")

    expect(result.alreadyMember).toBe(true)
    expect(result.chat?.id).toBe("chat-a")
    expect(result.chat?.lastSeq).toBe(12n)
  })

  it("defaults a missing chat id and flags to their empty values", async () => {
    const { api } = await signedIn([{ body: {} }])

    expect(await api.redeemInvite("abc.def")).toEqual({
      chatId: "",
      pending: false,
      alreadyMember: false,
      chat: undefined,
    })
  })

  it("is authed, because only a signed-in renderer can redeem anything", async () => {
    const { api, calls } = await signedIn([{ body: {} }])

    await api.redeemInvite("abc.def")

    expect((calls[0]?.init.headers as Record<string, string>)["Authorization"]).toBe(
      "Bearer access-1",
    )
  })
})

describe("profile", () => {
  it("sends only the fields the patch names", async () => {
    const { api, calls } = await signedIn([{ body: { ...USER_JSON, displayName: "Ada L" } }])

    await api.patchMe({ display_name: "Ada L" })

    // A partial patch must not blank the other profile fields server-side.
    expect(bodyOf(calls[0])).toEqual({ display_name: "Ada L" })
  })

  it("can clear the avatar by sending an explicit null", async () => {
    const { api, calls } = await signedIn([{ body: USER_JSON }])

    await api.patchMe({ avatar_file_id: null })

    expect(bodyOf(calls[0])).toEqual({ avatar_file_id: null })
  })

  it("nests the privacy object rather than flattening it", async () => {
    const { api, calls } = await signedIn([{ body: USER_JSON }])

    await api.patchMe({ privacy: { last_seen: "nobody" } })

    expect(bodyOf(calls[0])).toEqual({ privacy: { last_seen: "nobody" } })
  })

  it("omits an absent avatar field entirely", async () => {
    // undefined means "leave it alone"; null means "clear it". Conflating the two
    // would make every unrelated profile edit delete the user's avatar.
    const { api, calls } = await signedIn([{ body: USER_JSON }])

    await api.patchMe({ bio: "hi" })

    expect(Object.keys(bodyOf(calls[0]) as object)).toEqual(["bio"])
  })

  it("returns the user and privacy together", async () => {
    const { api } = await signedIn([
      { body: { ...USER_JSON, privacy: { last_seen: "contacts" } } },
    ])

    const me = await api.patchMe({ bio: "hi" })

    expect(me.user.username).toBe("ada")
    expect(me.privacy).toEqual({ last_seen: "contacts" })
  })

  it("defaults privacy to everyone when the server omits it", async () => {
    const { api } = await signedIn([{ body: USER_JSON }])

    // A profile written before the privacy table existed has no row; the Settings
    // control must show a sane value rather than undefined.
    expect((await api.patchMe({ bio: "hi" })).privacy).toEqual({ last_seen: "everyone" })
  })

  it("lists the account's sessions for the device list", async () => {
    const session = {
      id: "s1",
      device_name: "Bloom Web",
      platform: "Mac",
      user_agent: "UA",
      ip: "1.2.3.4",
      created_at: "2026-01-01T00:00:00Z",
      last_seen_at: "2026-01-02T00:00:00Z",
      is_current: true,
      is_revoked: false,
    }
    const { api, calls } = await signedIn([{ body: [session] }])

    const sessions = await api.listSessions()

    expect(urlOf(calls[0])).toBe("/v1/auth/sessions")
    expect(sessions).toEqual([session])
  })

  it("revokes a session by id, encoded", async () => {
    const { api, calls } = await signedIn([{ body: { ok: true } }])

    await api.revokeSession("s/1")

    expect(methodOf(calls[0])).toBe("POST")
    expect(urlOf(calls[0])).toBe("/v1/auth/sessions/s%2F1/revoke")
  })

  it("lists contacts by decoding each user", async () => {
    const { api, calls } = await signedIn([{ body: [USER_JSON, { ...USER_JSON, id: "peer-2" }] }])

    const contacts = await api.listContacts()

    expect(urlOf(calls[0])).toBe("/v1/users/contacts")
    expect(contacts.map((c) => c.id)).toEqual(["peer-1", "peer-2"])
  })

  it("returns an empty list for an account with no contacts", async () => {
    const { api } = await signedIn([{ body: [] }])

    expect(await api.listContacts()).toEqual([])
  })
})

describe("sha256Hex", () => {
  it("matches the known digest of the empty input", async () => {
    const api = await freshApi()

    // e3b0c442... is the canonical SHA-256 of zero bytes, so a mismatch here
    // means the digest is not actually SHA-256 (or the hex encoding is broken).
    expect(await api.sha256Hex(new Blob([]))).toBe(
      "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    )
  })

  it("matches the known digest of 'abc'", async () => {
    const api = await freshApi()

    expect(await api.sha256Hex(new Blob(["abc"]))).toBe(
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
    )
  })

  it("zero-pads each byte to two hex digits", async () => {
    const api = await freshApi()

    // A digest byte below 0x10 would produce a one-character slice and a 63-char
    // string if the padding were missing.
    const hex = await api.sha256Hex(new Blob(["abc"]))
    expect(hex).toHaveLength(64)
    expect(hex).toMatch(/^[0-9a-f]{64}$/)
  })

  it("handles a payload large enough to need more than one digest block", async () => {
    const api = await freshApi()

    expect(await api.sha256Hex(new Blob(["x".repeat(1000)]))).toMatch(/^[0-9a-f]{64}$/)
  })
})
