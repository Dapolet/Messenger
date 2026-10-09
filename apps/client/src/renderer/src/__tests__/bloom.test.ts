import { create, fromBinary, toBinary } from "@bufbuild/protobuf"
import {
  AckSchema,
  ChatsUpdatedSchema,
  ClientEnvelopeSchema,
  EntityType,
  ErrorCode,
  FileSchema,
  ForwardMessageSchema,
  FoldersUpdatedSchema,
  HelloSchema,
  MessageDeletedSchema,
  MessageKind,
  MessagePinnedSchema,
  MessageReactedSchema,
  MessageSchema,
  MessageUpdatedSchema,
  NewMessagesSchema,
  PresenceChangedSchema,
  PresenceSchema,
  PresenceSnapshotSchema,
  ReadReceiptSchema,
  ServerEnvelopeSchema,
  ServerErrorSchema,
  SyncGapSchema,
  TextContentSchema,
  TypingSchema,
} from "@bloom/shared"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { BloomSocket } from "../bloom"

class FakeWebSocket {
  static OPEN = 1
  static instances: FakeWebSocket[] = []
  readyState = FakeWebSocket.OPEN
  binaryType = "blob"
  sent: ArrayBuffer[] = []
  private handlers = new Map<string, ((ev: any) => void)[]>()
  constructor() {
    FakeWebSocket.instances.push(this)
  }
  send(data: ArrayBuffer) {
    this.sent.push(data)
  }
  addEventListener(name: string, fn: (ev: any) => void) {
    const list = this.handlers.get(name) ?? []
    list.push(fn)
    this.handlers.set(name, list)
  }
  emit(name: string, ev: any = {}) {
    ;(this.handlers.get(name) ?? []).forEach((fn) => fn.call(this, ev))
  }
}

const kinds = [
  "hello", "pong", "ack", "messages", "messageUpdated", "messageDeleted", "messageReacted",
  "messagePinned", "readReceipt", "deliveredReceipt", "typing", "presenceChanged", "presenceSnapshot",
  "foldersUpdated", "chatsUpdated", "syncGap", "error", "close",
] as const

function installFakes() {
  vi.stubGlobal("WebSocket", FakeWebSocket)
  vi.stubGlobal("window", { setInterval: () => 42, clearInterval: () => {} })
}

function makeMessage(id: string, seq: bigint) {
  return create(MessageSchema, {
    id,
    senderId: "u1",
    conversationId: "c-1",
    seq,
    kind: MessageKind.TEXT,
    content: {
      type: { case: "text", value: create(TextContentSchema, { text: "hi" }) },
    } as any,
  })
}

function wireSocket() {
  installFakes()
  const socket = new BloomSocket("ws://test", "tok")
  const events = new Map<string, any[]>()
  const got = (kind: string) => events.get(kind) ?? []
  kinds.forEach((kind) => {
    events.set(kind, [])
    socket.on(kind, (ev) => events.get(kind)!.push(ev))
  })
  socket.connect()
  const ws = FakeWebSocket.instances.at(-1)!
  ws.emit("open")
  const inject = (env: object) => {
    const built = create(ServerEnvelopeSchema, env as any)
    ws.emit("message", { data: toBinary(ServerEnvelopeSchema, built) })
  }
  return { socket, ws, got, inject }
}

describe("BloomSocket envelope routing", () => {
  beforeEach(() => {
    FakeWebSocket.instances = []
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it("opens a binary websocket and sends an initial heartbeat", () => {
    const { ws, socket } = wireSocket()
    expect(ws.binaryType).toBe("arraybuffer")
    expect(ws.sent.length).toBeGreaterThan(0)
    void socket
  })

  it("routes hello with self and serverTime", () => {
    const { got, inject } = wireSocket()
    inject({
      msg: { case: "hello", value: create(HelloSchema, { self: { id: "u1" }, serverTime: 1234n }) },
    })
    expect(got("hello")[0].serverTime).toBe(1234n)
    expect(got("hello")[0].self.id).toBe("u1")
  })

  it("routes ack with correlated fields and bigint seq", () => {
    const { got, inject } = wireSocket()
    inject({
      requestId: "req-1",
      msg: {
        case: "ack",
        value: create(AckSchema, {
          clientMessageId: "cm-1",
          messageId: "m-1",
          conversationId: "c-1",
          seq: 7n,
        }),
      },
    })
    expect(got("ack")[0]).toEqual({
      requestId: "req-1",
      clientMessageId: "cm-1",
      messageId: "m-1",
      conversationId: "c-1",
      seq: 7n,
    })
  })

  it("routes new messages, updates, deletions, and receipts", () => {
    const { got, inject } = wireSocket()
    const m = makeMessage("m1", 1n)
    inject({ msg: { case: "newMessages", value: create(NewMessagesSchema, { messages: [m] }) } })
    expect(got("messages")[0].messages[0].seq).toBe(1n)

    inject({ msg: { case: "messageUpdated", value: create(MessageUpdatedSchema, { message: m }) } })
    expect(got("messageUpdated")[0].message.id).toBe("m1")

    inject({
      msg: {
        case: "messageDeleted",
        value: create(MessageDeletedSchema, { conversationId: "c-1", messageId: "m1", forEveryone: true }),
      },
    })
    expect(got("messageDeleted")[0]).toEqual({ conversationId: "c-1", messageId: "m1", forEveryone: true })

    inject({
      msg: {
        case: "readReceipt",
        value: create(ReadReceiptSchema, { conversationId: "c-1", userId: "u2", seq: 1n, readAt: 55n }),
      },
    })
    expect(got("readReceipt")[0]).toEqual({ conversationId: "c-1", userId: "u2", seq: 1n, readAt: 55n })
  })

  it("routes typing, presence snapshot/changed, and sync gap", () => {
    const { got, inject } = wireSocket()
    inject({
      msg: { case: "typing", value: create(TypingSchema, { conversationId: "c-1", userId: "u2", isTyping: true }) },
    })
    expect(got("typing")[0]).toEqual({ conversationId: "c-1", userId: "u2", isTyping: true })

    const pres = create(PresenceSchema, { online: true, lastSeenAt: 123n })
    inject({
      msg: {
        case: "presenceSnapshot",
        value: create(PresenceSnapshotSchema, { items: [{ userId: "u2", presence: pres }] }),
      },
    })
    expect(got("presenceSnapshot")[0]).toEqual({ items: [{ userId: "u2", online: true, lastSeenAt: 123n }] })

    inject({
      msg: {
        case: "presenceChanged",
        value: create(PresenceChangedSchema, { userId: "u2", presence: pres }),
      },
    })
    expect(got("presenceChanged")[0]).toEqual({ userId: "u2", online: true, lastSeenAt: 123n })

    inject({
      msg: { case: "syncGap", value: create(SyncGapSchema, { conversationId: "c-1", afterSeq: 3n }) },
    })
    expect(got("syncGap")[0]).toEqual({ conversationId: "c-1", afterSeq: 3n })
  })

  it("routes the empty folder/chat invalidation notices", () => {
    const { got, inject } = wireSocket()
    inject({ msg: { case: "foldersUpdated", value: create(FoldersUpdatedSchema, {}) } })
    expect(got("foldersUpdated")).toHaveLength(1)

    inject({ msg: { case: "chatsUpdated", value: create(ChatsUpdatedSchema, {}) } })
    expect(got("chatsUpdated")).toHaveLength(1)
  })

  it("routes server errors and emits decode errors on garbage frames", () => {
    const { got, inject, ws } = wireSocket()
    inject({
      requestId: "req-2",
      msg: {
        case: "error",
        value: create(ServerErrorSchema, { code: ErrorCode.FORBIDDEN, message: "nope" }),
      },
    })
    expect(got("error")[0]).toEqual({ requestId: "req-2", code: ErrorCode.FORBIDDEN, message: "nope" })

    ws.emit("message", { data: new Uint8Array([1, 2, 3, 4]).buffer })
    expect(got("error")[1]).toMatchObject({ code: "decode", message: "bad frame" })
  })

  it("encodes a sendMessage command into a decodable ClientEnvelope", () => {
    const { socket, ws } = wireSocket()
    socket.sendMessage("c-1", "cm-42", "hello", 3n)
    expect(ws.sent.length).toBeGreaterThan(1)
    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "sendMessage") {
      throw new Error(`expected sendMessage, got ${env.msg?.case}`)
    }
    const send = env.msg.value
    expect(send.conversationId).toBe("c-1")
    expect(send.clientMessageId).toBe("cm-42")
    expect(send.content?.type?.case).toBe("text")
    expect(send.replyToSeq).toBe(3n)
  })

  it("encodes editMessage with the new text content", () => {
    const { socket, ws } = wireSocket()
    socket.editMessage("c-1", "m-1", "revised")
    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "editMessage") {
      throw new Error(`expected editMessage, got ${env.msg?.case}`)
    }
    const edit = env.msg.value
    expect(edit.conversationId).toBe("c-1")
    expect(edit.messageId).toBe("m-1")
    if (edit.content?.type?.case !== "text") {
      throw new Error(`expected text content, got ${edit.content?.type?.case}`)
    }
    expect(edit.content.type.value.text).toBe("revised")
  })

  it("encodes a caption-only media edit carrying just the file id", () => {
    const { socket, ws } = wireSocket()
    socket.editMediaCaption("c-1", "m-2", "file-1", "new caption")
    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "editMessage") {
      throw new Error(`expected editMessage, got ${env.msg?.case}`)
    }
    const edit = env.msg.value
    expect(edit.content?.type?.case).toBe("media")
    const value = (edit.content?.type as { value: { file: { id: string }; caption: string } }).value
    expect(value.file.id).toBe("file-1")
    expect(value.caption).toBe("new caption")
  })

  it("encodes deleteMessage with the for_everyone flag", () => {
    const { socket, ws } = wireSocket()
    socket.deleteMessage("c-1", "m-1", true)
    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "deleteMessage") {
      throw new Error(`expected deleteMessage, got ${env.msg?.case}`)
    }
    const del = env.msg.value
    expect(del.conversationId).toBe("c-1")
    expect(del.messageId).toBe("m-1")
    expect(del.forEveryone).toBe(true)
  })

  it("routes messageReacted with count-only summaries", () => {
    const { got, inject } = wireSocket()
    inject({
      msg: {
        case: "messageReacted",
        value: create(MessageReactedSchema, {
          conversationId: "c-1",
          messageId: "m1",
          reactions: [
            { emoji: "👍", count: 2, mine: false },
            { emoji: "❤️", count: 1, mine: false },
          ],
        }),
      },
    })
    const ev = got("messageReacted")[0]
    expect(ev.conversationId).toBe("c-1")
    expect(ev.messageId).toBe("m1")
    const flat = ev.reactions.map((r: { emoji: string; count: number; mine: boolean }) => ({
      emoji: r.emoji,
      count: r.count,
      mine: r.mine,
    }))
    expect(flat).toEqual([
      { emoji: "👍", count: 2, mine: false },
      { emoji: "❤️", count: 1, mine: false },
    ])
  })

  it("encodes reactMessage with emoji and remove flag", () => {
    const { socket, ws } = wireSocket()
    socket.react("c-1", "m-1", "👍", false)
    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "reactMessage") {
      throw new Error(`expected reactMessage, got ${env.msg?.case}`)
    }
    const react = env.msg.value
    expect(react.conversationId).toBe("c-1")
    expect(react.messageId).toBe("m-1")
    expect(react.emoji).toBe("👍")
    expect(react.remove).toBe(false)

    socket.react("c-1", "m-1", "👍", true)
    const env2 = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env2.msg?.case !== "reactMessage") {
      throw new Error(`expected reactMessage, got ${env2.msg?.case}`)
    }
    expect(env2.msg.value.remove).toBe(true)
  })

  it("encodes sendMessage entities onto the text content", () => {
    const { socket, ws } = wireSocket()
    socket.sendMessage("c-1", "cm-43", "hi @alice **sam**", 0n, [
      { type: EntityType.MENTION, offset: 3, length: 6, userId: "u2" },
      { type: EntityType.BOLD, offset: 10, length: 3 },
    ])
    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "sendMessage") {
      throw new Error(`expected sendMessage, got ${env.msg?.case}`)
    }
    const content = env.msg.value.content
    if (content?.type?.case !== "text") {
      throw new Error(`expected text content, got ${content?.type?.case}`)
    }
    const flat = content.type.value.entities.map((e) => ({
      type: e.type,
      offset: e.offset,
      length: e.length,
      userId: e.userId,
    }))
    expect(flat).toEqual([
      { type: EntityType.MENTION, offset: 3, length: 6, userId: "u2" },
      { type: EntityType.BOLD, offset: 10, length: 3, userId: "" },
    ])
  })

  it("encodes forwardMessage with source conversation and message ids", () => {
    const { socket, ws } = wireSocket()
    socket.forwardMessage("c-9", "cm-50", "c-1", "m-7", 0n)
    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "forwardMessage") {
      throw new Error(`expected forwardMessage, got ${env.msg?.case}`)
    }
    const fwd = env.msg.value
    expect(fwd.conversationId).toBe("c-9")
    expect(fwd.clientMessageId).toBe("cm-50")
    expect(fwd.sourceConversationId).toBe("c-1")
    expect(fwd.sourceMessageId).toBe("m-7")
  })

  it("encodes an inline keyboard into the content oneof, rows intact", () => {
    const { socket, ws } = wireSocket()
    socket.sendInlineKeyboard("c-9", "cm-50", "Pick a lane", [
      [{ text: "Left", callbackData: "go:left" }, { text: "Right", callbackData: "go:right" }],
      [{ text: "Neither", callbackData: "go:none" }],
    ])

    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "sendMessage") throw new Error(`got ${env.msg?.case}`)
    const content = env.msg.value.content
    // The arm, not a text message with a sidecar: if this decoded as `text` the
    // bot's buttons would be silently dropped and the recipient would see a plain
    // message with no way to tell.
    if (content?.type?.case !== "inlineKeyboard") {
      throw new Error(`expected inlineKeyboard, got ${content?.type?.case}`)
    }
    expect(content.type.value.text?.text).toBe("Pick a lane")
    // Row grouping survives the round trip. Flattening here would discard the
    // bot's own layout and render one column of three buttons.
    expect(
      content.type.value.inlineKeyboard.map((r) => r.buttons.map((b) => [b.text, b.callbackData])),
    ).toEqual([
      [["Left", "go:left"], ["Right", "go:right"]],
      [["Neither", "go:none"]],
    ])
    expect(env.msg.value.conversationId).toBe("c-9")
    expect(env.msg.value.clientMessageId).toBe("cm-50")
  })

  it("encodes a gif into its own content arm, not a media one", () => {
    const { socket, ws } = wireSocket()
    socket.sendGif("c-9", "cm-51", create(FileSchema, { id: "f-1", kind: 3 }))

    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "sendMessage") throw new Error(`got ${env.msg?.case}`)
    const content = env.msg.value.content
    // The gif arm specifically. Sending the same bytes as `media` would upload
    // and store fine and then render as a still frame, so this is the assertion
    // that catches the whole class of "it works but it is not a gif" bugs.
    if (content?.type?.case !== "gif") throw new Error(`expected gif, got ${content?.type?.case}`)
    expect(content.type.value.file?.id).toBe("f-1")
    expect(env.msg.value.conversationId).toBe("c-9")
    expect(env.msg.value.clientMessageId).toBe("cm-51")
  })

  it("encodes an empty callback data rather than dropping the button", () => {
    // A button with no payload is invalid server-side, and the server says so.
    // What must not happen is the client quietly omitting the button, which
    // would turn a rejected message into a differently-shaped sent one.
    const { socket, ws } = wireSocket()
    socket.sendInlineKeyboard("c-9", "cm-50", "t", [[{ text: "Label", callbackData: "" }]])

    const env = fromBinary(ClientEnvelopeSchema, new Uint8Array(ws.sent.at(-1)!))
    if (env.msg?.case !== "sendMessage") throw new Error(`got ${env.msg?.case}`)
    const content = env.msg.value.content
    if (content?.type?.case !== "inlineKeyboard") throw new Error(`got ${content?.type?.case}`)
    expect(content.type.value.inlineKeyboard[0]?.buttons).toHaveLength(1)
    expect(content.type.value.inlineKeyboard[0]?.buttons[0]?.callbackData).toBe("")
  })

  it("routes messagePinned broadcasts with and without a stamped message", () => {
    const { got, inject } = wireSocket()
    const m = makeMessage("pin-1", 9n)
    inject({
      msg: {
        case: "messagePinned",
        value: create(MessagePinnedSchema, {
          conversationId: "c-1",
          messageId: "pin-1",
          pinnedBy: "u2",
          at: 1000n,
          message: m,
        }),
      },
    })
    expect(got("messagePinned")[0]).toMatchObject({
      conversationId: "c-1",
      messageId: "pin-1",
      pinnedBy: "u2",
      at: 1000n,
    })
    expect(got("messagePinned")[0].message.id).toBe("pin-1")

    inject({
      msg: {
        case: "messagePinned",
        value: create(MessagePinnedSchema, {
          conversationId: "c-1",
          messageId: "",
          pinnedBy: "u2",
          at: 1001n,
        }),
      },
    })
    expect(got("messagePinned")[1]).toMatchObject({ messageId: "", at: 1001n })
    expect(got("messagePinned")[1].message).toBeUndefined()
  })
})