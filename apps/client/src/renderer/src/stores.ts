import { create } from "@bufbuild/protobuf"
import { useSyncExternalStore } from "react"
import {
  File as FileShape,
  MediaContentSchema,
  MediaKind,
  MessageKind,
  MessageSchema,
  Message as MessageShape,
  ReactionSchema,
  User,
} from "@morse/shared"
import * as api from "./api"

// Tiny external-store primitives shared by the whole UI. Stores are plain
// singletons mutated through actions; components subscribe with useStore().

export type Store<T> = {
  get: () => T
  set: (next: T | ((prev: T) => T)) => void
  subscribe: (listener: () => void) => () => void
}

function createStore<T>(init: T): Store<T> {
  let state = init
  const listeners = new Set<() => void>()
  return {
    get: () => state,
    set(next) {
      const applied =
        typeof next === "function" ? (next as (prev: T) => T)(state) : next
      if (applied === state) return
      state = applied
      listeners.forEach((l) => l())
    },
    subscribe(listener) {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
  }
}

export function useStore<T>(store: Store<T>): T {
  return useSyncExternalStore(store.subscribe, store.get)
}

// ---------------------------------------------------------------------------
// session
// ---------------------------------------------------------------------------

type SessionPhase = "loading" | "anon" | "ready"

interface SessionState {
  phase: SessionPhase
  user?: User
}

export const sessionStore = createStore<SessionState>({ phase: "loading" })

export const session = {
  async restore(): Promise<void> {
    try {
      const user = await api.restoreSession()
      sessionStore.set(user ? { phase: "ready", user } : { phase: "anon" })
    } catch (err) {
      console.error("session restore failed", err)
      api.clearTokens()
      sessionStore.set({ phase: "anon" })
    }
  },
  async login(destination: string, code: string): Promise<User> {
    const { user } = await api.verifyCode(destination, code)
    sessionStore.set({ phase: "ready", user })
    return user
  },
  logout(): void {
    api.clearTokens()
    sessionStore.set({ phase: "anon" })
  },
  patch(user: User): void {
    const cur = sessionStore.get()
    sessionStore.set({ ...cur, user: { ...cur.user, ...user } })
  },
}

// ---------------------------------------------------------------------------
// chats
// ---------------------------------------------------------------------------

export interface ChatItem extends api.ChatDTO {}

interface ChatsState {
  items: ChatItem[]
  loaded: boolean
  loading: boolean
  error?: string
  search: User[]
  searching: boolean
  searchQuery: string
}

export const chatsStore = createStore<ChatsState>({
  items: [],
  loaded: false,
  loading: false,
  search: [],
  searching: false,
  searchQuery: "",
})

function sortChats(items: ChatItem[]): ChatItem[] {
  return [...items].sort((a, b) => {
    if (a.isPinned !== b.isPinned) return a.isPinned ? -1 : 1
    return a.lastSeq < b.lastSeq ? 1 : a.lastSeq > b.lastSeq ? -1 : 0
  })
}

export const chats = {
  async load(): Promise<void> {
    chatsStore.set({ ...chatsStore.get(), loading: true, error: undefined })
    try {
      const items = sortChats(await api.listChats())
      chatsStore.set({ ...chatsStore.get(), items, loaded: true, loading: false })
    } catch (err) {
      chatsStore.set({
        ...chatsStore.get(),
        loading: false,
        error: err instanceof Error ? err.message : "failed to load chats",
      })
    }
  },
  setActive(id: string | undefined): void {
    const cur = chatsStore.get()
    chatsStore.set({ ...cur, items: cur.items.map((i) => ({ ...i })) })
    void id
  },
  upsert(dto: api.ChatDTO): void {
    const cur = chatsStore.get()
    const items = sortChats([
      dto,
      ...cur.items.filter((i) => i.id !== dto.id),
    ])
    chatsStore.set({ ...cur, items })
  },
  patch(id: string, part: Partial<api.ChatDTO>): void {
    const cur = chatsStore.get()
    const items = cur.items.map((i) => (i.id === id ? { ...i, ...part } : i))
    chatsStore.set({ ...cur, items: sortChats(items) })
  },
  onIncoming(chatId: string, msg: MessageShape, active: boolean): void {
    const cur = chatsStore.get()
    const items = cur.items.map((i) => {
      if (i.id !== chatId) return i
      const newer = msg.seq > i.lastSeq
      return {
        ...i,
        lastSeq: newer ? msg.seq : i.lastSeq,
        lastMessage: msg,
        lastMessageAt: msg.createdAt ? new Date(Number(msg.createdAt)) : i.lastMessageAt,
        unreadCount: active ? 0n : newer ? i.unreadCount + 1n : i.unreadCount,
        readSeq: active && msg.seq > i.readSeq ? msg.seq : i.readSeq,
      }
    })
    chatsStore.set({ ...cur, items: sortChats(items) })
  },
  reduceUnread(chatId: string, seq: bigint): void {
    const cur = chatsStore.get()
    chatsStore.set({
      ...cur,
      items: cur.items.map((i) =>
        i.id === chatId
          ? { ...i, unreadCount: 0n, readSeq: seq > i.readSeq ? seq : i.readSeq }
          : i,
      ),
    })
  },
  setReceipt(chatId: string, seq: bigint, read: boolean): void {
    const cur = chatsStore.get()
    chatsStore.set({
      ...cur,
      items: cur.items.map((i) =>
        i.id === chatId
          ? read
            ? { ...i, readSeq: seq > i.readSeq ? seq : i.readSeq }
            : { ...i, deliveredSeq: seq > i.deliveredSeq ? seq : i.deliveredSeq }
          : i,
      ),
    })
  },
  async search(q: string): Promise<void> {
    const cur = chatsStore.get()
    if (q === cur.searchQuery && cur.searching) return
    chatsStore.set({ ...cur, searching: true, searchQuery: q })
    try {
      const search = await api.searchUsers(q)
      chatsStore.set({ ...chatsStore.get(), search, searching: false })
    } catch {
      chatsStore.set({ ...chatsStore.get(), search: [], searching: false })
    }
  },
  async startDirect(userId: string): Promise<ChatItem | undefined> {
    const dto = await api.startDirect(userId)
    chats.upsert(dto)
    chatsStore.set({ ...chatsStore.get(), search: [], searchQuery: "" })
    return dto
  },
  pin(chatId: string, pinned: boolean): void {
    chats.patch(chatId, { isPinned: pinned })
  },
  archive(chatId: string, archived: boolean): void {
    chats.patch(chatId, { isArchived: archived })
  },
  clearSearch(): void {
    chatsStore.set({ ...chatsStore.get(), search: [], searchQuery: "" })
  },
}

// ---------------------------------------------------------------------------
// conversation (active chat message list)
// ---------------------------------------------------------------------------

type SendStatus = "sending" | "failed"

export interface ViewMessage {
  msg: MessageShape
  optimistic?: boolean
  sendStatus?: SendStatus
  order: number
  delivered?: boolean
  read?: boolean
}

interface MessagesState {
  chatId?: string
  selfId?: string
  items: ViewMessage[]
  watermark: bigint
  loading: boolean
  loadingOlder: boolean
  hasMore: boolean
  peerDeliveredSeq: bigint
  peerReadSeq: bigint
  error?: string
}

const MAX_UINT64 = 18446744073709551615n

export const messagesStore = createStore<MessagesState>({
  items: [],
  watermark: 0n,
  loading: false,
  loadingOlder: false,
  hasMore: true,
  peerDeliveredSeq: 0n,
  peerReadSeq: 0n,
})

// Client-local record of the emoji the current user holds per message.
// Broadcasts arrive mine-less (counts only); this stamps mine back onto the
// summary and survives until this device reloads. Persisted per-observer mine
// comes from the server on page fetch.
const myReactions = new Map<string, string>()

let orderCounter = 0

function sortMessages(items: ViewMessage[]): ViewMessage[] {
  return [...items].sort((a, b) => {
    const aHas = a.msg.seq > 0n
    const bHas = b.msg.seq > 0n
    if (aHas && bHas) return a.msg.seq < b.msg.seq ? -1 : a.msg.seq > b.msg.seq ? 1 : 0
    if (aHas) return -1
    if (bHas) return 1
    return a.order - b.order
  })
}

function bigIntMin(a: bigint, b: bigint): bigint {
  return a < b ? a : b
}

export const conversation = {
  async open(chatId: string, selfId: string): Promise<void> {
    messagesStore.set({
      chatId,
      selfId,
      items: [],
      watermark: 0n,
      loading: true,
      loadingOlder: false,
      hasMore: true,
      peerDeliveredSeq: 0n,
      peerReadSeq: 0n,
      error: undefined,
    })
    chats.setActive(chatId)
    try {
      const page = await api.chatMessages(chatId, MAX_UINT64, 50)
      messagesStore.set((cur) => ({
        ...cur,
        items: sortMessages(page.messages.map((m) => ({ msg: m, order: orderCounter++ }))),
        watermark: page.watermark,
        loading: false,
        hasMore: page.messages.length === 50,
      }))
    } catch (err) {
      messagesStore.set({
        ...messagesStore.get(),
        loading: false,
        error: err instanceof Error ? err.message : "failed to load messages",
      })
    }
  },
  async openAt(chatId: string, selfId: string, seq: bigint): Promise<void> {
    messagesStore.set({
      chatId,
      selfId,
      items: [],
      watermark: 0n,
      loading: true,
      loadingOlder: false,
      hasMore: true,
      peerDeliveredSeq: 0n,
      peerReadSeq: 0n,
      error: undefined,
    })
    chats.setActive(chatId)
    try {
      const page = await api.chatMessages(chatId, seq + 1n, 50)
      messagesStore.set((cur) => ({
        ...cur,
        items: sortMessages(page.messages.map((m) => ({ msg: m, order: orderCounter++ }))),
        watermark: page.watermark,
        loading: false,
        hasMore: page.messages.length === 50,
      }))
    } catch (err) {
      messagesStore.set({
        ...messagesStore.get(),
        loading: false,
        error: err instanceof Error ? err.message : "failed to load messages",
      })
    }
  },
  clear(): void {
    messagesStore.set({
      items: [],
      watermark: 0n,
      loading: false,
      loadingOlder: false,
      hasMore: true,
      peerDeliveredSeq: 0n,
      peerReadSeq: 0n,
      error: undefined,
    })
  },
  async loadOlder(): Promise<void> {
    const cur = messagesStore.get()
    if (!cur.chatId || cur.loadingOlder || cur.loading) return
    const before = cur.items.reduce((acc, i) => (i.msg.seq > 0n ? bigIntMin(acc, i.msg.seq) : acc), MAX_UINT64)
    if (before <= 1n) {
      messagesStore.set({ ...cur, hasMore: false })
      return
    }
    messagesStore.set({ ...cur, loadingOlder: true })
    try {
      const page = await api.chatMessages(cur.chatId, before, 50)
      const existing = new Set(cur.items.map((i) => i.msg.id))
      const fresh = page.messages.filter((m) => !existing.has(m.id)).map((m) => ({ msg: m, order: orderCounter++ }))
      messagesStore.set({
        ...messagesStore.get(),
        items: sortMessages([...fresh, ...cur.items]),
        watermark: page.watermark > cur.watermark ? page.watermark : cur.watermark,
        loadingOlder: false,
        hasMore: page.messages.length === 50,
      })
    } catch {
      messagesStore.set({ ...messagesStore.get(), loadingOlder: false })
    }
  },
  applyServer(msgs: MessageShape[]): void {
    const cur = messagesStore.get()
    const items = [...cur.items]
    let watermark = cur.watermark
    for (const m of msgs) {
      if (m.seq > watermark) watermark = m.seq
      const idx = items.findIndex(
        (i) =>
          (i.msg.id === m.id && m.id !== "") ||
          (i.optimistic && i.msg.clientMessageId === m.clientMessageId),
      )
      if (idx >= 0) {
        items[idx] = { ...items[idx], msg: m, optimistic: false } as ViewMessage
      } else if (!items.some((i) => i.msg.id === m.id)) {
        items.push({ msg: m, order: orderCounter++ })
      }
    }
    messagesStore.set({ ...cur, items: sortMessages(items), watermark })
  },
  ack(clientMessageId: string, messageId: string, seq: bigint): void {
    const cur = messagesStore.get()
    const items = cur.items.map((i): ViewMessage => {
      if (i.optimistic && i.msg.clientMessageId === clientMessageId) {
        return { ...i, msg: { ...i.msg, id: messageId, seq }, optimistic: false }
      }
      return i
    })
    messagesStore.set({
      ...cur,
      items: sortMessages(items),
      watermark: seq > cur.watermark ? seq : cur.watermark,
    })
  },
  enqueueLocal(text: string, clientMessageId: string, selfId: string, replyToSeq?: bigint): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const msg = create(MessageSchema, {
      conversationId: cur.chatId,
      clientMessageId,
      senderId: selfId,
      createdAt: BigInt(Date.now()),
      replyToSeq,
      content: { type: { case: "text", value: { text } } },
    })
    messagesStore.set({
      ...cur,
      items: sortMessages([
        ...cur.items,
        { msg, optimistic: true, sendStatus: "sending", order: orderCounter++ },
      ]),
    })
  },
  enqueueMedia(file: FileShape, caption: string, clientMessageId: string, selfId: string, replyToSeq?: bigint): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const msg = create(MessageSchema, {
      conversationId: cur.chatId,
      clientMessageId,
      senderId: selfId,
      createdAt: BigInt(Date.now()),
      kind: file.kind === MediaKind.PHOTO ? MessageKind.MEDIA : MessageKind.FILE,
      replyToSeq,
      content: {
        type: { case: "media", value: create(MediaContentSchema, { file, caption }) },
      },
    })
    messagesStore.set({
      ...cur,
      items: sortMessages([
        ...cur.items,
        { msg, optimistic: true, sendStatus: "sending", order: orderCounter++ },
      ]),
    })
  },
  markFailed(clientMessageId: string): void {
    const cur = messagesStore.get()
    messagesStore.set({
      ...cur,
      items: cur.items.map((i) =>
        i.optimistic && i.msg.clientMessageId === clientMessageId
          ? { ...i, sendStatus: "failed" as SendStatus }
          : i,
      ),
    })
  },
  removeLocal(clientMessageId: string): void {
    const cur = messagesStore.get()
    messagesStore.set({
      ...cur,
      items: cur.items.filter(
        (i) => !(i.optimistic && i.msg.clientMessageId === clientMessageId),
      ),
    })
  },
  update(msg: MessageShape): void {
    const cur = messagesStore.get()
    messagesStore.set({
      ...cur,
      items: cur.items.map((i) => (i.msg.id === msg.id ? { ...i, msg } : i)),
    })
  },
  reacted(
    conversationId: string,
    messageId: string,
    reactions: MessageShape["reactions"] | { emoji: string; count: number; mine: boolean }[],
  ): void {
    const cur = messagesStore.get()
    if (cur.chatId !== conversationId) return
    const mineEmoji = myReactions.get(messageId)
    const stamped = (reactions ?? []).map((r) =>
      create(ReactionSchema, {
        emoji: r.emoji,
        count: Number(r.count),
        mine: r.emoji === mineEmoji,
      }),
    )
    messagesStore.set({
      ...cur,
      items: cur.items.map((i) =>
        i.msg.id === messageId ? { ...i, msg: { ...i.msg, reactions: stamped } } : i,
      ),
    })
  },
  rememberReaction(messageId: string, emoji: string | undefined): void {
    if (emoji) myReactions.set(messageId, emoji)
    else myReactions.delete(messageId)
  },
  remove(conversationId: string, messageId: string): void {
    const cur = messagesStore.get()
    if (cur.chatId !== conversationId) return
    messagesStore.set({
      ...cur,
      items: cur.items.filter((i) => i.msg.id !== messageId),
    })
  },
  receipt(kind: "delivered" | "read", seq: bigint): void {
    const cur = messagesStore.get()
    const peerDeliveredSeq = kind === "delivered" && seq > cur.peerDeliveredSeq ? seq : cur.peerDeliveredSeq
    const peerReadSeq = kind === "read" && seq > cur.peerReadSeq ? seq : cur.peerReadSeq
    const items = cur.items.map((i) => {
      if (i.optimistic) return i
      if (peerReadSeq >= i.msg.seq && i.read !== true) return { ...i, read: true, delivered: true }
      if (peerDeliveredSeq >= i.msg.seq && i.delivered !== true) return { ...i, delivered: true }
      return i
    })
    messagesStore.set({ ...cur, items, peerDeliveredSeq, peerReadSeq })
  },
}

// ---------------------------------------------------------------------------
// presence + typing
// ---------------------------------------------------------------------------

export interface PresenceInfo {
  online: boolean
  lastSeenAt: bigint
}

interface PresenceState {
  map: Record<string, PresenceInfo>
}

export const presenceStore = createStore<PresenceState>({ map: {} })

export const presence = {
  set(userId: string, info: PresenceInfo): void {
    const cur = presenceStore.get()
    presenceStore.set({ map: { ...cur.map, [userId]: info } })
  },
  snapshot(items: { userId: string; online: boolean; lastSeenAt: bigint }[]): void {
    const map = { ...presenceStore.get().map }
    for (const it of items) map[it.userId] = { online: it.online, lastSeenAt: it.lastSeenAt }
    presenceStore.set({ map })
  },
}

interface TypingState {
  map: Record<string, boolean>
}

export const typingStore = createStore<TypingState>({ map: {} })

export const typing = {
  set(userId: string, isTyping: boolean): void {
    const cur = typingStore.get()
    if (cur.map[userId] === isTyping) return
    typingStore.set({ map: { ...cur.map, [userId]: isTyping } })
  },
}

// ---------------------------------------------------------------------------
// connection status
// ---------------------------------------------------------------------------

type ConnPhase = "connecting" | "online" | "offline"

export const connStore = createStore<{ phase: ConnPhase }>({ phase: "connecting" })

export const conn = {
  set(phase: ConnPhase): void {
    connStore.set({ phase })
  },
}