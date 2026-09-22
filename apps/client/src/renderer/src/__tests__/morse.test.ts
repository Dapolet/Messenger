import { create, fromBinary, toBinary } from "@bufbuild/protobuf"
import {
  AckSchema,
  ClientEnvelopeSchema,
  ErrorCode,
  HelloSchema,
  MessageDeletedSchema,
  MessageKind,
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
} from "@morse/shared"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { MorseSocket } from "../morse"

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
  "hello", "pong", "ack", "messages", "messageUpdated", "messageDeleted", "readReceipt",
  "deliveredReceipt", "typing", "presenceChanged", "presenceSnapshot", "syncGap", "error",
  "close",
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
  const socket = new MorseSocket("ws://test", "tok")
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

describe("MorseSocket envelope routing", () => {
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
})