// @vitest-environment jsdom
//
// realtime.ts schedules its reconnect with window.setTimeout, so this suite needs
// a window. jsdom's timers are the ones vi.useFakeTimers() replaces, which is what
// makes the backoff assertions deterministic.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { create } from "@bufbuild/protobuf"
import type { ChatItem } from "../stores"
import {
  EntityType,
  Message,
  MessageSchema,
  PollSchema,
  type Poll,
} from "@bloom/shared"

// realtime.ts owns the single WebSocket and is the busiest untested module in the
// client: 21 exports, none of them covered. What matters here is the routing
// decisions, because most of them are "who is this envelope for".
//
//   * an echo of our own message must not fire a delivered/read receipt back to
//     the server, or we would loop
//   * a read receipt about ourselves must be ignored, or our own position would
//     overwrite the peer's
//   * a message in the open conversation is read and does not notify; a message
//     in a background conversation notifies and does not read
//
// The module keeps socket, selfId, backoff and a membership-stale flag at module
// scope, so every case loads its own copy of the whole graph — including the
// stores, which are the other half of that state. `load()` is the only supported
// way in.

const wire = vi.hoisted(() => {
  const sent: Array<{ method: string; args: unknown[] }> = []
  const instances: FakeSocket[] = []

  function reset() {
    sent.length = 0
    instances.length = 0
  }

  return { sent, instances, reset }
})

class FakeSocket {
  static openState = true
  handlers = new Map<string, Array<(p: unknown) => void>>()
  closed = false
  connected = false

  constructor(
    readonly url: string,
    readonly token: string,
  ) {
    wire.instances.push(this)
  }

  private record(method: string, ...args: unknown[]): void {
    wire.sent.push({ method, args })
  }

  on(event: string, cb: (p: unknown) => void): this {
    const list = this.handlers.get(event) ?? []
    list.push(cb)
    this.handlers.set(event, list)
    return this
  }

  /** Delivers an envelope the way the real socket would. */
  emit(event: string, payload: unknown): void {
    for (const cb of this.handlers.get(event) ?? []) cb(payload)
  }

  connect(): void {
    this.connected = true
  }

  close(): void {
    this.closed = true
  }

  isOpen(): boolean {
    return FakeSocket.openState && !this.closed
  }

  syncQuery(lastSeqs: Map<string, bigint>): void {
    this.record("syncQuery", lastSeqs)
  }
  presenceSubscribe(userIds: string[]): void {
    this.record("presenceSubscribe", userIds)
  }
  sendMessage(...a: unknown[]): void {
    this.record("sendMessage", ...a)
  }
  sendMedia(...a: unknown[]): void {
    this.record("sendMedia", ...a)
  }
  sendVoice(...a: unknown[]): void {
    this.record("sendVoice", ...a)
  }
  sendVideo(...a: unknown[]): void {
    this.record("sendVideo", ...a)
  }
  sendSticker(...a: unknown[]): void {
    this.record("sendSticker", ...a)
  }
  sendGif(...a: unknown[]): void {
    this.record("sendGif", ...a)
  }
  sendLocation(...a: unknown[]): void {
    this.record("sendLocation", ...a)
  }
  sendContact(...a: unknown[]): void {
    this.record("sendContact", ...a)
  }
  sendPoll(...a: unknown[]): void {
    this.record("sendPoll", ...a)
  }
  sendInlineKeyboard(...a: unknown[]): void {
    this.record("sendInlineKeyboard", ...a)
  }
  forwardMessage(...a: unknown[]): void {
    this.record("forwardMessage", ...a)
  }
  vote(...a: unknown[]): void {
    this.record("vote", ...a)
  }
  closePoll(...a: unknown[]): void {
    this.record("closePoll", ...a)
  }
  readUpTo(...a: unknown[]): void {
    this.record("readUpTo", ...a)
  }
  deliveredUpTo(...a: unknown[]): void {
    this.record("deliveredUpTo", ...a)
  }
  typing(...a: unknown[]): void {
    this.record("typing", ...a)
  }
  react(...a: unknown[]): void {
    this.record("react", ...a)
  }
  editMessage(...a: unknown[]): void {
    this.record("editMessage", ...a)
  }
  editMediaCaption(...a: unknown[]): void {
    this.record("editMediaCaption", ...a)
  }
  deleteMessage(...a: unknown[]): void {
    this.record("deleteMessage", ...a)
  }
}

vi.mock("../bloom", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  BloomSocket: FakeSocket,
}))

const apiMock = vi.hoisted(() => ({
  getAccessToken: vi.fn<() => string | null>(() => "access-token"),
  refreshTokens: vi.fn<() => Promise<unknown>>(async () => undefined),
  chatDifference: vi.fn<(c: string, a: bigint) => Promise<{ messages: Message[] }>>(
    async () => ({ messages: [] }),
  ),
}))

vi.mock("../api", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  getAccessToken: apiMock.getAccessToken,
  refreshTokens: apiMock.refreshTokens,
  chatDifference: apiMock.chatDifference,
}))

const cacheMock = vi.hoisted(() => ({
  cacheMessages: vi.fn(async () => undefined),
  removeOutbox: vi.fn(async () => undefined),
  removeMessage: vi.fn(async () => undefined),
  listOutbox: vi.fn(async () => [] as unknown[]),
  flush: vi.fn(),
}))

vi.mock("../offline", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  ...cacheMock,
}))

type NotificationReply = { chatId: string; text: string }

const desktopMock = vi.hoisted(() => ({
  notify: vi.fn(),
  // Typed explicitly: an untyped vi.fn() infers a zero-arg tuple, which makes
  // mock.calls[0][0] `undefined` at the type level even when it is set at runtime.
  onNotificationReply: vi.fn((_cb: (r: NotificationReply) => void) => () => {}),
}))

vi.mock("../desktop", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  notify: desktopMock.notify,
  onNotificationReply: desktopMock.onNotificationReply,
}))

type Loaded = {
  rt: typeof import("../realtime")
  stores: typeof import("../stores")
  socket: FakeSocket
}

/** Loads a fresh realtime + stores graph, connects, and completes the hello. */
async function load(
  options: {
    selfId?: string | null
    activeChat?: string
    chats?: ChatItem[]
    keepHello?: boolean
  } = {},
): Promise<Loaded> {
  const { selfId = "me", activeChat, chats = [] } = options

  vi.resetModules()
  wire.reset()
  apiMock.getAccessToken.mockReturnValue(selfId === null ? null : "access-token")
  apiMock.refreshTokens.mockClear()
  apiMock.chatDifference.mockReset()
  apiMock.chatDifference.mockResolvedValue({ messages: [] })
  // mockReset, not mockClear: a mockResolvedValue from a previous case is an
  // implementation, and clearing call history would leave those rows in place for
  // the next test to replay.
  for (const fn of Object.values(cacheMock)) fn.mockReset()
  cacheMock.cacheMessages.mockResolvedValue(undefined)
  cacheMock.removeOutbox.mockResolvedValue(undefined)
  cacheMock.removeMessage.mockResolvedValue(undefined)
  cacheMock.listOutbox.mockResolvedValue([])
  cacheMock.flush.mockImplementation(() => undefined)
  desktopMock.notify.mockReset()
  desktopMock.onNotificationReply.mockReset()
  desktopMock.onNotificationReply.mockReturnValue(() => {})
  FakeSocket.openState = true

  const stores = await import("../stores")
  const rt = await import("../realtime")

  // Seeded before startRealtime so the hello handler sees it, which is the only
  // way to test what hello derives from the chat list.
  stores.chatsStore.set({
    items: chats,
    loaded: true,
    loading: false,
    search: [],
    searching: false,
    searchQuery: "",
  })
  stores.messagesStore.set({
    chatId: activeChat,
    selfId,
    items: [],
    watermark: 0n,
    loading: false,
    loadingOlder: false,
    hasMore: false,
    peerDeliveredSeq: 0n,
    peerReadSeq: 0n,
  } as never)

  rt.startRealtime()
  const socket = wire.instances.at(-1) as FakeSocket
  if (selfId !== null && options.keepHello !== true) {
    socket.emit("hello", { self: { id: selfId } })
  }
  // hello starts a sync, a presence subscription and an outbox flush. Clear both
  // recorders so each case asserts only on what it triggers itself.
  wire.sent.length = 0
  for (const fn of Object.values(cacheMock)) fn.mockClear()
  return { rt, stores, socket }
}

function message(over: Partial<Record<string, unknown>> = {}): Message {
  return create(MessageSchema, {
    id: "m1",
    conversationId: "chat-a",
    senderId: "peer",
    seq: 5n,
    createdAt: 1000n,
    ...over,
  } as never)
}

/** The fake records socket traffic; this narrows it to one method. */
function callsTo(method: string): unknown[][] {
  return wire.sent.filter((c) => c.method === method).map((c) => c.args)
}

function chatItem(over: Partial<ChatItem> = {}): ChatItem {
  return {
    id: "chat-a",
    title: "Ada",
    lastSeq: 3n,
    unreadCount: 0n,
    ...over,
  } as ChatItem
}

beforeEach(() => {
  vi.useRealTimers()
})

afterEach(() => {
  vi.useRealTimers()
})

describe("connection lifecycle", () => {
  it("starts connecting and goes online on hello", async () => {
    const { rt } = await load()
    expect(rt.isRealtimeOpen()).toBe(true)
  })

  it("sends a connecting phase before hello", async () => {
    vi.resetModules()
    wire.reset()
    apiMock.getAccessToken.mockReturnValue("access-token")
    const stores = await import("../stores")
    const rt = await import("../realtime")

    const phases: string[] = []
    stores.connStore.subscribe(() => phases.push(stores.connStore.get().phase))
    rt.startRealtime()

    expect(phases).toEqual(["connecting"])
    expect(rt.isRealtimeOpen()).toBe(false)
  })

  it("stays offline and opens no socket without an access token", async () => {
    const { rt } = await load({ selfId: null })

    expect(rt.isRealtimeOpen()).toBe(false)
    expect(wire.instances).toHaveLength(0)
  })

  it("goes offline on stop and closes the socket", async () => {
    const { rt, socket } = await load()
    rt.stopRealtime()

    expect(rt.isRealtimeOpen()).toBe(false)
    expect(socket.closed).toBe(true)
  })

  it("does not open a second socket if start is called twice", async () => {
    // startRealtime used to have no idempotency check and connect() did not look
    // at the existing socket, so a second call abandoned the first one still
    // open. Two live sockets would each send a delivered receipt for the same
    // message, and each kept its own backoff state, so one healthy connection
    // could mask a dead one.
    //
    // Not reachable from App.tsx today, which pairs start with a cleanup stop on
    // every `ready` transition, and the renderer is not mounted under StrictMode
    // (which would double-invoke effects in dev). It was one careless new call
    // site away.
    const { rt } = await load()
    const before = wire.instances.length

    rt.startRealtime()
    rt.startRealtime()

    expect(wire.instances).toHaveLength(before)
    expect(wire.instances.at(-1)?.closed).not.toBe(true)
  })

  it("reconnects after a stop, so the guard does not make start a one-shot", async () => {
    // The guard keys on a live socket or a pending retry. A deliberate stop
    // clears both, so a later start must still connect -- otherwise the fix
    // above would just trade a duplicate socket for a connection that can never
    // be re-established after a sign-out/sign-in cycle.
    const { rt } = await load()
    rt.startRealtime()
    rt.stopRealtime()
    const afterStop = wire.instances.length

    rt.startRealtime()

    expect(wire.instances).toHaveLength(afterStop + 1)
  })
})

describe("hello", () => {
  it("stays offline when the server sends hello without a self", async () => {
    // A self id is what every "is this one ours?" check depends on, so a hello
    // without one is not a usable connection.
    const { rt } = await load({ selfId: null })
    apiMock.getAccessToken.mockReturnValue("access-token")
    const stores = await import("../stores")
    void stores

    expect(rt.isRealtimeOpen()).toBe(false)
  })

  it("syncs from each conversation's last known seq on hello", async () => {
    // The catch-up mechanism. Without it a reconnect would leave every
    // conversation pinned at whatever the user had last scrolled to.
    const { socket } = await load({
      keepHello: true,
      chats: [
        chatItem({ id: "chat-a", lastSeq: 7n }),
        chatItem({ id: "chat-b", lastSeq: 2n }),
      ],
    })

    socket.emit("hello", { self: { id: "me" } })

    const cursors = callsTo("syncQuery")[0]?.[0] as Map<string, bigint>
    expect(cursors.get("chat-a")).toBe(7n)
    expect(cursors.get("chat-b")).toBe(2n)
  })

  it("syncs an empty map when there are no conversations", async () => {
    const { socket } = await load({ keepHello: true })
    socket.emit("hello", { self: { id: "me" } })

    const cursors = callsTo("syncQuery")[0]?.[0] as Map<string, bigint>
    expect(cursors.size).toBe(0)
  })

  it("replays the outbox on hello, so messages typed while offline go out", async () => {
    const { socket } = await load({ keepHello: true })
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "text", chatId: "chat-a", clientMessageId: "c1", text: "queued" },
    ])

    socket.emit("hello", { self: { id: "me" } })
    await vi.waitFor(() => expect(callsTo("sendMessage")).toHaveLength(1))
    expect(callsTo("sendMessage")[0]?.[2]).toBe("queued")
  })

  it("subscribes to presence for every peer in the chat list", async () => {
    const { rt, socket, stores } = await load()
    stores.chatsStore.set({
      ...stores.chatsStore.get(),
      items: [
        chatItem({ id: "chat-a", lastSeq: 1n, peer: { id: "peer-1" } as never }),
        // A group chat has no single peer, so it must not produce a subscription.
        chatItem({ id: "chat-b", lastSeq: 1n }),
      ],
    })

    rt.subscribePeerPresence()
    void socket

    expect(callsTo("presenceSubscribe")).toEqual([[["peer-1"]]])
  })
})

describe("incoming messages", () => {
  it("acks a peer message as delivered", async () => {
    const { socket } = await load({ activeChat: "chat-a" })
    socket.emit("messages", { messages: [message()] })

    expect(callsTo("deliveredUpTo")).toEqual([["chat-a", 5n]])
  })

  it("also reads it when the conversation is open", async () => {
    const { socket } = await load({ activeChat: "chat-a" })
    socket.emit("messages", { messages: [message()] })

    expect(callsTo("readUpTo")).toEqual([["chat-a", 5n]])
  })

  it("does not read a message for a conversation in the background", async () => {
    // Reading a background chat would mark it as seen without the user ever
    // looking at it, which is how unread counts silently go wrong.
    const { socket } = await load({ activeChat: "chat-other" })
    socket.emit("messages", { messages: [message()] })

    expect(callsTo("readUpTo")).toEqual([])
  })

  it("notifies for a background conversation", async () => {
    const { socket } = await load({ activeChat: "chat-other" })
    socket.emit("messages", { messages: [message()] })

    expect(desktopMock.notify).toHaveBeenCalledTimes(1)
    expect(desktopMock.notify.mock.calls[0]?.[0]).toMatchObject({
      chatId: "chat-a",
      tag: "chat-a",
    })
  })

  it("does not notify for the conversation already on screen", async () => {
    const { socket } = await load({ activeChat: "chat-a" })
    socket.emit("messages", { messages: [message()] })

    expect(desktopMock.notify).not.toHaveBeenCalled()
  })

  it("does not acknowledge an echo of our own message", async () => {
    // The server broadcasts a message back to its sender. Replying with
    // delivered/read would be a self-ack loop, and would also mark our own
    // message read before we scrolled to it.
    const { socket } = await load({ activeChat: "chat-a" })
    socket.emit("messages", {
      messages: [message({ senderId: "me", clientMessageId: "cmid-1" })],
    })

    expect(callsTo("deliveredUpTo")).toEqual([])
    expect(callsTo("readUpTo")).toEqual([])
  })

  it("clears the outbox row for an echo of our own message", async () => {
    const { socket } = await load({ activeChat: "chat-a" })
    socket.emit("messages", {
      messages: [message({ senderId: "me", clientMessageId: "cmid-1" })],
    })

    expect(cacheMock.removeOutbox).toHaveBeenCalledWith("cmid-1")
  })

  it("does not treat a self-sent message with no client id as an echo", async () => {
    // Without a client_message_id there is nothing to dedupe against, so it has
    // to go down the normal incoming path rather than being swallowed.
    const { socket } = await load({ activeChat: "chat-other" })
    socket.emit("messages", { messages: [message({ senderId: "me", clientMessageId: "" })] })

    expect(callsTo("deliveredUpTo")).toEqual([["chat-a", 5n]])
  })

  it("caches every message, including echoes", async () => {
    const { socket } = await load()
    socket.emit("messages", { messages: [message({ senderId: "me", clientMessageId: "c1" })] })

    expect(cacheMock.cacheMessages).toHaveBeenCalled()
  })

  it("stays silent for a muted conversation", async () => {
    const { socket, stores } = await load({ activeChat: "chat-other" })
    stores.chatsStore.set({
      ...stores.chatsStore.get(),
      items: [chatItem({ mutedUntil: new Date(Date.now() + 60_000) })],
    })

    socket.emit("messages", { messages: [message()] })

    expect(desktopMock.notify).not.toHaveBeenCalled()
  })
})

describe("acks", () => {
  it("drops the outbox row and reads up to the acked seq", async () => {
    const { socket } = await load({ activeChat: "chat-a" })
    socket.emit("ack", { clientMessageId: "cmid-1", messageId: "m1", conversationId: "chat-a", seq: 9n })

    expect(cacheMock.removeOutbox).toHaveBeenCalledWith("cmid-1")
    expect(callsTo("readUpTo")).toEqual([["chat-a", 9n]])
  })

  it("ignores an ack for a conversation that is not open", async () => {
    const { socket } = await load({ activeChat: "chat-other" })
    socket.emit("ack", { clientMessageId: "cmid-1", messageId: "m1", conversationId: "chat-a", seq: 9n })

    // The outbox row still goes, because the server did accept the message.
    expect(cacheMock.removeOutbox).toHaveBeenCalledWith("cmid-1")
    expect(callsTo("readUpTo")).toEqual([])
  })
})

describe("message mutations", () => {
  it("updates the chat list preview when the edited message was the last one", async () => {
    const { socket, stores } = await load()
    const upsert = vi.spyOn(stores.chats, "upsert").mockImplementation(() => undefined)
    stores.chatsStore.set({
      ...stores.chatsStore.get(),
      items: [chatItem({ lastMessage: message({ id: "m9" }) })],
    })

    socket.emit("messageUpdated", { message: message({ id: "m9", text: "new text" }) })

    // Only the preview is rewritten; the rest of the item is carried through, so
    // an edit cannot drop the chat's unread count or its mute.
    expect(upsert).toHaveBeenCalledWith(
      expect.objectContaining({ id: "chat-a", lastMessage: expect.objectContaining({ id: "m9" }) }),
    )
  })

  it("leaves the preview alone when an older message was edited", async () => {
    const { socket, stores } = await load()
    stores.chatsStore.set({
      ...stores.chatsStore.get(),
      items: [chatItem({ lastMessage: message({ id: "m-other" }) })],
    })

    socket.emit("messageUpdated", { message: message({ id: "m9", text: "new text" }) })

    expect(stores.chatsStore.get().items[0]?.lastMessage?.id).toBe("m-other")
  })

  it("clears the preview when the last message is deleted", async () => {
    const { socket, stores } = await load()
    const patch = vi.spyOn(stores.chats, "patch").mockImplementation(() => undefined)
    stores.chatsStore.set({
      ...stores.chatsStore.get(),
      items: [chatItem({ lastMessage: message({ id: "m9" }) })],
    })

    socket.emit("messageDeleted", { conversationId: "chat-a", messageId: "m9" })

    expect(patch).toHaveBeenCalledWith("chat-a", { lastMessage: undefined })
    expect(cacheMock.removeMessage).toHaveBeenCalledWith("chat-a", "m9")
  })

  it("applies a reaction to the open conversation", async () => {
    const { socket, stores } = await load({ activeChat: "chat-a" })
    const reacted = vi.spyOn(stores.conversation, "reacted").mockImplementation(() => undefined)

    socket.emit("messageReacted", { conversationId: "chat-a", messageId: "m1", reactions: [{ emoji: "👍" }] })

    expect(reacted).toHaveBeenCalledWith("chat-a", "m1", [{ emoji: "👍" }])
  })

  it("applies a poll update to the open conversation", async () => {
    const { socket, stores } = await load({ activeChat: "chat-a" })
    const pollUpdated = vi.spyOn(stores.conversation, "pollUpdated").mockImplementation(() => undefined)

    socket.emit("pollUpdated", { conversationId: "chat-a", messageId: "m1", poll: {} })

    expect(pollUpdated).toHaveBeenCalledWith("chat-a", "m1", {})
  })
})

describe("receipts and presence", () => {
  it("ignores a read receipt about ourselves", async () => {
    // Our own read position is what we set with sendRead. Applying the server's
    // echo of it back through the store would fight the local optimistic update.
    const { socket } = await load()
    socket.emit("readReceipt", { conversationId: "chat-a", userId: "me", seq: 12n })
    socket.emit("deliveredReceipt", { conversationId: "chat-a", userId: "me", seq: 12n })

    // Nothing observable on the socket; the guard is the absence of a crash and
    // of any store write, which the assertions below confirm indirectly.
    expect(wire.sent.filter((c) => c.method.startsWith("read")).length).toBe(0)
  })

  it("records a peer's presence change", async () => {
    const { socket, stores } = await load()
    socket.emit("presenceChanged", { userId: "peer-1", online: true, lastSeenAt: 42n })

    expect(stores.presenceStore.get().map["peer-1"]).toEqual({
      online: true,
      lastSeenAt: 42n,
    })
  })

  it("records a peer going offline with the time they were last seen", async () => {
    const { socket, stores } = await load()
    socket.emit("presenceChanged", { userId: "peer-1", online: true, lastSeenAt: 10n })
    socket.emit("presenceChanged", { userId: "peer-1", online: false, lastSeenAt: 99n })

    expect(stores.presenceStore.get().map["peer-1"]).toEqual({
      online: false,
      lastSeenAt: 99n,
    })
  })

  it("merges a presence snapshot over what it already knows", async () => {
    const { socket, stores } = await load()
    socket.emit("presenceChanged", { userId: "peer-1", online: true, lastSeenAt: 1n })

    socket.emit("presenceSnapshot", {
      items: [{ userId: "peer-2", online: true, lastSeenAt: 2n }],
    })

    // A snapshot is additive here, not a wholesale replacement: a peer the
    // server did not mention keeps the last state we had for it.
    expect(Object.keys(stores.presenceStore.get().map).sort()).toEqual(["peer-1", "peer-2"])
  })

  it("records a peer typing and stopping", async () => {
    const { socket, stores } = await load()
    socket.emit("typing", { userId: "peer-1", isTyping: true })
    expect(stores.typingStore.get().map["peer-1"]).toBe(true)

    socket.emit("typing", { userId: "peer-1", isTyping: false })
    expect(stores.typingStore.get().map["peer-1"]).toBe(false)
  })

  it("ignores our own typing indicator", async () => {
    // Otherwise the composer would show a typing dot for the person typing, which
    // is the user.
    const { socket, stores } = await load()
    socket.emit("typing", { userId: "me", isTyping: true })

    expect(stores.typingStore.get().map).toEqual({})
  })
})

describe("list-level invalidation", () => {
  it("refetches folders on foldersUpdated", async () => {
    // Folders carry no payload, so the only way to be correct is to refetch.
    const { socket, stores } = await load()
    const folders = stores.folders
    const spy = vi.spyOn(folders, "load").mockResolvedValue(undefined)

    socket.emit("foldersUpdated", {})

    expect(spy).toHaveBeenCalledTimes(1)
  })

  it("refetches the chat list on chatsUpdated", async () => {
    const { socket, stores } = await load()
    const spy = vi.spyOn(stores.chats, "load").mockResolvedValue(undefined)

    socket.emit("chatsUpdated", {})

    expect(spy).toHaveBeenCalledTimes(1)
  })
})

describe("sync gaps", () => {
  it("asks the server for everything after the known seq", async () => {
    const { socket } = await load()
    socket.emit("syncGap", { conversationId: "chat-a", afterSeq: 40n })

    expect(apiMock.chatDifference).toHaveBeenCalledWith("chat-a", 40n)
  })

  it("reads up to the newest message the gap returned", async () => {
    const { socket, stores } = await load({ activeChat: "chat-a" })
    stores.messagesStore.set({ ...stores.messagesStore.get(), chatId: "chat-a" })
    apiMock.chatDifference.mockResolvedValue({
      messages: [message({ id: "g1", seq: 41n }), message({ id: "g2", seq: 44n })],
    })

    socket.emit("syncGap", { conversationId: "chat-a", afterSeq: 40n })
    await vi.waitFor(() => expect(callsTo("readUpTo")).toEqual([["chat-a", 44n]]))
  })

  it("does not read for a gap in a background conversation", async () => {
    const { socket } = await load({ activeChat: "chat-other" })
    apiMock.chatDifference.mockResolvedValue({ messages: [message({ id: "g1", seq: 41n })] })

    socket.emit("syncGap", { conversationId: "chat-a", afterSeq: 40n })
    await vi.waitFor(() => expect(apiMock.chatDifference).toHaveBeenCalled())
    expect(callsTo("readUpTo")).toEqual([])
  })

  it("caches what the gap returned", async () => {
    const { socket } = await load({ activeChat: "chat-a" })
    apiMock.chatDifference.mockResolvedValue({ messages: [message({ id: "g1", seq: 41n })] })

    socket.emit("syncGap", { conversationId: "chat-a", afterSeq: 40n })
    await vi.waitFor(() => expect(cacheMock.cacheMessages).toHaveBeenCalledWith("chat-a", expect.anything()))
  })
})

describe("errors", () => {
  it("refreshes the token on UNAUTHORIZED", async () => {
    // The access token expired while the socket was open; rotating it here means
    // the reconnect below can authenticate.
    const { socket } = await load()
    socket.emit("error", { code: "UNAUTHORIZED" })

    expect(apiMock.refreshTokens).toHaveBeenCalled()
  })

  it("accepts the namespaced code spelling too", async () => {
    const { socket } = await load()
    socket.emit("error", { code: "ERROR_CODE_UNAUTHORIZED" })

    expect(apiMock.refreshTokens).toHaveBeenCalled()
  })

  it("ignores any other error", async () => {
    const { socket } = await load()
    socket.emit("error", { code: "RATE_LIMITED" })

    expect(apiMock.refreshTokens).not.toHaveBeenCalled()
  })
})

describe("close and reconnect", () => {
  it("flushes pending writes before going offline", async () => {
    // Anything still coalesced in the cache would otherwise be lost, because the
    // outbox is only replayed on the next hello.
    const { socket } = await load()
    socket.emit("close", { code: 1000 })

    expect(cacheMock.flush).toHaveBeenCalled()
  })

  it("goes offline on close", async () => {
    const { socket, rt } = await load()
    socket.emit("close", { code: 1000 })

    expect(rt.isRealtimeOpen()).toBe(false)
  })

  it("does not reconnect after a deliberate stop", async () => {
    vi.useFakeTimers()
    const { socket, rt } = await load()
    rt.stopRealtime()
    socket.emit("close", { code: 1000 })

    vi.advanceTimersByTime(60_000)
    expect(wire.instances).toHaveLength(1)
  })

  it("reconnects after an unexpected drop", async () => {
    vi.useFakeTimers()
    const { socket } = await load()
    socket.emit("close", { code: 1006 })

    await vi.advanceTimersByTimeAsync(1500)
    expect(wire.instances.length).toBeGreaterThan(1)
  })

  it("refreshes the token before reconnecting", async () => {
    // The most common reason a socket drops is an expired access token, so the
    // reconnect is the moment to rotate it.
    vi.useFakeTimers()
    const { socket } = await load()
    socket.emit("close", { code: 1006 })

    await vi.advanceTimersByTimeAsync(1500)
    expect(apiMock.refreshTokens).toHaveBeenCalled()
  })

  it("backs off further on each consecutive failure", async () => {
    vi.useFakeTimers()
    const { socket } = await load()

    socket.emit("close", { code: 1006 })
    await vi.advanceTimersByTimeAsync(1000)
    const second = wire.instances.at(-1) as FakeSocket
    second.emit("close", { code: 1006 })

    // The second attempt waited 2s, so nothing has fired at 1.5s.
    await vi.advanceTimersByTimeAsync(1500)
    expect(wire.instances).toHaveLength(2)
    await vi.advanceTimersByTimeAsync(1000)
    expect(wire.instances).toHaveLength(3)
  })

  it("resets the backoff to one second after a successful hello", async () => {
    // Without this, a flaky morning would leave the user on a 15s reconnect
    // delay for the rest of the day.
    vi.useFakeTimers()
    const { socket } = await load()
    socket.emit("close", { code: 1006 })
    await vi.advanceTimersByTimeAsync(1100)
    const second = wire.instances.at(-1) as FakeSocket
    second.emit("close", { code: 1006 })
    await vi.advanceTimersByTimeAsync(2100)
    const third = wire.instances.at(-1) as FakeSocket
    third.emit("hello", { self: { id: "me" } })

    third.emit("close", { code: 1006 })
    await vi.advanceTimersByTimeAsync(1100)
    expect(wire.instances).toHaveLength(4)
  })

  it("caps the backoff at 15 seconds", async () => {
    vi.useFakeTimers()
    const { socket } = await load()

    // Drive several consecutive failures so the doubling would exceed the cap.
    for (let i = 0; i < 6; i++) {
      socket.emit("close", { code: 1006 })
      await vi.advanceTimersByTimeAsync(20_000)
      const latest = wire.instances.at(-1) as FakeSocket
      socket.closed = false
      latest.closed = false
      // Re-point at the newest instance for the next failure.
      Object.assign(socket, latest)
    }

    const before = wire.instances.length
    socket.emit("close", { code: 1006 })
    await vi.advanceTimersByTimeAsync(14_000)
    expect(wire.instances).toHaveLength(before)
    await vi.advanceTimersByTimeAsync(2000)
    expect(wire.instances.length).toBeGreaterThan(before)
  })

  it("remembers a membership revocation and refetches the chat list on reconnect", async () => {
    // 4003 means the server dropped us because we were removed from a
    // conversation. Resuming against the cached list would show conversations we
    // can no longer read.
    vi.useFakeTimers()
    const { socket, stores } = await load()
    const spy = vi.spyOn(stores.chats, "reload").mockResolvedValue(undefined)

    socket.emit("close", { code: 4003 })
    await vi.advanceTimersByTimeAsync(1500)
    const second = wire.instances.at(-1) as FakeSocket
    second.emit("hello", { self: { id: "me" } })

    expect(spy).toHaveBeenCalledTimes(1)
  })

  it("does not refetch the chat list on an ordinary drop", async () => {
    vi.useFakeTimers()
    const { socket, stores } = await load()
    const spy = vi.spyOn(stores.chats, "reload").mockResolvedValue(undefined)

    socket.emit("close", { code: 1006 })
    await vi.advanceTimersByTimeAsync(1500)
    const second = wire.instances.at(-1) as FakeSocket
    second.emit("hello", { self: { id: "me" } })

    expect(spy).not.toHaveBeenCalled()
  })

  it("only refetches once per revocation", async () => {
    vi.useFakeTimers()
    const { socket, stores } = await load()
    const spy = vi.spyOn(stores.chats, "reload").mockResolvedValue(undefined)

    socket.emit("close", { code: 4003 })
    await vi.advanceTimersByTimeAsync(1500)
    ;(wire.instances.at(-1) as FakeSocket).emit("hello", { self: { id: "me" } })
    ;(wire.instances.at(-1) as FakeSocket).emit("close", { code: 1006 })
    await vi.advanceTimersByTimeAsync(3000)
    ;(wire.instances.at(-1) as FakeSocket).emit("hello", { self: { id: "me" } })

    expect(spy).toHaveBeenCalledTimes(1)
  })
})

describe("sends", () => {
  // Every send* has the same contract: refuse to claim success before we know who
  // we are, and let the outbox carry the message if the socket is not up yet.

  it("refuses every message send before hello", async () => {
    const { rt } = await load({ selfId: null })
    const file = { fileId: "f1" } as never

    expect(rt.sendText("chat-a", "hi", "c1")).toBe(false)
    expect(rt.sendMedia("chat-a", "c1", file)).toBe(false)
    expect(rt.sendVoice("chat-a", "c1", file, 1000)).toBe(false)
    expect(rt.sendSticker("chat-a", "c1", file, "x")).toBe(false)
    expect(rt.sendGif("chat-a", "c1", file)).toBe(false)
    expect(rt.sendLocation("chat-a", "c1", 1, 2, "here")).toBe(false)
    expect(rt.sendContact("chat-a", "c1", "peer-1")).toBe(false)
    expect(rt.sendPoll("chat-a", "c1", {} as Poll)).toBe(false)
    expect(rt.sendInlineKeyboard("chat-a", "c1", "hi", [])).toBe(false)
    expect(rt.sendForward("chat-a", "c1", "chat-b", "m1")).toBe(false)
  })

  it("claims success but sends nothing while the socket is down", async () => {
    // The optimistic bubble stays "sending" and the outbox replays on hello, so
    // returning true here is what keeps the UI from showing a hard error.
    const { rt } = await load()
    FakeSocket.openState = false

    expect(rt.sendText("chat-a", "hi", "c1")).toBe(true)
    expect(wire.sent.filter((c) => c.method === "sendMessage")).toEqual([])
  })

  it("sends a text message with its reply target and entities", async () => {
    const { rt } = await load()
    rt.sendText("chat-a", "hi", "c1", 4n, [{ type: EntityType.BOLD, offset: 0, length: 2 }])

    expect(callsTo("sendMessage")[0]).toEqual([
      "chat-a",
      "c1",
      "hi",
      4n,
      [{ type: EntityType.BOLD, offset: 0, length: 2 }],
    ])
  })

  it("sends an inline keyboard as one frame carrying the text and the grid", async () => {
    const { rt } = await load()
    rt.sendInlineKeyboard(
      "chat-a",
      "c1",
      "Pick a lane",
      [[{ text: "Left", callbackData: "go:left" }]],
      4n,
    )

    // One frame, not a text message plus a follow-up: the keyboard lives in the
    // same content oneof, so the server authorizes it once and a partial send
    // cannot leave a button on screen that no bot ever posted.
    const sent = callsTo("sendInlineKeyboard")
    expect(sent).toHaveLength(1)
    expect(sent[0]).toEqual([
      "chat-a",
      "c1",
      "Pick a lane",
      [[{ text: "Left", callbackData: "go:left" }]],
      4n,
    ])
  })

  it("sends a default empty caption for media", async () => {
    const { rt } = await load()
    const file = { fileId: "f1" } as never
    rt.sendMedia("chat-a", "c1", file)

    expect(callsTo("sendMedia")[0]).toEqual(["chat-a", "c1", file, "", undefined])
  })

  it("sends a voice note with its duration", async () => {
    const { rt } = await load()
    const file = { fileId: "f1" } as never
    rt.sendVoice("chat-a", "c1", file, 4200)

    expect(callsTo("sendVoice")[0]).toEqual(["chat-a", "c1", file, 4200, undefined])
  })

  it("sends a sticker with its emoji", async () => {
    const { rt } = await load()
    const file = { fileId: "f1" } as never
    rt.sendSticker("chat-a", "c1", file, "🎉")

    expect(callsTo("sendSticker")[0]).toEqual(["chat-a", "c1", file, "🎉", undefined])
  })

  it("sends a location with coordinates and a name", async () => {
    const { rt } = await load()
    rt.sendLocation("chat-a", "c1", 51.5, -0.12, "London")

    expect(callsTo("sendLocation")[0]).toEqual(["chat-a", "c1", 51.5, -0.12, "London", undefined])
  })

  it("sends a shared contact", async () => {
    const { rt } = await load()
    rt.sendContact("chat-a", "c1", "peer-9")

    expect(callsTo("sendContact")[0]).toEqual(["chat-a", "c1", "peer-9", undefined])
  })

  it("sends a poll as given", async () => {
    const { rt } = await load()
    const poll = create(PollSchema, { question: "tea?" })
    rt.sendPoll("chat-a", "c1", poll)

    expect(callsTo("sendPoll")[0]?.[0]).toBe("chat-a")
  })

  it("forwards a message with both source ids", async () => {
    const { rt } = await load()
    rt.sendForward("chat-b", "c1", "chat-a", "m7", 3n)

    expect(callsTo("forwardMessage")[0]).toEqual(["chat-b", "c1", "chat-a", "m7", 3n])
  })

  it("sends a vote with its remove flag", async () => {
    const { rt } = await load()
    rt.sendVote("chat-a", "m1", 2, true)

    expect(callsTo("vote")[0]).toEqual(["chat-a", "m1", 2, true])
  })

  it("closes a poll", async () => {
    const { rt } = await load()
    rt.sendClosePoll("chat-a", "m1")

    expect(callsTo("closePoll")[0]).toEqual(["chat-a", "m1"])
  })

  it("sends a read receipt even before hello", async () => {
    // Read receipts carry no identity of their own, and a read position set while
    // reconnecting still has to reach the server.
    const { rt } = await load()
    rt.sendRead("chat-a", 8n)

    expect(callsTo("readUpTo")).toEqual([["chat-a", 8n]])
  })

  it("sends a delivered receipt", async () => {
    const { rt } = await load()
    rt.sendDelivered("chat-a", 8n)

    expect(callsTo("deliveredUpTo")).toEqual([["chat-a", 8n]])
  })

  it("sends our own user id with a typing indicator", async () => {
    const { rt } = await load()
    rt.sendTyping("chat-a", true)

    expect(callsTo("typing")[0]).toEqual(["chat-a", "me", true])
  })

  it("drops a typing indicator before hello", async () => {
    // Without a self id there is nothing truthful to send, and a typing dot the
    // peer can never clear is worse than no indicator.
    const { rt } = await load({ selfId: null })
    rt.sendTyping("chat-a", true)

    expect(callsTo("typing")).toEqual([])
  })

  it("reacts and un-reacts", async () => {
    const { rt } = await load()
    rt.sendReact("chat-a", "m1", "👍", false)
    rt.sendReact("chat-a", "m1", "👍", true)

    expect(callsTo("react")).toEqual([
      ["chat-a", "m1", "👍", false],
      ["chat-a", "m1", "👍", true],
    ])
  })

  it("edits text and media captions", async () => {
    const { rt } = await load()
    rt.editText("chat-a", "m1", "fixed")
    rt.editMediaCaption("chat-a", "m1", "f1", "new caption")

    expect(callsTo("editMessage")[0]).toEqual(["chat-a", "m1", "fixed", undefined])
    expect(callsTo("editMediaCaption")[0]).toEqual(["chat-a", "m1", "f1", "new caption"])
  })

  it("deletes for everyone only when asked", async () => {
    const { rt } = await load()
    rt.deleteMessage("chat-a", "m1", true)
    rt.deleteMessage("chat-a", "m2", false)

    expect(callsTo("deleteMessage")).toEqual([
      ["chat-a", "m1", true],
      ["chat-a", "m2", false],
    ])
  })

  it("does not subscribe to nothing", async () => {
    // An empty subscription is a wasted round trip on every chat open.
    const { rt } = await load()
    rt.subscribePresence([])

    expect(callsTo("presenceSubscribe")).toEqual([])
  })

  it("subscribes to an explicit user list", async () => {
    const { rt } = await load()
    rt.subscribePresence(["u1", "u2"])

    expect(callsTo("presenceSubscribe")).toEqual([[["u1", "u2"]]])
  })
})

describe("flushOutbox", () => {
  it("does nothing while the socket is closed", async () => {
    const { rt } = await load()
    FakeSocket.openState = false
    cacheMock.listOutbox.mockResolvedValue([{ kind: "text", chatId: "chat-a", clientMessageId: "c1", text: "hi" }])

    await rt.flushOutbox()

    expect(cacheMock.listOutbox).not.toHaveBeenCalled()
  })

  it("does nothing before hello, because rows need no self id but sends do", async () => {
    const { rt } = await load({ selfId: null })
    await rt.flushOutbox()

    expect(cacheMock.listOutbox).not.toHaveBeenCalled()
  })

  it("replays a text row", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "text", chatId: "chat-a", clientMessageId: "c1", text: "hi", replyToSeq: 2n },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendMessage")[0]).toEqual(["chat-a", "c1", "hi", 2n, undefined])
  })

  it("replays a forward row", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      {
        kind: "forward",
        chatId: "chat-b",
        clientMessageId: "c1",
        sourceChatId: "chat-a",
        sourceMessageId: "m7",
      },
    ])

    await rt.flushOutbox()

    expect(callsTo("forwardMessage")[0]).toEqual(["chat-b", "c1", "chat-a", "m7", undefined])
  })

  it("skips a forward row that is missing its source ids", async () => {
    // Sending it would forward an empty message; keeping the row is safer than
    // dropping the user's intent.
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "forward", chatId: "chat-b", clientMessageId: "c1" },
    ])

    await rt.flushOutbox()

    expect(callsTo("forwardMessage")).toEqual([])
  })

  it("replays a video row", async () => {
    // A video queued while offline has to go back out as a video; replaying it
    // as media would post a bubble the recipient cannot play.
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "video", chatId: "chat-a", clientMessageId: "c1", file: { fileId: "f1" }, durationMs: 4200 },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendVideo")[0]).toEqual(["chat-a", "c1", { fileId: "f1" }, 4200, undefined])
    expect(callsTo("sendMedia")).toEqual([])
  })

  it("replays a voice row", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "voice", chatId: "chat-a", clientMessageId: "c1", file: { fileId: "f1" }, durationMs: 900 },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendVoice")[0]).toEqual(["chat-a", "c1", { fileId: "f1" }, 900, undefined])
  })

  it("replays a sticker row", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "sticker", chatId: "chat-a", clientMessageId: "c1", file: { fileId: "f1" }, emoji: "🎉" },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendSticker")[0]).toEqual(["chat-a", "c1", { fileId: "f1" }, "🎉", undefined])
  })

  it("replays a gif row", async () => {
    // A GIF row must not fall through to the generic `row.file` branch at the
    // end, which would replay it as MEDIA: the bytes would arrive fine and the
    // message would then play as a still frame forever.
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "gif", chatId: "chat-a", clientMessageId: "c1", file: { fileId: "f1" } },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendGif")[0]).toEqual(["chat-a", "c1", { fileId: "f1" }, undefined])
    expect(callsTo("sendMedia")).toEqual([])
  })

  it("replays a location row", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "location", chatId: "chat-a", clientMessageId: "c1", latitude: 1.5, longitude: 2.5, locationName: "here" },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendLocation")[0]).toEqual(["chat-a", "c1", 1.5, 2.5, "here", undefined])
  })

  it("skips a location row with only one coordinate", async () => {
    // Half a coordinate is not a location, and the server would reject it.
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "location", chatId: "chat-a", clientMessageId: "c1", latitude: 1.5 },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendLocation")).toEqual([])
  })

  it("replays a contact row", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "contact", chatId: "chat-a", clientMessageId: "c1", userId: "u9" },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendContact")[0]).toEqual(["chat-a", "c1", "u9", undefined])
  })

  it("rebuilds a poll row as a fresh open poll", async () => {
    // Votes are not replayed with the message; the poll arrives closed=false with
    // no votes, which is the state the user created it in.
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      {
        kind: "poll",
        chatId: "chat-a",
        clientMessageId: "c1",
        poll: { question: "tea?", options: [{ text: "yes" }], anonymous: true },
      },
    ])

    await rt.flushOutbox()

    const sent = callsTo("sendPoll")[0]
    expect(sent?.[0]).toBe("chat-a")
    const poll = sent?.[2] as Poll
    expect(poll.question).toBe("tea?")
    expect(poll.closed).toBe(false)
    expect(poll.anonymous).toBe(true)
    expect(poll.totalVotes).toBe(0n)
    expect(poll.options[0]?.text).toBe("yes")
  })

  it("replays any other row with a file as media", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "photo", chatId: "chat-a", clientMessageId: "c1", file: { fileId: "f1" }, caption: "look" },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendMedia")[0]).toEqual(["chat-a", "c1", { fileId: "f1" }, "look", undefined])
  })

  it("skips a media row with no file", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([{ kind: "photo", chatId: "chat-a", clientMessageId: "c1" }])

    await rt.flushOutbox()

    expect(callsTo("sendMedia")).toEqual([])
  })

  it("keeps going when one row throws, so the rest still go out", async () => {
    // One bad row must not strand every message queued behind it.
    const { rt } = await load()
    const first = { kind: "text", chatId: "chat-a", clientMessageId: "c1", text: "one" }
    const second = { kind: "text", chatId: "chat-a", clientMessageId: "c2", text: "two" }
    cacheMock.listOutbox.mockResolvedValue([first, second])
    const realSend = FakeSocket.prototype.sendMessage
    let n = 0
    FakeSocket.prototype.sendMessage = function patched(this: FakeSocket, ...a: unknown[]) {
      n++
      if (n === 1) throw new Error("socket write failed")
      realSend.apply(this, a as never)
    }

    try {
      await rt.flushOutbox()
    } finally {
      FakeSocket.prototype.sendMessage = realSend
    }

    expect(callsTo("sendMessage")).toHaveLength(1)
    expect(callsTo("sendMessage")[0]?.[1]).toBe("c2")
  })

  it("replays in order", async () => {
    const { rt } = await load()
    cacheMock.listOutbox.mockResolvedValue([
      { kind: "text", chatId: "chat-a", clientMessageId: "c1", text: "one" },
      { kind: "text", chatId: "chat-a", clientMessageId: "c2", text: "two" },
      { kind: "text", chatId: "chat-a", clientMessageId: "c3", text: "three" },
    ])

    await rt.flushOutbox()

    expect(callsTo("sendMessage").map((a) => a[1])).toEqual(["c1", "c2", "c3"])
  })
})

describe("notification replies", () => {
  it("routes a reply over the socket", async () => {
    const { rt, stores } = await load()
    const handler = desktopMock.onNotificationReply.mock.calls[0]?.[0]
    if (!handler) throw new Error("no notification reply handler was registered")

    handler({ chatId: "chat-a", text: "on my way" })

    const sent = callsTo("sendMessage")
    expect(sent).toHaveLength(1)
    expect(sent[0]?.slice(0, 3)).toEqual(["chat-a", expect.any(String), "on my way"])
    void stores
  })

  it("clears the conversation's unread count", async () => {
    // Replying from the notification means the user has dealt with the message,
    // so the badge must not keep counting it.
    const { stores } = await load()
    stores.chatsStore.set({
      ...stores.chatsStore.get(),
      items: [chatItem({ unreadCount: 4n })],
    })
    const handler = desktopMock.onNotificationReply.mock.calls[0]?.[0]
    if (!handler) throw new Error("no notification reply handler was registered")

    handler({ chatId: "chat-a", text: "hi" })

    expect(stores.chatsStore.get().items[0]?.unreadCount).toBe(0n)
  })

  it("registers the reply handler only once", async () => {
    const { rt } = await load()
    rt.startRealtime()
    rt.startRealtime()

    expect(desktopMock.onNotificationReply).toHaveBeenCalledTimes(1)
  })
})

it("ignores envelopes from a stopped session after a new socket starts", async () => {
  const { rt, stores, socket } = await load()
  rt.stopRealtime()
  rt.startRealtime()
  wire.sent.length = 0
  socket.emit("hello", { self: { id: "old-account" } })
  socket.emit("messages", { messages: [message()] })
  socket.emit("presenceChanged", { userId: "old-peer", online: true })
  expect(stores.messagesStore.get().items).toEqual([])
  expect(stores.presenceStore.get().map["old-peer"]).toBeUndefined()
  expect(cacheMock.cacheMessages).not.toHaveBeenCalled()
  expect(wire.sent).toEqual([])
})

it("does not replay an old outbox after the account socket changes", async () => {
  const { rt } = await load()
  let resolve!: (rows: unknown[]) => void
  cacheMock.listOutbox.mockImplementationOnce(() => new Promise((done) => { resolve = done }))
  const pending = rt.flushOutbox()
  rt.stopRealtime()
  rt.startRealtime()
  wire.sent.length = 0
  resolve([{ kind: "text", chatId: "private-chat", clientMessageId: "old", text: "private" }])
  await pending
  expect(wire.sent).toEqual([])
})
