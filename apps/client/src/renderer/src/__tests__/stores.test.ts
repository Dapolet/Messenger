import { create } from "@bufbuild/protobuf"
import {
  FileSchema,
  MediaKind,
  MessageContentSchema,
  MessageKind,
  MessageSchema,
  ReactionSchema,
  TextContentSchema,
  type Message as MessageShape,
  type User,
} from "@bloom/shared"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import * as api from "../api"
import * as cache from "../offline"
import {
  appearance,
  appearanceStore,
  chats,
  chatsStore,
  conn,
  connStore,
  conversation,
  messagesStore,
  presence,
  presenceStore,
  resolveTheme,
  session,
  typing,
  typingStore,
} from "../stores"

vi.mock("../api", () => ({
  restoreSession: vi.fn(),
  verifyCode: vi.fn(),
  clearTokens: vi.fn(),
  logoutSession: vi.fn(),
  deleteChat: vi.fn(),
  listChats: vi.fn(),
  searchUsers: vi.fn(),
  startDirect: vi.fn(),
  getOrCreateSaved: vi.fn(),
  setChatPin: vi.fn(),
  setChatArchive: vi.fn(),
  setChatMute: vi.fn(),
  chatMessages: vi.fn(),
  pinnedMessage: vi.fn(),
}))

vi.mock("../push", () => ({ unsubscribePushLocal: vi.fn().mockResolvedValue(undefined) }))

vi.mock("../offline", () => ({
  cacheUsers: vi.fn().mockResolvedValue(undefined),
  cacheChats: vi.fn().mockResolvedValue(undefined),
  getCachedChats: vi.fn().mockResolvedValue([]),
  getCachedDrafts: vi.fn().mockResolvedValue([]),
  setCachedDraft: vi.fn().mockResolvedValue(undefined),
  cacheMessages: vi.fn().mockResolvedValue(undefined),
  removeMessage: vi.fn().mockResolvedValue(undefined),
  getCachedRecent: vi.fn().mockResolvedValue({ rows: [], watermark: 0n }),
  getCachedBefore: vi.fn().mockResolvedValue({ rows: [], watermark: 0n }),
  enqueueOutbox: vi.fn().mockResolvedValue(undefined),
  removeOutbox: vi.fn().mockResolvedValue(undefined),
  setAccount: vi.fn(),
  clearCache: vi.fn().mockResolvedValue(undefined),
}))

const apiMocks = vi.mocked(api)
const cacheMocks = vi.mocked(cache)

function textMessage(id: string, seq: bigint, overrides: Partial<any> = {}): MessageShape {
  return create(MessageSchema, {
    id,
    conversationId: "c1",
    senderId: "self1",
    seq,
    clientMessageId: id,
    createdAt: seq * 1000n,
    kind: MessageKind.TEXT,
    content: { type: { case: "text", value: { text: `m${seq}` } } },
    ...overrides,
  })
}

function chatItem(overrides: Partial<any> = {}): any {
  return {
    id: "c1",
    kind: "direct",
    lastSeq: 1n,
    unreadCount: 0n,
    deliveredSeq: 0n,
    readSeq: 0n,
    isPinned: false,
    isArchived: false,
    ...overrides,
  }
}

function resetChats(): void {
  chatsStore.set({
    items: [],
    loaded: false,
    loading: false,
    search: [],
    searching: false,
    searchQuery: "",
  })
}

function resetMessages(): void {
  messagesStore.set({
    chatId: undefined,
    selfId: undefined,
    items: [],
    watermark: 0n,
    loading: false,
    loadingOlder: false,
    hasMore: true,
    peerDeliveredSeq: 0n,
    peerReadSeq: 0n,
    pinned: undefined,
    error: undefined,
  })
}

function resetPresence(): void {
  presenceStore.set({ map: {} })
  typingStore.set({ map: {} })
}

beforeEach(() => {
  resetChats()
  resetMessages()
  resetPresence()
  for (const fn of Object.values(apiMocks) as any[]) fn.mockReset()
  for (const fn of Object.values(cacheMocks) as any[]) fn.mockReset()
  cacheMocks.cacheChats.mockResolvedValue(undefined)
  cacheMocks.cacheUsers.mockResolvedValue(undefined)
  cacheMocks.cacheMessages.mockResolvedValue(undefined)
  cacheMocks.getCachedChats.mockResolvedValue([])
  cacheMocks.getCachedDrafts.mockResolvedValue([])
  cacheMocks.getCachedBefore.mockResolvedValue({ rows: [], watermark: 0n })
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe("chats store", () => {
  it("sorts upserts pinned-first and by activity time", () => {
    chats.upsert(chatItem({ id: "a", isPinned: false, lastSeq: 500n, lastMessageAt: new Date(1000) }))
    chats.upsert(chatItem({ id: "b", isPinned: true, lastSeq: 3n }))
    chats.upsert(chatItem({ id: "c", isPinned: false, lastSeq: 1n, lastMessageAt: new Date(2000) }))

    expect(chatsStore.get().items.map((i) => i.id)).toEqual(["b", "c", "a"])
  })

  it("sorts Saved Messages above every other chat, pinned or not", () => {
    chats.upsert(chatItem({ id: "pinned", isPinned: true, lastSeq: 9n }))
    chats.upsert(chatItem({ id: "recent", lastSeq: 99n }))
    chats.upsert(chatItem({ id: "saved", kind: "saved", isPinned: true, lastSeq: 0n }))

    expect(chatsStore.get().items.map((i) => i.id)).toEqual(["saved", "pinned", "recent"])
  })

  it("upsert replaces an existing chat in place and persists", () => {
    chats.upsert(chatItem({ id: "a", lastSeq: 1n }))
    chats.upsert(chatItem({ id: "a", lastSeq: 2n }))

    expect(chatsStore.get().items.filter((i) => i.id === "a")).toHaveLength(1)
    expect(chatsStore.get().items[0]!.lastSeq).toBe(2n)
    expect(cacheMocks.cacheChats).toHaveBeenCalled()
  })

  it("receiving a newer incoming message bumps unread when inactive", () => {
    chats.upsert(chatItem({ id: "a", lastSeq: 1n, unreadCount: 0n }))
    const msg = textMessage("m2", 2n)

    chats.onIncoming("a", msg, false)

    const item = chatsStore.get().items[0]!
    expect(item.lastSeq).toBe(2n)
    expect(item.unreadCount).toBe(1n)
    expect(item.lastMessage?.id).toBe("m2")
    expect(item.readSeq).toBe(0n)
  })

  it("an active chat marks the incoming message read instead of unread", () => {
    chats.upsert(chatItem({ id: "a", lastSeq: 1n, unreadCount: 4n, readSeq: 1n }))

    chats.onIncoming("a", textMessage("m2", 2n), true)

    const item = chatsStore.get().items[0]!
    expect(item.unreadCount).toBe(0n)
    expect(item.readSeq).toBe(2n)
  })

  it("stale incoming messages do not advance lastSeq or unread", () => {
    chats.upsert(chatItem({ id: "a", lastSeq: 9n, unreadCount: 0n }))

    chats.onIncoming("a", textMessage("m2", 2n), false)
    chats.reduceUnread("a", 9n)

    const item = chatsStore.get().items[0]!
    expect(item.lastSeq).toBe(9n)
    expect(item.unreadCount).toBe(0n)
  })

  it("reduceUnread zeroes the count and raises readSeq", () => {
    chats.upsert(chatItem({ id: "a", unreadCount: 5n, readSeq: 1n }))

    chats.reduceUnread("a", 4n)

    expect(chatsStore.get().items[0]!.unreadCount).toBe(0n)
    expect(chatsStore.get().items[0]!.readSeq).toBe(4n)
  })

  it("setReceipt advances delivered vs read independently", () => {
    chats.upsert(chatItem({ id: "a", deliveredSeq: 1n, readSeq: 1n }))

    chats.setReceipt("a", 5n, false)
    expect(chatsStore.get().items[0]!.deliveredSeq).toBe(5n)
    expect(chatsStore.get().items[0]!.readSeq).toBe(1n)

    chats.setReceipt("a", 9n, true)
    expect(chatsStore.get().items[0]!.deliveredSeq).toBe(5n)
    expect(chatsStore.get().items[0]!.readSeq).toBe(9n)
  })

  it("patchDraft writes the draft to the store and the cache", () => {
    chats.upsert(chatItem({ id: "a" }))

    chats.patchDraft("a", "wip draft")

    const item = chatsStore.get().items[0]!
    expect(item.draft).toBe("wip draft")
    expect(cacheMocks.setCachedDraft).toHaveBeenCalledWith("a", "wip draft")
  })

  it("pin is optimistic and rolls back when the API rejects", async () => {
    let rejectPin!: (err: Error) => void
    apiMocks.setChatPin.mockImplementation(() => new Promise<void>((_, rej) => (rejectPin = rej)))
    chats.upsert(chatItem({ id: "a", isPinned: false }))

    chats.pin("a", true)
    expect(chatsStore.get().items[0]!.isPinned).toBe(true)

    rejectPin(new Error("network"))
    await new Promise((r) => setTimeout(r, 0))
    expect(chatsStore.get().items[0]!.isPinned).toBe(false)
  })

  it("search stores results and leaves searchQuery to the input", async () => {
    const bob = { id: "u2", username: "bob" } as unknown as User
    apiMocks.searchUsers.mockResolvedValue([bob])

    await chats.search("bob")
    expect(chatsStore.get().search).toEqual([bob])
    expect(chatsStore.get().searching).toBe(false)
    // The input owns this field. search() writing the trimmed value back ate a
    // trailing space mid-keystroke and jumped the cursor.
    expect(chatsStore.get().searchQuery).toBe("")
    expect(cacheMocks.cacheUsers).toHaveBeenCalledWith([bob])
  })

  it("search runs a query issued while another is still in flight", async () => {
    // The old guard compared against chatsStore.searchQuery, which the input had
    // already advanced by the time the debounce fired, so this second call was
    // discarded outright and nothing retried it.
    const alice = { id: "u1", username: "alice" } as unknown as User
    const alicia = { id: "u3", username: "alicia" } as unknown as User
    let releaseFirst: (u: User[]) => void = () => {}
    apiMocks.searchUsers
      .mockImplementationOnce(() => new Promise<User[]>((r) => (releaseFirst = r)))
      .mockResolvedValueOnce([alicia])

    const first = chats.search("ali")
    const second = chats.search("alicia")

    expect(apiMocks.searchUsers).toHaveBeenCalledTimes(2)
    // The superseded response lands last and must not clobber the newer results.
    releaseFirst([alice])
    await Promise.all([first, second])

    expect(chatsStore.get().search).toEqual([alicia])
    expect(chatsStore.get().searching).toBe(false)
  })

  it("clearSearch abandons a search that is still in flight", async () => {
    const bob = { id: "u2", username: "bob" } as unknown as User
    let release: (u: User[]) => void = () => {}
    apiMocks.searchUsers.mockImplementation(() => new Promise<User[]>((r) => (release = r)))

    const pending = chats.search("bob")
    chats.clearSearch()
    release([bob])
    await pending

    // Otherwise erasing the box brings the dropdown back on its own.
    expect(chatsStore.get().search).toEqual([])
    expect(chatsStore.get().searching).toBe(false)
  })

  it("search failure falls back to an empty result set", async () => {
    apiMocks.searchUsers.mockRejectedValue(new Error("down"))

    await chats.search("bob")

    expect(chatsStore.get().search).toEqual([])
    expect(chatsStore.get().searching).toBe(false)
  })

  it("load paints cached chats first when the API fails", async () => {
    const cached = chatItem({ id: "a", lastSeq: 3n })
    cacheMocks.getCachedChats.mockResolvedValue([cached])
    apiMocks.listChats.mockRejectedValue(new Error("offline"))

    await chats.load()

    const state = chatsStore.get()
    expect(state.loaded).toBe(true)
    expect(state.loading).toBe(false)
    expect(state.items[0]!.id).toBe("a")
    expect(state.error).toBeUndefined()
  })

  it("load surfaces an error when there is no cached chat to fall back on", async () => {
    apiMocks.listChats.mockRejectedValue(new Error("offline"))

    await chats.load()

    expect(chatsStore.get().error).toBe("offline")
    expect(chatsStore.get().loaded).toBe(false)
  })
})

describe("chats store: Saved Messages", () => {
  const saved = chatItem({ id: "s", kind: "saved", isPinned: true, lastSeq: 0n })

  it("ensureSaved get-or-creates the chat and pins it to the top", async () => {
    chats.upsert(chatItem({ id: "a", lastSeq: 5n }))
    apiMocks.getOrCreateSaved.mockResolvedValue(saved)

    await chats.ensureSaved()

    expect(apiMocks.getOrCreateSaved).toHaveBeenCalledTimes(1)
    expect(chatsStore.get().items.map((i) => i.id)).toEqual(["s", "a"])
  })

  it("ensureSaved is a no-op once the chat exists", async () => {
    chats.upsert(saved)

    await chats.ensureSaved()

    expect(apiMocks.getOrCreateSaved).not.toHaveBeenCalled()
  })

  it("ensureSaved swallows failures so an offline launch is not broken", async () => {
    apiMocks.getOrCreateSaved.mockRejectedValue(new Error("offline"))

    await expect(chats.ensureSaved()).resolves.toBeUndefined()
    expect(chatsStore.get().items).toHaveLength(0)
  })

  it("ensureSaved does not clobber a chat list that gained one while in flight", async () => {
    let release: (dto: api.ChatDTO) => void = () => {}
    apiMocks.getOrCreateSaved.mockReturnValue(new Promise((res) => (release = res)))
    const pending = chats.ensureSaved()

    // Another load() brought the authoritative list in mid-request.
    chats.upsert(chatItem({ id: "other", lastSeq: 4n }))
    chats.upsert(saved)
    release(saved)
    await pending

    expect(chatsStore.get().items.map((i) => i.id)).toEqual(["s", "other"])
  })

  it("load asks for Saved Messages even when the list is already loaded", async () => {
    apiMocks.listChats.mockResolvedValue([chatItem({ id: "a", lastSeq: 2n })])
    apiMocks.getOrCreateSaved.mockResolvedValue(saved)

    await chats.load()
    await vi.waitFor(() => expect(chatsStore.get().items.map((i) => i.id)).toEqual(["s", "a"]))
  })
})

describe("chats store: reload after a membership revocation", () => {
  it("replaces the list from the API without painting the stale cache first", async () => {
    // The user was just removed from "gone" and added to "new"; the cache still
    // holds the pre-revocation list.
    chats.upsert(chatItem({ id: "gone", lastSeq: 9n }))
    chats.upsert(chatItem({ id: "kept", lastSeq: 5n }))
    cacheMocks.getCachedChats.mockResolvedValue([
      chatItem({ id: "gone", lastSeq: 9n }),
      chatItem({ id: "kept", lastSeq: 5n }),
    ])
    apiMocks.listChats.mockResolvedValue([chatItem({ id: "kept", lastSeq: 5n })])

    await chats.reload()

    // Revoked chat is gone, and the cached copy was never re-applied.
    expect(chatsStore.get().items.map((i) => i.id)).toEqual(["kept"])
    expect(cacheMocks.getCachedChats).not.toHaveBeenCalled()
  })

  it("clears a previous error on success", async () => {
    chatsStore.set({ ...chatsStore.get(), error: "offline" })
    apiMocks.listChats.mockResolvedValue([chatItem({ id: "a" })])

    await chats.reload()

    expect(chatsStore.get().error).toBeUndefined()
  })

  it("keeps the current list when the refresh fails rather than blanking it", async () => {
    chats.upsert(chatItem({ id: "kept", lastSeq: 5n }))
    apiMocks.listChats.mockRejectedValue(new Error("offline"))

    await chats.reload()

    expect(chatsStore.get().items.map((i) => i.id)).toEqual(["kept"])
    expect(chatsStore.get().loading).toBe(false)
  })
})

describe("conversation store: optimistic send lifecycle", () => {
  it("enqueueLocal appends an optimistic bubble and persists an outbox row", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })

    conversation.enqueueLocal("hello", "cm-1", "self1")

    const item = messagesStore.get().items.at(-1)!
    expect(item.optimistic).toBe(true)
    expect(item.sendStatus).toBe("sending")
    expect(item.msg.clientMessageId).toBe("cm-1")
    expect(item.msg.seq).toBe(0n)
    expect(cacheMocks.enqueueOutbox).toHaveBeenCalledWith(
      expect.objectContaining({ clientMessageId: "cm-1", chatId: "c1", kind: "text", text: "hello" }),
    )
  })

  it("removeLocal drops the bubble and clears the outbox row", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.enqueueLocal("hi", "cm-1", "self1")

    conversation.removeLocal("cm-1")

    expect(messagesStore.get().items.some((i) => i.msg.clientMessageId === "cm-1")).toBe(false)
    expect(cacheMocks.removeOutbox).toHaveBeenCalledWith("cm-1")
  })

  it("ack promotes the optimistic bubble to the server id/seq and raises the watermark", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.enqueueLocal("hi", "cm-1", "self1")

    conversation.ack("cm-1", "m-9", 12n)

    const item = messagesStore.get().items.at(-1)!
    expect(item.optimistic).toBe(false)
    expect(item.msg.id).toBe("m-9")
    expect(item.msg.seq).toBe(12n)
    expect(messagesStore.get().watermark).toBe(12n)
  })

  it("applyServer replaces the matching optimistic bubble by clientMessageId", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.enqueueLocal("hi", "cm-1", "self1")

    conversation.applyServer([create(MessageSchema, { ...textMessage("m-5", 5n, { clientMessageId: "cm-1" }) })])

    const item = messagesStore.get().items.at(-1)!
    expect(item.optimistic).toBe(false)
    expect(item.msg.id).toBe("m-5")
    expect(messagesStore.get().watermark).toBe(5n)
  })

  it("markFailed flags only the targeted optimistic message", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.enqueueLocal("one", "cm-1", "self1")
    conversation.enqueueLocal("two", "cm-2", "self1")

    conversation.markFailed("cm-1")

    const items = messagesStore.get().items
    expect(items.find((i) => i.msg.clientMessageId === "cm-1")!.sendStatus).toBe("failed")
    expect(items.find((i) => i.msg.clientMessageId === "cm-2")!.sendStatus).toBe("sending")
  })
})

describe("conversation store: server message application", () => {
  it("applyServer updates an existing message in place (no duplicate rows)", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m1", 1n)])

    conversation.applyServer([create(MessageSchema, { ...textMessage("m1", 1n), id: "m1" })])

    expect(messagesStore.get().items).toHaveLength(1)
  })

  it("applyServer sorts mixed optimistic and confirmed messages ascending", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m2", 2n), textMessage("m1", 1n)])
    conversation.enqueueLocal("tail", "cm-1", "self1")

    expect(messagesStore.get().items.map((i) => i.msg.seq)).toEqual([1n, 2n, 0n])
  })

  it("enqueueForward copies the source text and writes a forward outbox row", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    const source = textMessage("src-1", 8n, { conversationId: "c-old" })

    conversation.enqueueForward(source, "cm-fwd", "self1", "c-old")

    const item = messagesStore.get().items.at(-1)!
    expect(item.optimistic).toBe(true)
    expect(item.msg.forwardedFrom).toMatchObject({ conversationId: "c-old", messageId: "src-1" })
    expect(cacheMocks.enqueueOutbox).toHaveBeenCalledWith(
      expect.objectContaining({
        clientMessageId: "cm-fwd",
        kind: "forward",
        sourceChatId: "c-old",
        sourceMessageId: "src-1",
      }),
    )
  })

  it("enqueueMedia builds a media message from the file and persists it", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    const file = create(FileSchema, { id: "f1", name: "pic.png", kind: MediaKind.PHOTO, size: 8n })

    conversation.enqueueMedia(file, "caption!", "cm-m", "self1")

    const item = messagesStore.get().items.at(-1)!
    expect(item.msg.kind).toBe(MessageKind.MEDIA)
    expect(item.msg.content?.type.case).toBe("media")
    const media = (item.msg.content?.type as { case: string; value: { file: any; caption: string } }).value
    expect(media.file.id).toBe("f1")
    expect(media.caption).toBe("caption!")
    expect(cacheMocks.enqueueOutbox).toHaveBeenCalledWith(
      expect.objectContaining({ clientMessageId: "cm-m", kind: "media", file }),
    )
  })

  it("enqueueGif builds a gif message and persists a gif outbox row", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    const file = create(FileSchema, { id: "f1", name: "gif.gif", kind: MediaKind.PHOTO, size: 8n })

    conversation.enqueueGif(file, "cm-g", "self1")

    const item = messagesStore.get().items.at(-1)!
    // Kind GIF, not MEDIA: this is what every other client keys off to animate
    // the message, and the outbox row has to agree or a queued gif replays as
    // media and becomes a still frame on reconnect.
    expect(item.msg.kind).toBe(MessageKind.GIF)
    expect(item.msg.content?.type.case).toBe("gif")
    expect(item.optimistic).toBe(true)
    expect(cacheMocks.enqueueOutbox).toHaveBeenCalledWith(
      expect.objectContaining({ clientMessageId: "cm-g", kind: "gif", file }),
    )
  })

  it("update refreshes the message and keeps the pinned copy in sync", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1", pinned: textMessage("m1", 1n) })
    conversation.applyServer([textMessage("m1", 1n)])
    const edited = create(MessageSchema, {
      ...textMessage("m1", 1n),
      content: create(MessageContentSchema, {
        type: { case: "text", value: create(TextContentSchema, { text: "edited" }) },
      }),
    })

    conversation.update(edited)

    const item = messagesStore.get().items.find((i) => i.msg.id === "m1")!
    expect((item.msg.content as any).type.value.text).toBe("edited")
    expect(messagesStore.get().pinned?.id).toBe("m1")
  })

  it("remove drops the message from the active conversation", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m1", 1n), textMessage("m2", 2n)])

    conversation.remove("c1", "m1")

    expect(messagesStore.get().items.map((i) => i.msg.id)).toEqual(["m2"])
    expect(cacheMocks.removeMessage).toHaveBeenCalledWith("c1", "m1")
  })

  it("loadOlder prepends the fetched page ahead of the current thread", async () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m8", 8n), textMessage("m9", 9n), textMessage("m10", 10n)])
    apiMocks.chatMessages.mockResolvedValue({
      messages: [textMessage("m7", 7n), textMessage("m6", 6n), textMessage("m5", 5n)],
      watermark: 10n,
      peerReadSeq: 0n,
      peerDeliveredSeq: 0n,
    })

    await conversation.loadOlder()

    expect(messagesStore.get().items.map((i) => i.msg.seq)).toEqual([5n, 6n, 7n, 8n, 9n, 10n])
    expect(messagesStore.get().loadingOlder).toBe(false)
  })

  it("loadOlder stops pagination at seq 1", async () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m1", 1n)])

    await conversation.loadOlder()

    expect(apiMocks.chatMessages).not.toHaveBeenCalled()
    expect(messagesStore.get().hasMore).toBe(false)
  })

  it("loadOlder keeps a receipt and a message that arrive while the page is in flight", async () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m8", 8n), textMessage("m9", 9n), textMessage("m10", 10n)])
    apiMocks.chatMessages.mockImplementation(async () => {
      // Land mid-flight, exactly while the older page is still being fetched.
      conversation.receipt("delivered", 9n)
      conversation.applyServer([textMessage("m11", 11n)])
      return {
        messages: [textMessage("m7", 7n), textMessage("m6", 6n)],
        // The page was served before the receipt above, so it reports less.
        watermark: 10n,
        peerReadSeq: 0n,
        peerDeliveredSeq: 0n,
      }
    })

    await conversation.loadOlder()

    const state = messagesStore.get()
    expect(state.items.map((i) => i.msg.seq)).toEqual([6n, 7n, 8n, 9n, 10n, 11n])
    // The stale page must not rewind the watermark the live receipt raised.
    expect(state.peerDeliveredSeq).toBe(9n)
    expect(state.watermark).toBe(11n)
    expect(state.loadingOlder).toBe(false)
  })

  it("loadOlder discards its page if the active chat changed in flight", async () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m8", 8n), textMessage("m9", 9n), textMessage("m10", 10n)])
    apiMocks.chatMessages.mockImplementation(async () => {
      messagesStore.set({ ...messagesStore.get(), chatId: "c2" })
      return { messages: [textMessage("m6", 6n)], watermark: 10n, peerReadSeq: 0n, peerDeliveredSeq: 0n }
    })

    await conversation.loadOlder()

    const state = messagesStore.get()
    expect(state.chatId).toBe("c2")
    expect(state.items.map((i) => i.msg.id)).not.toContain("m6")
  })
})

describe("conversation store: receipts", () => {
  it("delivered marks only messages at or below the peer's delivered seq", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m1", 1n), textMessage("m2", 2n), textMessage("m3", 3n)])

    conversation.receipt("delivered", 2n)

    const items = messagesStore.get().items
    expect(items.map((i) => i.delivered)).toEqual([true, true, undefined])
    expect(items.map((i) => i.read)).toEqual([undefined, undefined, undefined])
    expect(messagesStore.get().peerDeliveredSeq).toBe(2n)
  })

  it("read stamps read (and delivered) on everything at or below the read seq", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m1", 1n), textMessage("m2", 2n), textMessage("m3", 3n)])

    conversation.receipt("read", 3n)

    const items = messagesStore.get().items
    expect(items.map((i) => i.read)).toEqual([true, true, true])
    expect(items.map((i) => i.delivered)).toEqual([true, true, true])
    expect(messagesStore.get().peerReadSeq).toBe(3n)
  })

  it("receipts never mark optimistic bubbles", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m1", 1n)])
    conversation.enqueueLocal("hi", "cm-1", "self1")

    conversation.receipt("read", 99n)

    const optimistic = messagesStore.get().items.find((i) => i.optimistic)!
    expect(optimistic.read).toBeUndefined()
    expect(optimistic.delivered).toBeUndefined()
  })
})

describe("conversation store: reactions", () => {
  it("reacted stamps the observer's own emoji as mine on the summary", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "c1", selfId: "self1" })
    conversation.applyServer([textMessage("m1", 1n)])
    conversation.rememberReaction("m1", "👍")

    conversation.reacted("c1", "m1", [
      { emoji: "👍", count: 2, mine: false },
      { emoji: "❤️", count: 1, mine: false },
    ])

    const msg = messagesStore.get().items.find((i) => i.msg.id === "m1")!.msg
    const flat = msg.reactions.map((r) => ({ emoji: r.emoji, count: r.count, mine: r.mine }))
    expect(flat).toEqual([
      { emoji: "👍", count: 2, mine: true },
      { emoji: "❤️", count: 1, mine: false },
    ])
  })

  it("reacted is a no-op for a conversation that is not open", () => {
    messagesStore.set({ ...messagesStore.get(), chatId: "other", selfId: "self1" })

    conversation.reacted("c1", "m1", [])

    expect(messagesStore.get().items).toEqual([])
  })

  it("rememberReaction forgets on undefined", () => {
    conversation.rememberReaction("m1", "👍")
    expect((conversation as any).myReactions?.get?.("m1")).toBeFalsy()
  })
})

describe("presence, typing, and connection stores", () => {
  it("presence.snapshot merges new info without dropping existing entries", () => {
    presence.set("u1", { online: true, lastSeenAt: 1n })

    presence.snapshot([{ userId: "u2", online: false, lastSeenAt: 2n }])

    expect(presenceStore.get().map["u1"]).toEqual({ online: true, lastSeenAt: 1n })
    expect(presenceStore.get().map["u2"]).toEqual({ online: false, lastSeenAt: 2n })
  })

  it("typing.set dedupes consecutive identical values", () => {
    typing.set("u1", true)
    typing.set("u1", true)
    expect(typingStore.get().map["u1"]).toBe(true)

    typing.set("u1", false)
    typing.set("u1", false)
    expect(typingStore.get().map["u1"]).toBe(false)
  })

  it("conn transitions through offline/online", () => {
    conn.set("online")
    expect(connStore.get().phase).toBe("online")
    conn.set("offline")
    expect(connStore.get().phase).toBe("offline")
  })
})

describe("appearance store", () => {
  it("persists theme preferences to localStorage", () => {
    const store = new Map<string, string>()
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
    })

    appearance.setTheme("light")

    expect(appearanceStore.get()).toEqual({ theme: "light" })
    expect(store.get("bloom.appearance")).toBe(JSON.stringify({ theme: "light" }))
  })

  it("migrates the legacy appearance preference without keeping its accent", async () => {
    // Seeded under the pre-rename key, which is the whole point of the migration.
    const store = new Map<string, string>([
      ["morse.appearance", JSON.stringify({ theme: "light", accent: "sky" })],
    ])
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
    })

    vi.resetModules()
    const mod = await import("../stores")
    expect(mod.appearanceStore.get()).toEqual({ theme: "light" })
    expect(store.get("bloom.appearance")).toBe(JSON.stringify({ theme: "light" }))
  })

  it("uses the system preference for the system theme", () => {
    const matchMedia = vi.fn().mockReturnValue({ matches: true })
    vi.stubGlobal("window", { matchMedia })

    expect(resolveTheme("system")).toBe("dark")
    expect(resolveTheme("light")).toBe("light")
    expect(matchMedia).toHaveBeenCalledWith("(prefers-color-scheme: dark)")
  })

  it("falls back to system when the stored payload is malformed", async () => {
    const store = new Map<string, string>([["bloom.appearance", "{not json"]])
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
    })

    vi.resetModules()
    const mod = await import("../stores")
    expect(mod.appearanceStore.get()).toEqual({ theme: "system" })
  })
})

it("does not restore an old chat list when deletion fails after logout", async () => {
  chats.upsert(chatItem({ id: "private-chat" }))
  let reject!: (err: Error) => void
  apiMocks.deleteChat.mockImplementationOnce(() => new Promise((_, fail) => { reject = fail }))
  const pending = chats.remove("private-chat")
  session.logout()
  reject(new Error("old request failed"))
  await pending
  expect(chatsStore.get().items).toEqual([])
})

it("does not restore cached history after logout during an offline page load", async () => {
  resetMessages()
  messagesStore.set({ ...messagesStore.get(), chatId: "private-chat", items: [{ msg: textMessage("old", 10n), order: 0 }] })
  apiMocks.chatMessages.mockRejectedValueOnce(new Error("offline"))
  let resolve!: (page: { rows: MessageShape[]; watermark: bigint }) => void
  cacheMocks.getCachedBefore.mockImplementationOnce(() => new Promise((done) => { resolve = done }))
  const pending = conversation.loadOlder()
  await Promise.resolve()
  session.logout()
  resolve({ rows: [textMessage("private-history", 5n)], watermark: 5n })
  await pending
  expect(messagesStore.get().items).toEqual([])
  expect(messagesStore.get().chatId).toBeUndefined()
})
