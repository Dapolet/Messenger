import * as api from "./api"
import { File as FileShape } from "@morse/shared"
import { MorseSocket } from "./morse"
import {
  chats,
  chatsStore,
  conn,
  connStore,
  conversation,
  messagesStore,
  presence,
  typing,
} from "./stores"

// RealtimeConnection — owns the single WebSocket, keeps it alive with
// exponential backoff, and funnels every morse.v1 envelope into the stores.

const WS_URL = import.meta.env.VITE_WS_URL ?? "ws://localhost:8080/v1/ws"

let socket: MorseSocket | undefined
let manualStop = true
let backoffMs = 1000
let reconnectTimer: number | undefined
let selfId = ""

export function isRealtimeOpen(): boolean {
  return connStore.get().phase === "online"
}

export function startRealtime(): void {
  manualStop = false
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
  const s = new MorseSocket(WS_URL, token)
  socket = s
  wire(s)
  s.connect()
}

function wire(s: MorseSocket): void {
  s.on("hello", ({ self }) => {
    if (!self) return
    selfId = self.id
    conn.set("online")
    backoffMs = 1000
    sendSyncQuery()
    subscribePeerPresence()
  })

  s.on("pong", () => {
    /* heartbeat permits the server presence lease */
  })

  s.on("messages", ({ messages }) => {
    const active = messagesStore.get()
    for (const m of messages) {
      const isSelf = m.senderId === selfId
      if (isSelf && m.clientMessageId) {
        conversation.applyServer([m])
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
      }
    }
  })

  s.on("ack", ({ clientMessageId, messageId, conversationId, seq }) => {
    if (messagesStore.get().chatId === conversationId) {
      conversation.ack(clientMessageId, messageId, seq)
      sendRead(conversationId, seq)
      chats.reduceUnread(conversationId, seq)
    }
  })

  s.on("messageUpdated", ({ message }) => {
    conversation.update(message)
    const cur = chatsStore.get()
    const item = cur.items.find((i) => i.id === message.conversationId)
    if (item && item.lastMessage?.id === message.id) {
      chats.upsert({ ...item, lastMessage: message })
    }
  })

  s.on("messageDeleted", ({ conversationId, messageId }) => {
    const cur = chatsStore.get()
    const item = cur.items.find((i) => i.id === conversationId)
    if (item?.lastMessage?.id === messageId) {
      chats.patch(conversationId, { lastMessage: undefined })
    }
    conversation.remove(conversationId, messageId)
  })

  s.on("messageReacted", ({ conversationId, messageId, reactions }) => {
    conversation.reacted(conversationId, messageId, reactions)
  })

  s.on("readReceipt", ({ conversationId, userId, seq }) => {
    if (userId === selfId) return
    conversation.receipt("read", seq)
    chats.setReceipt(conversationId, seq, true)
  })

  s.on("deliveredReceipt", ({ conversationId, userId, seq }) => {
    if (userId === selfId) return
    conversation.receipt("delivered", seq)
    chats.setReceipt(conversationId, seq, false)
  })

  s.on("typing", ({ userId, isTyping }) => {
    if (userId === selfId) return
    typing.set(userId, isTyping)
  })

  s.on("presenceChanged", ({ userId, online, lastSeenAt }) => {
    presence.set(userId, { online, lastSeenAt })
  })

  s.on("presenceSnapshot", ({ items }) => {
    presence.snapshot(items)
  })

  s.on("syncGap", ({ conversationId, afterSeq }) => {
    void fetchGap(conversationId, afterSeq)
  })

  s.on("error", ({ code }) => {
    if (code === "UNAUTHORIZED" || code === "ERROR_CODE_UNAUTHORIZED") {
      // Access token invalid — force a refresh on next reconnect.
      void api.refreshTokens()
    }
  })

  s.on("close", () => {
    conn.set("offline")
    if (manualStop) return
    scheduleReconnect()
  })
}

function scheduleReconnect(): void {
  if (reconnectTimer !== undefined) return
  reconnectTimer = window.setTimeout(() => {
    reconnectTimer = undefined
    // Rotate the access token on an auth-triggered drop; otherwise best-effort.
    void api.refreshTokens().then(() => {
      if (!manualStop) connect()
    })
  }, backoffMs)
  backoffMs = Math.min(backoffMs * 2, 15_000)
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
  const page = await api.chatDifference(conversationId, afterSeq)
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
    const last = page.messages.at(-1)
    if (last) {
      chats.onIncoming(conversationId, last, active.chatId === conversationId)
    }
  }
}

// ---- privileged sends (used by the UI) -----------------------------------

export function sendText(
  chatId: string,
  text: string,
  clientMessageId: string,
  replyToSeq?: bigint,
): boolean {
  if (!socket || !selfId) return false
  socket.sendMessage(chatId, clientMessageId, text, replyToSeq)
  return true
}

export function sendMedia(
  chatId: string,
  clientMessageId: string,
  file: FileShape,
  caption = "",
  replyToSeq?: bigint,
): boolean {
  if (!socket || !selfId) return false
  socket.sendMedia(chatId, clientMessageId, file, caption, replyToSeq)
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

export function editText(chatId: string, messageId: string, text: string): void {
  socket?.editMessage(chatId, messageId, text)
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