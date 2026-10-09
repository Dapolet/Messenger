import { create } from "@bufbuild/protobuf"
import * as api from "./api"
import * as cache from "./offline"
import * as desktop from "./desktop"
import {
  File as FileShape,
  type Message,
  type Poll,
  PollOptionSchema,
  PollSchema,
} from "@bloom/shared"
import { BloomSocket } from "./bloom"
import type { TextEntityInput } from "./bloom"
import {
  chats,
  chatsStore,
  conn,
  connStore,
  conversation,
  folders,
  messagesStore,
  presence,
  typing,
} from "./stores"
import { displayName, isMutedUntil, msgExcerpt, uuid } from "./ui/helpers"

// RealtimeConnection — owns the single WebSocket, keeps it alive with
// exponential backoff, and funnels every bloom.v1 envelope into the stores.

const WS_URL = import.meta.env.VITE_WS_URL ?? "ws://localhost:8080/v1/ws"

let socket: BloomSocket | undefined
let manualStop = true
let backoffMs = 1000
let reconnectTimer: number | undefined
let selfId = ""
// Set when the server drops the socket because our conversation membership
// changed. The next successful connect must refetch the chat list rather than
// trust what we had before the drop.
let membershipStale = false

/**
 * Close code the server sends when it revokes a socket's conversation
 * membership. Must match wsgateway.ChatIDsRevoked; 4003 sits in the
 * application-private range (4000-4999).
 */
const MEMBERSHIP_REVOKED = 4003

export function isRealtimeOpen(): boolean {
  return connStore.get().phase === "online"
}

export function startRealtime(): void {
  // Idempotent. A second call used to abandon the first socket still open and
  // connect again, leaving two live sockets: each would send its own delivered
  // receipt for the same message, and each kept its own backoff state, so one
  // healthy connection could mask a dead one. Not reachable from App.tsx today,
  // which pairs every start with a cleanup stop, but it is one careless new call
  // site away -- and a guard is cheaper than that.
  if (socket !== undefined || reconnectTimer !== undefined) return
  manualStop = false
  registerNotificationReplies()
  connect()
}

export function stopRealtime(): void {
  manualStop = true
  if (reconnectTimer !== undefined) {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = undefined
  }
  socket?.close()
  socket = undefined
  selfId = ""
  conn.set("offline")
}

function connect(): void {
  if (manualStop) return
  const token = api.getAccessToken()
  if (!token) {
    conn.set("offline")
    return
  }
  conn.set("connecting")
  const s = new BloomSocket(WS_URL, token)
  socket = s
  wire(s)
  s.connect()
}

function wire(s: BloomSocket): void {
  s.on("hello", ({ self }) => {
    if (socket !== s || manualStop) return
    if (!self) return
    selfId = self.id
    conn.set("online")
    backoffMs = 1000
    if (membershipStale) {
      // Our membership changed while we were disconnected. Drop the cached
      // list and refetch so removed conversations disappear immediately
      // instead of lingering until some other event happens to trigger a load.
      membershipStale = false
      void chats.reload().catch(() => undefined)
    }
    sendSyncQuery()
    subscribePeerPresence()
    // Replay anything the user sent while we were away/offline. The server
    // deduplicates by client_message_id, so replays are idempotent.
    void flushOutbox()
  })

  s.on("pong", () => {
    if (socket !== s || manualStop) return
    /* heartbeat permits the server presence lease */
  })

  s.on("messages", ({ messages }) => {
    if (socket !== s || manualStop) return
    const active = messagesStore.get()
    for (const m of messages) {
      void cache.cacheMessages(m.conversationId, [m])
      const isSelf = m.senderId === selfId
      if (isSelf && m.clientMessageId) {
        conversation.applyServer([m])
        void cache.removeOutbox(m.clientMessageId)
        continue
      }
      const isActiveChat = active.chatId === m.conversationId
      conversation.applyServer([m])
      chats.onIncoming(m.conversationId, m, isActiveChat)
      // Auto-ingest: tell the peer which device has ingested up to here.
      sendDelivered(m.conversationId, m.seq)
      if (isActiveChat) {
        sendRead(m.conversationId, m.seq)
        chats.reduceUnread(m.conversationId, m.seq)
      } else {
        maybeNotify(m)
      }
    }
  })

  s.on("ack", ({ clientMessageId, messageId, conversationId, seq }) => {
    if (socket !== s || manualStop) return
    void cache.removeOutbox(clientMessageId)
    if (messagesStore.get().chatId === conversationId) {
      conversation.ack(clientMessageId, messageId, seq)
      sendRead(conversationId, seq)
      chats.reduceUnread(conversationId, seq)
    }
  })

  s.on("messageUpdated", ({ message }) => {
    if (socket !== s || manualStop) return
    conversation.update(message)
    void cache.cacheMessages(message.conversationId, [message])
    const cur = chatsStore.get()
    const item = cur.items.find((i) => i.id === message.conversationId)
    if (item && item.lastMessage?.id === message.id) {
      chats.upsert({ ...item, lastMessage: message })
    }
  })

  s.on("messageDeleted", ({ conversationId, messageId }) => {
    if (socket !== s || manualStop) return
    const cur = chatsStore.get()
    const item = cur.items.find((i) => i.id === conversationId)
    if (item?.lastMessage?.id === messageId) {
      chats.patch(conversationId, { lastMessage: undefined })
    }
    conversation.remove(conversationId, messageId)
    void cache.removeMessage(conversationId, messageId)
  })

  s.on("messageReacted", ({ conversationId, messageId, reactions }) => {
    if (socket !== s || manualStop) return
    conversation.reacted(conversationId, messageId, reactions)
  })

  s.on("pollUpdated", ({ conversationId, messageId, poll }) => {
    if (socket !== s || manualStop) return
    conversation.pollUpdated(conversationId, messageId, poll)
  })

  s.on("messagePinned", ({ conversationId, messageId, message }) => {
    if (socket !== s || manualStop) return
    if (messagesStore.get().chatId !== conversationId) return
    if (messageId === "") {
      conversation.setPinned(undefined)
      return
    }
    // Prefer the live list item (reactions/edits stay fresh) over the stamped
    // copy shipped with the broadcast when we already have it loaded.
    const cur = messagesStore.get()
    const seen = cur.items.find((i) => i.msg.id === messageId)?.msg
    conversation.setPinned(seen ?? message)
  })

  s.on("readReceipt", ({ conversationId, userId, seq }) => {
    if (socket !== s || manualStop) return
    if (userId === selfId) return
    conversation.receipt("read", seq)
    chats.setReceipt(conversationId, seq, true)
  })

  s.on("deliveredReceipt", ({ conversationId, userId, seq }) => {
    if (socket !== s || manualStop) return
    if (userId === selfId) return
    conversation.receipt("delivered", seq)
    chats.setReceipt(conversationId, seq, false)
  })

  s.on("typing", ({ userId, isTyping }) => {
    if (socket !== s || manualStop) return
    if (userId === selfId) return
    typing.set(userId, isTyping)
  })

  s.on("presenceChanged", ({ userId, online, lastSeenAt }) => {
    if (socket !== s || manualStop) return
    presence.set(userId, { online, lastSeenAt })
  })

  s.on("presenceSnapshot", ({ items }) => {
    if (socket !== s || manualStop) return
    presence.snapshot(items)
  })

  s.on("foldersUpdated", () => {
    if (socket !== s || manualStop) return
    // Folders carry no payload: refetch for the authoritative list so the tab
    // bar matches after a change on another device.
    void folders.load()
  })

  s.on("chatsUpdated", () => {
    if (socket !== s || manualStop) return
    // Likewise for the chat list: a chat (e.g. Saved Messages) appeared or
    // vanished on another device, so refetch instead of guessing the delta.
    void chats.load()
  })

  s.on("syncGap", ({ conversationId, afterSeq }) => {
    if (socket !== s || manualStop) return
    void fetchGap(conversationId, afterSeq)
  })

  s.on("error", ({ code }) => {
    if (socket !== s || manualStop) return
    if (code === "UNAUTHORIZED" || code === "ERROR_CODE_UNAUTHORIZED") {
      // Access token invalid — force a refresh on next reconnect.
      void api.refreshTokens()
    }
  })

  s.on("close", ({ code }) => {
    if (socket !== s || manualStop) return
    // Persist any coalesced rows while we still can.
    cache.flush()
    conn.set("offline")
    if (code === MEMBERSHIP_REVOKED) {
      // The server closed us because our conversation membership changed, so
      // the cached chat list may contain conversations we can no longer see.
      // Refetch before reconnecting rather than resuming against a stale list.
      membershipStale = true
    }
    if (manualStop) return
    scheduleReconnect()
  })
}

function scheduleReconnect(): void {
  if (reconnectTimer !== undefined) return
  reconnectTimer = window.setTimeout(() => {
    reconnectTimer = undefined
    // Rotate the access token on an auth-triggered drop; otherwise best-effort.
    const source = socket
    void api.refreshTokens().then(() => {
      if (!manualStop && socket === source) connect()
    })
  }, backoffMs)
  backoffMs = Math.min(backoffMs * 2, 15_000)
}

// ---- native desktop notifications -----------------------------------------

/** Fires a native notification for an incoming message the user isn't looking at. */
function maybeNotify(m: Message): void {
  const item = chatsStore.get().items.find((i) => i.id === m.conversationId)
  if (item && isMutedUntil(item.mutedUntil)) return
  const title = displayName(item?.peer)
  desktop.notify({
    title: title === "Unknown" ? item?.title || "Bloom" : title,
    body: msgExcerpt(m),
    chatId: m.conversationId,
    tag: m.conversationId,
    silent: false,
  })
}

let replyRegistered = false

/**
 * Wires macOS inline-reply notifications once. The reply is queued as a local
 * message (persisting an outbox row) when its conversation is open, and always
 * routed over the socket — the client_message_id dedupes on the server.
 */
function registerNotificationReplies(): void {
  if (replyRegistered) return
  if (!desktop.onNotificationReply) return
  replyRegistered = true
  desktop.onNotificationReply((reply) => {
    const cmid = uuid()
    chats.clearUnread(reply.chatId)
    if (messagesStore.get().chatId === reply.chatId) {
      conversation.enqueueLocal(reply.text, cmid, selfId)
    }
    sendText(reply.chatId, reply.text, cmid)
  })
}

function sendSyncQuery(): void {
  if (!socket) return
  const cursors = new Map<string, bigint>()
  for (const item of chatsStore.get().items) {
    cursors.set(item.id, item.lastSeq)
  }
  socket.syncQuery(cursors)
}

export function subscribePeerPresence(): void {
  const peers = chatsStore
    .get()
    .items.map((i) => i.peer?.id)
    .filter((id): id is string => Boolean(id))
  socket?.presenceSubscribe(peers)
}

async function fetchGap(conversationId: string, afterSeq: bigint): Promise<void> {
  const source = socket
  const page = await api.chatDifference(conversationId, afterSeq)
  if (manualStop || socket !== source) return
  const active = messagesStore.get()
  if (active.chatId === conversationId) {
    conversation.applyServer(page.messages)
    const newest = page.messages.reduce((acc, m) => (m.seq > acc ? m.seq : acc), afterSeq)
    if (newest >= afterSeq) {
      sendRead(conversationId, newest)
      chats.reduceUnread(conversationId, newest)
    }
  }
  if (page.messages.length > 0) {
    void cache.cacheMessages(conversationId, page.messages)
    const last = page.messages.at(-1)
    if (last) {
      chats.onIncoming(conversationId, last, active.chatId === conversationId)
    }
  }
}

// ---- privileged sends (used by the UI) -----------------------------------

// Replay the persistent outbox over the live socket. Dedupe is guaranteed by
// the server's client_message_id handling, so re-sending an acked-but-not-
// yet-removed row is safe.
export async function flushOutbox(): Promise<void> {
  if (!socket?.isOpen() || !selfId) return
  const source = socket
  const account = selfId
  const rows = await cache.listOutbox()
  if (manualStop || socket !== source || selfId !== account) return
  for (const row of rows) {
    try {
      if (row.kind === "text") {
        socket.sendMessage(row.chatId, row.clientMessageId, row.text ?? "", row.replyToSeq, row.entities)
      } else if (row.kind === "forward" && row.sourceChatId && row.sourceMessageId) {
        socket.forwardMessage(
          row.chatId,
          row.clientMessageId,
          row.sourceChatId,
          row.sourceMessageId,
          row.replyToSeq,
        )
      } else if (row.kind === "gif" && row.file) {
        socket.sendGif(row.chatId, row.clientMessageId, row.file, row.replyToSeq)
      } else if (row.kind === "video" && row.file) {
        socket.sendVideo(row.chatId, row.clientMessageId, row.file, row.durationMs ?? 0, row.replyToSeq)
      } else if (row.kind === "voice" && row.file) {
        socket.sendVoice(row.chatId, row.clientMessageId, row.file, row.durationMs ?? 0, row.replyToSeq)
      } else if (row.kind === "sticker" && row.file) {
        socket.sendSticker(row.chatId, row.clientMessageId, row.file, row.emoji ?? "", row.replyToSeq)
      } else if (row.kind === "location" && row.latitude !== undefined && row.longitude !== undefined) {
        socket.sendLocation(row.chatId, row.clientMessageId, row.latitude, row.longitude, row.locationName ?? "", row.replyToSeq)
      } else if (row.kind === "contact" && row.userId) {
        socket.sendContact(row.chatId, row.clientMessageId, row.userId, row.replyToSeq)
      } else if (row.kind === "poll" && row.poll) {
        socket.sendPoll(
          row.chatId,
          row.clientMessageId,
          create(PollSchema, {
            question: row.poll.question,
            options: row.poll.options.map((o) => create(PollOptionSchema, o)),
            closed: false,
            anonymous: row.poll.anonymous,
            totalVotes: 0n,
          }),
          row.replyToSeq,
        )
      } else if (row.file) {
        socket.sendMedia(row.chatId, row.clientMessageId, row.file, row.caption ?? "", row.replyToSeq)
      }
    } catch {
      /* keep the row for the next flush */
    }
  }
}

export function sendText(
  chatId: string,
  text: string,
  clientMessageId: string,
  replyToSeq?: bigint,
  entities?: TextEntityInput[],
): boolean {
  if (!selfId) return false
  // If the socket isn't open yet the optimistic bubble stays "sending" and the
  // outbox (row persisted by conversation.enqueueLocal) flushes on hello.
  if (socket?.isOpen()) socket.sendMessage(chatId, clientMessageId, text, replyToSeq, entities)
  return true
}

export function sendMedia(
  chatId: string,
  clientMessageId: string,
  file: FileShape,
  caption = "",
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendMedia(chatId, clientMessageId, file, caption, replyToSeq)
  return true
}

export function sendVideo(
  chatId: string,
  clientMessageId: string,
  file: FileShape,
  durationMs: number,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendVideo(chatId, clientMessageId, file, durationMs, replyToSeq)
  return true
}

export function sendVoice(
  chatId: string,
  clientMessageId: string,
  file: FileShape,
  durationMs: number,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendVoice(chatId, clientMessageId, file, durationMs, replyToSeq)
  return true
}

export function sendSticker(
  chatId: string,
  clientMessageId: string,
  file: FileShape,
  emoji: string,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendSticker(chatId, clientMessageId, file, emoji, replyToSeq)
  return true
}

export function sendGif(
  chatId: string,
  clientMessageId: string,
  file: FileShape,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendGif(chatId, clientMessageId, file, replyToSeq)
  return true
}

export function sendLocation(
  chatId: string,
  clientMessageId: string,
  latitude: number,
  longitude: number,
  name: string,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendLocation(chatId, clientMessageId, latitude, longitude, name, replyToSeq)
  return true
}

export function sendContact(
  chatId: string,
  clientMessageId: string,
  userId: string,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendContact(chatId, clientMessageId, userId, replyToSeq)
  return true
}

export function sendPoll(
  chatId: string,
  clientMessageId: string,
  poll: Poll,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendPoll(chatId, clientMessageId, poll, replyToSeq)
  return true
}

/**
 * Send a text message with an inline keyboard attached.
 *
 * Not a bot-only path: any member can post one, which is what makes a keyboard
 * preview possible from a bot-management screen and what lets a future client
 * action be a callback rather than a bespoke endpoint. Returns false when the
 * socket is closed, so the caller can fall back to the outbox or tell the user.
 */
export function sendInlineKeyboard(
  chatId: string,
  clientMessageId: string,
  text: string,
  rows: { text: string; callbackData: string }[][],
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.sendInlineKeyboard(chatId, clientMessageId, text, rows, replyToSeq)
  return true
}

export function sendVote(
  chatId: string,
  messageId: string,
  optionId: number,
  remove: boolean,
): void {
  if (!selfId) return
  socket?.vote(chatId, messageId, optionId, remove)
}

export function sendClosePoll(chatId: string, messageId: string): void {
  if (!selfId) return
  socket?.closePoll(chatId, messageId)
}

/**
 * Forwards a message from another conversation into this one. The caller
 * persists an outbox row (enqueueForward / cache.enqueueOutbox) so a drop
 * replays on the next hello; the server dedupes by client_message_id.
 */
export function sendForward(
  chatId: string,
  clientMessageId: string,
  sourceChatId: string,
  sourceMessageId: string,
  replyToSeq?: bigint,
): boolean {
  if (!selfId) return false
  if (socket?.isOpen()) socket.forwardMessage(chatId, clientMessageId, sourceChatId, sourceMessageId, replyToSeq)
  return true
}

export function sendRead(chatId: string, seq: bigint): void {
  socket?.readUpTo(chatId, seq)
}

export function sendDelivered(chatId: string, seq: bigint): void {
  socket?.deliveredUpTo(chatId, seq)
}

export function sendTyping(chatId: string, isTyping: boolean): void {
  if (!selfId) return
  socket?.typing(chatId, selfId, isTyping)
}

export function sendReact(chatId: string, messageId: string, emoji: string, remove: boolean): void {
  socket?.react(chatId, messageId, emoji, remove)
}

export function editText(
  chatId: string,
  messageId: string,
  text: string,
  entities?: TextEntityInput[],
): void {
  socket?.editMessage(chatId, messageId, text, entities)
}

export function editMediaCaption(chatId: string, messageId: string, fileId: string, caption: string): void {
  socket?.editMediaCaption(chatId, messageId, fileId, caption)
}

export function deleteMessage(chatId: string, messageId: string, forEveryone: boolean): void {
  socket?.deleteMessage(chatId, messageId, forEveryone)
}

export function subscribePresence(userIds: string[]): void {
  if (userIds.length === 0) return
  socket?.presenceSubscribe(userIds)
}