import { create, fromBinary, toBinary } from "@bufbuild/protobuf"
import {
  ClientEnvelopeSchema,
  ClosePollSchema,
  ContactContentSchema,
  DeleteMessageSchema,
  DeliveredUpToSchema,
  EditMessageSchema,
  EntityType,
  File as FileShape,
  FileSchema,
  ForwardMessageSchema,
  HeartbeatSchema,
  Hello,
  InlineKeyboardContentSchema,
  KeyboardButtonSchema,
  KeyboardRowSchema,
  LocationContentSchema,
  MediaContentSchema,
  Message,
  Poll as PollShape,
  PollContentSchema,
  PresenceSubscribeSchema,
  ReactMessageSchema,
  ReadUpToSchema,
  SendMessageSchema,
  ServerEnvelopeSchema,
  GifContentSchema,
  StickerContentSchema,
  SyncQuerySchema,
  TypingSchema,
  VideoContentSchema,
  VoiceContentSchema,
  VoteMessageSchema,
} from "@bloom/shared"

// BloomSocket — the renderer's transport for bloom.v1. It owns the WebSocket,
// the heartbeat lease, and the decode/routing of every server envelope into
// the typed event surface the UI store subscribes to. It does NOT own the
// access token lifecycle or reconnection policy; RealtimeConnection does.

// The access token rides in the Sec-WebSocket-Protocol subprotocol, never the
// URL. The old ?token= query string was recorded verbatim by every reverse
// proxy and access-log collector on the path; the subprotocol is negotiated on
// the upgrade and does not land in the request line or the log fields most
// formats emit. Must match wsgateway.wsPrefix on the server.
export const WS_AUTH_SUBPROTOCOL = "bloom.auth."

export interface AckEvent {
  requestId: string
  clientMessageId: string
  messageId: string
  conversationId: string
  seq: bigint
}

/** Markdown/spans the composer derived for a text message. Offsets and
 *  lengths are UTF-8 byte ranges the server validates against the text. */
export interface TextEntityInput {
  type: EntityType
  offset: number
  length: number
  url?: string
  userId?: string
}

export interface ServerErrorEvent {
  requestId: string
  code: string
  message: string
}

export interface BloomEvents {
  hello: { self: Hello["self"]; serverTime: Hello["serverTime"] }
  pong: { serverTime: bigint }
  ack: AckEvent
  messages: { messages: Message[] }
  messageUpdated: { message: Message }
  messageDeleted: { conversationId: string; messageId: string; forEveryone: boolean }
  messageReacted: { conversationId: string; messageId: string; reactions: Message["reactions"] }
  pollUpdated: {
    conversationId: string
    messageId: string
    poll: {
      question: string
      options: {
        text: string
        id: number
        votes: number
        mine: boolean
        pct?: number | undefined
      }[]
      closed: boolean
      anonymous: boolean
      totalVotes: bigint
    }
  }
  messagePinned: {
    conversationId: string
    messageId: string
    pinnedBy: string
    at: bigint
    message?: Message
  }
  readReceipt: { conversationId: string; userId: string; seq: bigint; readAt: bigint }
  deliveredReceipt: { conversationId: string; userId: string; seq: bigint }
  typing: { conversationId: string; userId: string; isTyping: boolean }
  presenceChanged: { userId: string; online: boolean; lastSeenAt: bigint }
  presenceSnapshot: { items: { userId: string; online: boolean; lastSeenAt: bigint }[] }
  foldersUpdated: Record<string, never>
  chatsUpdated: Record<string, never>
  syncGap: { conversationId: string; afterSeq: bigint }
  error: ServerErrorEvent
  close: { code?: number; reason?: string }
}

type BloomListener<K extends keyof BloomEvents> = (ev: BloomEvents[K]) => void

export class BloomSocket {
  private ws?: WebSocket
  private keepAlive?: number
  private listeners = new Map<keyof BloomEvents, Set<BloomListener<any>>>()

  constructor(
    private readonly wsURL: string,
    private readonly accessToken: string,
  ) {}

  on<K extends keyof BloomEvents>(kind: K, fn: BloomListener<K>): void {
    let set = this.listeners.get(kind)
    if (!set) {
      set = new Set()
      this.listeners.set(kind, set)
    }
    set.add(fn as any)
  }

  connect(): void {
    const ws = new WebSocket(this.wsURL, [WS_AUTH_SUBPROTOCOL + this.accessToken])
    ws.binaryType = "arraybuffer"
    this.ws = ws

    ws.addEventListener("open", () => {
      this.send({ case: "heartbeat", value: create(HeartbeatSchema, {}) })
      this.clearKeepAlive()
      this.keepAlive = window.setInterval(
        () => this.send({ case: "heartbeat", value: create(HeartbeatSchema, {}) }),
        25_000,
      )
    })
    ws.addEventListener("error", () => {
      this.emit("error", { requestId: "", code: "transport", message: "websocket error" })
    })
    ws.addEventListener("close", (ev) => {
      this.clearKeepAlive()
      this.emit("close", { code: ev.code, reason: ev.reason })
    })
    ws.addEventListener("message", (ev) => {
      try {
        const env = fromBinary(ServerEnvelopeSchema, new Uint8Array(ev.data as ArrayBuffer))
        this.route(env)
      } catch {
        this.emit("error", { requestId: "", code: "decode", message: "bad frame" })
      }
    })
  }

  heartbeat(): void {
    this.send({ case: "heartbeat", value: create(HeartbeatSchema, {}) })
  }

  isOpen(): boolean {
    return this.ws !== undefined && this.ws.readyState === WebSocket.OPEN
  }

  syncQuery(lastSeqs: Map<string, bigint>): void {
    this.send({
      case: "syncQuery",
      value: create(SyncQuerySchema, { lastSeqs: Object.fromEntries(lastSeqs) }),
    })
  }

  sendMessage(
    conversationId: string,
    clientMessageId: string,
    text: string,
    replyToSeq?: bigint,
    entities?: TextEntityInput[],
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: { type: { case: "text", value: { text, entities } } },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendMedia(
    conversationId: string,
    clientMessageId: string,
    file: FileShape,
    caption: string,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "media",
            value: create(MediaContentSchema, { file, caption }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendVideo(
    conversationId: string,
    clientMessageId: string,
    file: FileShape,
    durationMs: number,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "video",
            value: create(VideoContentSchema, { file, durationMs }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendVoice(
    conversationId: string,
    clientMessageId: string,
    file: FileShape,
    durationMs: number,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "voice",
            value: create(VoiceContentSchema, { file, durationMs }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendSticker(
    conversationId: string,
    clientMessageId: string,
    file: FileShape,
    emoji: string,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "sticker",
            value: create(StickerContentSchema, { file, emoji }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendGif(
    conversationId: string,
    clientMessageId: string,
    file: FileShape,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "gif",
            value: create(GifContentSchema, { file }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendLocation(
    conversationId: string,
    clientMessageId: string,
    latitude: number,
    longitude: number,
    name: string,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "location",
            value: create(LocationContentSchema, { latitude, longitude, name }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendContact(
    conversationId: string,
    clientMessageId: string,
    userId: string,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "contact",
            value: create(ContactContentSchema, { userId }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  sendPoll(
    conversationId: string,
    clientMessageId: string,
    poll: PollShape,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "poll",
            value: create(PollContentSchema, {
              poll: { question: poll.question, options: poll.options, anonymous: poll.anonymous },
            }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  /**
   * Send a text message with an inline keyboard attached.
   *
   * The keyboard travels in the same content oneof as the text, in its own arm,
   * so this is one frame and one server-side authorization — not a text message
   * plus a follow-up. The server validates the grid shape (row and button counts,
   * label and callback-data lengths) and rejects the whole message otherwise, so
   * a client cannot ship a keyboard the renderer could not draw.
   */
  sendInlineKeyboard(
    conversationId: string,
    clientMessageId: string,
    text: string,
    rows: { text: string; callbackData: string }[][],
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "sendMessage",
      value: create(SendMessageSchema, {
        conversationId,
        clientMessageId,
        content: {
          type: {
            case: "inlineKeyboard",
            value: create(InlineKeyboardContentSchema, {
              text: { text },
              inlineKeyboard: rows.map((buttons) =>
                create(KeyboardRowSchema, {
                  buttons: buttons.map((b) =>
                    create(KeyboardButtonSchema, { text: b.text, callbackData: b.callbackData }),
                  ),
                }),
              ),
            }),
          },
        },
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  vote(conversationId: string, messageId: string, optionId: number, remove: boolean): void {
    this.send({
      case: "voteMessage",
      value: create(VoteMessageSchema, { conversationId, messageId, optionId, remove }),
    })
  }

  closePoll(conversationId: string, messageId: string): void {
    this.send({
      case: "closePoll",
      value: create(ClosePollSchema, { conversationId, messageId }),
    })
  }

  editMessage(
    conversationId: string,
    messageId: string,
    text: string,
    entities?: TextEntityInput[],
  ): void {
    this.send({
      case: "editMessage",
      value: create(EditMessageSchema, {
        conversationId,
        messageId,
        content: { type: { case: "text", value: { text, entities } } },
      }),
    })
  }

  editMediaCaption(conversationId: string, messageId: string, fileId: string, caption: string): void {
    this.send({
      case: "editMessage",
      value: create(EditMessageSchema, {
        conversationId,
        messageId,
        content: {
          type: {
            case: "media",
            // The server keeps wire File metadata authoritative; only the id
            // is required to prove the reference is unchanged.
            value: create(MediaContentSchema, { file: create(FileSchema, { id: fileId }), caption }),
          },
        },
      }),
    })
  }

  deleteMessage(conversationId: string, messageId: string, forEveryone: boolean): void {
    this.send({
      case: "deleteMessage",
      value: create(DeleteMessageSchema, { conversationId, messageId, forEveryone }),
    })
  }

  react(conversationId: string, messageId: string, emoji: string, remove: boolean): void {
    this.send({
      case: "reactMessage",
      value: create(ReactMessageSchema, { conversationId, messageId, emoji, remove }),
    })
  }

  /**
   * Copies a message from the source conversation into the target one. The
   * server answers with an Ack carrying the new message's id/seq; the copy
   * carries a `forwarded_from` marker pointing back to the original.
   */
  forwardMessage(
    conversationId: string,
    clientMessageId: string,
    sourceConversationId: string,
    sourceMessageId: string,
    replyToSeq?: bigint,
  ): void {
    this.send({
      case: "forwardMessage",
      value: create(ForwardMessageSchema, {
        conversationId,
        clientMessageId,
        sourceConversationId,
        sourceMessageId,
        replyToSeq,
        clientTs: BigInt(Date.now()),
      }),
    })
  }

  readUpTo(conversationId: string, seq: bigint): void {
    this.send({ case: "readUpTo", value: create(ReadUpToSchema, { conversationId, seq }) })
  }

  deliveredUpTo(conversationId: string, seq: bigint): void {
    this.send({ case: "deliveredUpTo", value: create(DeliveredUpToSchema, { conversationId, seq }) })
  }

  typing(conversationId: string, userId: string, isTyping: boolean): void {
    this.send({ case: "typing", value: create(TypingSchema, { conversationId, userId, isTyping }) })
  }

  presenceSubscribe(userIds: string[]): void {
    if (userIds.length === 0) return
    this.send({ case: "presenceSubscribe", value: create(PresenceSubscribeSchema, { userIds }) })
  }

  close(): void {
    this.clearKeepAlive()
    this.ws?.close(1000, "renderer close")
  }

  private send(msg: { case: string; value?: unknown }): void {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return
    const env = create(ClientEnvelopeSchema, { msg: msg as any })
    this.ws.send(toBinary(ClientEnvelopeSchema, env))
  }

  private clearKeepAlive(): void {
    if (this.keepAlive !== undefined) {
      window.clearInterval(this.keepAlive)
      this.keepAlive = undefined
    }
  }

  private route(env: any): void {
    const c = env.msg?.case as string | undefined
    const v = env.msg?.value
    switch (c) {
      case "pong":
        this.emit("pong", { serverTime: v.serverTime })
        break
      case "hello":
        this.emit("hello", { self: v.self, serverTime: v.serverTime })
        break
      case "ack":
        this.emit("ack", {
          requestId: env.requestId ?? "",
          clientMessageId: v.clientMessageId,
          messageId: v.messageId,
          conversationId: v.conversationId,
          seq: v.seq,
        })
        break
      case "newMessages":
        this.emit("messages", { messages: v.messages ?? [] })
        break
      case "messageUpdated":
        this.emit("messageUpdated", { message: v.message })
        break
      case "messageDeleted":
        this.emit("messageDeleted", {
          conversationId: v.conversationId,
          messageId: v.messageId,
          forEveryone: v.forEveryone,
        })
        break
      case "messageReacted":
        this.emit("messageReacted", {
          conversationId: v.conversationId,
          messageId: v.messageId,
          reactions: v.reactions ?? [],
        })
        break
      case "pollUpdated":
        this.emit("pollUpdated", {
          conversationId: v.conversationId,
          messageId: v.messageId,
          poll: v.poll,
        })
        break
      case "messagePinned":
        this.emit("messagePinned", {
          conversationId: v.conversationId,
          messageId: v.messageId,
          pinnedBy: v.pinnedBy,
          at: v.at,
          message: v.message,
        })
        break
      case "readReceipt":
        this.emit("readReceipt", {
          conversationId: v.conversationId,
          userId: v.userId,
          seq: v.seq,
          readAt: v.readAt,
        })
        break
      case "deliveredReceipt":
        this.emit("deliveredReceipt", {
          conversationId: v.conversationId,
          userId: v.userId,
          seq: v.seq,
        })
        break
      case "typing":
        this.emit("typing", {
          conversationId: v.conversationId,
          userId: v.userId,
          isTyping: v.isTyping,
        })
        break
      case "presenceChanged":
        this.emit("presenceChanged", {
          userId: v.userId,
          online: v.presence?.online,
          lastSeenAt: v.presence?.lastSeenAt,
        })
        break
      case "presenceSnapshot":
        this.emit("presenceSnapshot", {
          items: (v.items ?? []).map((it: any) => ({
            userId: it.userId,
            online: it.presence?.online,
            lastSeenAt: it.presence?.lastSeenAt,
          })),
        })
        break
      case "foldersUpdated":
        this.emit("foldersUpdated", {})
        break
      case "chatsUpdated":
        this.emit("chatsUpdated", {})
        break
      case "syncGap":
        this.emit("syncGap", { conversationId: v.conversationId, afterSeq: v.afterSeq })
        break
      case "error":
        this.emit("error", {
          requestId: env.requestId ?? "",
          code: v.code ?? "",
          message: v.message ?? "",
        })
        break
      default:
        this.emit("error", { requestId: "", code: "decode", message: `unhandled envelope: ${c}` })
    }
  }

  private emit<K extends keyof BloomEvents>(kind: K, ev: BloomEvents[K]): void {
    this.listeners.get(kind)?.forEach((fn) => fn(ev))
  }
}