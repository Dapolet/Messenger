import { create } from "@bufbuild/protobuf"
import { useSyncExternalStore } from "react"
import {
  EntityType,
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
import * as cache from "./offline"
import type { TextEntityInput } from "./morse"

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
      if (user) void cache.cacheUsers([user])
    } catch (err) {
      console.error("session restore failed", err)
      api.clearTokens()
      sessionStore.set({ phase: "anon" })
    }
  },
  async login(destination: string, code: string): Promise<User> {
    const { user } = await api.verifyCode(destination, code)
    sessionStore.set({ phase: "ready", user })
    void cache.cacheUsers([user])
    return user
  },
  logout(): void {
    api.clearTokens()
    sessionStore.set({ phase: "anon" })
    void cache.clearCache()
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

function persistChats(): void {
  void cache.cacheChats(chatsStore.get().items)
}

async function hydrateDrafts(): Promise<void> {
  const drafts = await cache.getCachedDrafts()
  if (drafts.length === 0) return
  const cur = chatsStore.get()
  let changed = false
  const items = cur.items.map((i) => {
    const d = drafts.find((x) => x.chatId === i.id)
    if (d && d.draft !== (i.draft ?? "")) {
      changed = true
      return { ...i, draft: d.draft }
    }
    return i
  })
  if (changed) chatsStore.set({ ...cur, items: sortChats(items) })
}

export const chats = {
  async load(): Promise<void> {
    chatsStore.set({ ...chatsStore.get(), loading: true, error: undefined })
    // Cache-first: paint whatever we have instantly, then reconcile via API.
    const cached = await cache.getCachedChats()
    if (cached.length > 0) {
      chatsStore.set({
        ...chatsStore.get(),
        items: sortChats(cached),
        loaded: true,
        loading: false,
      })
      await hydrateDrafts()
    }
    try {
      const items = sortChats(await api.listChats())
      chatsStore.set({ ...chatsStore.get(), items, loaded: true, loading: false })
      void cache.cacheChats(items)
      void cache.cacheUsers(items.map((i) => i.peer).filter((u): u is User => Boolean(u)))
      await hydrateDrafts()
    } catch (err) {
      if (cached.length === 0) {
        chatsStore.set({
          ...chatsStore.get(),
          loading: false,
          error: err instanceof Error ? err.message : "failed to load chats",
        })
      }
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
    persistChats()
  },
  patch(id: string, part: Partial<api.ChatDTO>): void {
    const cur = chatsStore.get()
    const items = cur.items.map((i) => (i.id === id ? { ...i, ...part } : i))
    chatsStore.set({ ...cur, items: sortChats(items) })
    persistChats()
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
    persistChats()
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
    persistChats()
  },
  clearUnread(chatId: string): void {
    const cur = chatsStore.get()
    chatsStore.set({
      ...cur,
      items: cur.items.map((i) => (i.id === chatId ? { ...i, unreadCount: 0n } : i)),
    })
    persistChats()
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
    persistChats()
  },
  async search(q: string): Promise<void> {
    const cur = chatsStore.get()
    if (q === cur.searchQuery && cur.searching) return
    chatsStore.set({ ...cur, searching: true, searchQuery: q })
    try {
      const search = await api.searchUsers(q)
      chatsStore.set({ ...chatsStore.get(), search, searching: false })
      void cache.cacheUsers(search)
    } catch {
      chatsStore.set({ ...chatsStore.get(), search: [], searching: false })
    }
  },
  async startDirect(userId: string): Promise<ChatItem | undefined> {
    const dto = await api.startDirect(userId)
    chats.upsert(dto)
    chatsStore.set({ ...chatsStore.get(), search: [], searchQuery: "" })
    if (dto.peer) void cache.cacheUsers([dto.peer])
    return dto
  },
  pin(chatId: string, pinned: boolean): void {
    const prev = chatsStore.get().items.find((i) => i.id === chatId)?.isPinned
    chats.patch(chatId, { isPinned: pinned })
    void api.setChatPin(chatId, pinned).catch(() => {
      if (prev !== undefined) chats.patch(chatId, { isPinned: prev })
    })
  },
  archive(chatId: string, archived: boolean): void {
    const prev = chatsStore.get().items.find((i) => i.id === chatId)?.isArchived
    chats.patch(chatId, { isArchived: archived })
    void api.setChatArchive(chatId, archived).catch(() => {
      if (prev !== undefined) chats.patch(chatId, { isArchived: prev })
    })
  },
  mute(chatId: string, until: Date | undefined): void {
    const prev = chatsStore.get().items.find((i) => i.id === chatId)?.mutedUntil
    chats.patch(chatId, { mutedUntil: until })
    void api.setChatMute(chatId, until).catch(() => {
      chats.patch(chatId, { mutedUntil: prev })
    })
  },
  patchDraft(chatId: string, draft: string): void {
    const cur = chatsStore.get()
    chatsStore.set({
      ...cur,
      items: cur.items.map((i) => (i.id === chatId ? { ...i, draft } : i)),
    })
    persistChats()
    void cache.setCachedDraft(chatId, draft)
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
  /** The conversation's pinned message, if any (stamped by the server). */
  pinned?: MessageShape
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
  pinned: undefined,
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

function forwardedTextOf(m: MessageShape): string {
  const content = m.content
  if (content?.type.case === "text") return content.type.value?.text ?? ""
  if (content?.type.case === "media") return content.type.value?.caption ?? ""
  return ""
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
      pinned: undefined,
      error: undefined,
    })
    chats.setActive(chatId)
    try {
      const [page, pin] = await Promise.all([
        api.chatMessages(chatId, MAX_UINT64, 50),
        api.pinnedMessage(chatId),
      ])
      messagesStore.set((cur) => ({
        ...cur,
        items: sortMessages(page.messages.map((m) => ({ msg: m, order: orderCounter++ }))),
        watermark: page.watermark,
        loading: false,
        hasMore: page.messages.length === 50,
        pinned: pin,
      }))
      void cache.cacheMessages(chatId, page.messages)
    } catch (err) {
      const cur = messagesStore.get()
      const cached = await cache.getCachedRecent(chatId, 50)
      if (cached.rows.length > 0) {
        messagesStore.set({
          ...cur,
          items: sortMessages(cached.rows.map((m) => ({ msg: m, order: orderCounter++ }))),
          watermark: cached.watermark,
          loading: false,
          hasMore: false,
          error: undefined,
        })
        return
      }
      messagesStore.set({
        ...cur,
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
      pinned: undefined,
      error: undefined,
    })
    chats.setActive(chatId)
    try {
      const [page, pin] = await Promise.all([
        api.chatMessages(chatId, seq + 1n, 50),
        api.pinnedMessage(chatId),
      ])
      messagesStore.set((cur) => ({
        ...cur,
        items: sortMessages(page.messages.map((m) => ({ msg: m, order: orderCounter++ }))),
        watermark: page.watermark,
        loading: false,
        hasMore: page.messages.length === 50,
        pinned: pin,
      }))
      void cache.cacheMessages(chatId, page.messages)
    } catch (err) {
      const cur = messagesStore.get()
      const cached = await cache.getCachedRecent(chatId, 50)
      if (cached.rows.length > 0) {
        messagesStore.set({
          ...cur,
          items: sortMessages(cached.rows.map((m) => ({ msg: m, order: orderCounter++ }))),
          watermark: cached.watermark,
          loading: false,
          hasMore: false,
          error: undefined,
        })
        return
      }
      messagesStore.set({
        ...cur,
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
      pinned: undefined,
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
    const chatId = cur.chatId
    messagesStore.set({ ...cur, loadingOlder: true })
    try {
      const page = await api.chatMessages(chatId, before, 50)
      const existing = new Set(cur.items.map((i) => i.msg.id))
      const fresh = page.messages.filter((m) => !existing.has(m.id)).map((m) => ({ msg: m, order: orderCounter++ }))
      messagesStore.set({
        ...messagesStore.get(),
        items: sortMessages([...fresh, ...cur.items]),
        watermark: page.watermark > cur.watermark ? page.watermark : cur.watermark,
        loadingOlder: false,
        hasMore: page.messages.length === 50,
      })
      void cache.cacheMessages(chatId, page.messages)
    } catch {
      // Offline fallback: serve the next cached page so history keeps scrolling.
      const c = messagesStore.get()
      const cached = await cache.getCachedBefore(chatId, before, 50)
      const existing = new Set(c.items.map((i) => i.msg.id))
      const fresh = cached.rows
        .filter((m) => !existing.has(m.id))
        .map((m) => ({ msg: m, order: orderCounter++ }))
      if (fresh.length > 0) {
        messagesStore.set({
          ...c,
          items: sortMessages([...fresh, ...c.items]),
          watermark: cached.watermark > c.watermark ? cached.watermark : c.watermark,
          loadingOlder: false,
          hasMore: cached.rows.length === 50,
        })
      } else {
        messagesStore.set({ ...c, loadingOlder: false, hasMore: false })
      }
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
    const first = msgs[0]
    if (first) void cache.cacheMessages(first.conversationId, msgs)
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
    const updated = items.find((i) => i.msg.clientMessageId === clientMessageId)
    if (updated && cur.chatId) void cache.cacheMessages(cur.chatId, [updated.msg])
  },
  enqueueLocal(
    text: string,
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
    entities?: TextEntityInput[],
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const msg = create(MessageSchema, {
      conversationId: cur.chatId,
      clientMessageId,
      senderId: selfId,
      createdAt,
      replyToSeq,
      content: { type: { case: "text", value: { text, entities } } },
    })
    messagesStore.set({
      ...cur,
      items: sortMessages([
        ...cur.items,
        { msg, optimistic: true, sendStatus: "sending", order: orderCounter++ },
      ]),
    })
    void cache.enqueueOutbox({
      clientMessageId,
      chatId: cur.chatId,
      kind: "text",
      text,
      entities,
      replyToSeq,
      createdAt,
    })
  },
  /**
   * Optimistically shows a forwarded copy in the active conversation. The
   * server copy lands on ack and carries the authoritative text/content plus
   * the forwarded_from marker.
   */
  enqueueForward(source: MessageShape, clientMessageId: string, selfId: string, sourceChatId: string): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const text = forwardedTextOf(source)
    const msg = create(MessageSchema, {
      conversationId: cur.chatId,
      clientMessageId,
      senderId: selfId,
      createdAt,
      kind: MessageKind.TEXT,
      forwardedFrom:
        source.forwardedFrom ?? {
          conversationId: sourceChatId,
          messageId: source.id,
          seq: source.seq,
          senderId: source.senderId,
        },
      content: { type: { case: "text", value: { text } } },
    })
    messagesStore.set({
      ...cur,
      items: sortMessages([
        ...cur.items,
        { msg, optimistic: true, sendStatus: "sending", order: orderCounter++ },
      ]),
    })
    void cache.enqueueOutbox({
      clientMessageId,
      chatId: cur.chatId,
      kind: "forward",
      text,
      sourceChatId,
      sourceMessageId: source.id,
      createdAt,
    })
  },
  setPinned(pinned: MessageShape | undefined): void {
    const cur = messagesStore.get()
    messagesStore.set({ ...cur, pinned })
  },
  enqueueMedia(file: FileShape, caption: string, clientMessageId: string, selfId: string, replyToSeq?: bigint): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const msg = create(MessageSchema, {
      conversationId: cur.chatId,
      clientMessageId,
      senderId: selfId,
      createdAt,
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
    void cache.enqueueOutbox({
      clientMessageId,
      chatId: cur.chatId,
      kind: "media",
      file,
      caption,
      replyToSeq,
      createdAt,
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
    void cache.removeOutbox(clientMessageId)
  },
  update(msg: MessageShape): void {
    const cur = messagesStore.get()
    messagesStore.set({
      ...cur,
      items: cur.items.map((i) => (i.msg.id === msg.id ? { ...i, msg } : i)),
      pinned: cur.pinned?.id === msg.id ? msg : cur.pinned,
    })
    void cache.cacheMessages(msg.conversationId, [msg])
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
    const changed = messagesStore
      .get()
      .items.filter((i) => i.msg.id === messageId)
      .map((i) => i.msg)
    if (changed.length > 0 && cur.chatId === conversationId) {
      void cache.cacheMessages(conversationId, changed)
    }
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
    void cache.removeMessage(conversationId, messageId)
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

// ---------------------------------------------------------------------------
// appearance (light/dark theme + accent color)
// ---------------------------------------------------------------------------

export type Theme = "dark" | "light"

export type AccentKey = "amber" | "teal" | "violet" | "rose" | "sky" | "green"

export interface Accent {
  value: string
  ink: string
}

export const ACCENTS: Record<AccentKey, Accent> = {
  amber: { value: "#ffb020", ink: "#1a1300" },
  teal: { value: "#2dd4bf", ink: "#04211c" },
  violet: { value: "#a78bfa", ink: "#1b1230" },
  rose: { value: "#fb7185", ink: "#2c0710" },
  sky: { value: "#38bdf8", ink: "#062334" },
  green: { value: "#4ade80", ink: "#07210f" },
}

interface AppearanceState {
  theme: Theme
  accent: AccentKey
}

function readStoredAppearance(): AppearanceState {
  let theme: Theme = "dark"
  let accent: AccentKey = "amber"
  try {
    const raw = localStorage.getItem("morse.appearance")
    if (raw) {
      const parsed = JSON.parse(raw) as Partial<AppearanceState>
      if (parsed.theme === "light" || parsed.theme === "dark") theme = parsed.theme
      if (parsed.accent && parsed.accent in ACCENTS) accent = parsed.accent as AccentKey
    }
  } catch {
    /* storage unavailable — fall back to defaults */
  }
  return { theme, accent }
}

// Apply the current appearance to the document once; the UI re-reads the
// store on change, but the <html data-theme> + accent variables must update
// outside React.
function applyAppearance(state: AppearanceState): void {
  if (typeof document === "undefined") return
  const el = document.documentElement
  el.setAttribute("data-theme", state.theme)
  const accent = ACCENTS[state.accent]
  el.style.setProperty("--color-accent", accent.value)
  el.style.setProperty("--color-accent-ink", accent.ink)
}

function persistAppearance(state: AppearanceState): void {
  try {
    localStorage.setItem("morse.appearance", JSON.stringify(state))
  } catch {
    /* storage unavailable */
  }
}

export const appearanceStore = createStore<AppearanceState>(readStoredAppearance())

applyAppearance(appearanceStore.get())

export const appearance = {
  setTheme(theme: Theme): void {
    const next = { ...appearanceStore.get(), theme }
    appearanceStore.set(next)
    persistAppearance(next)
    applyAppearance(next)
  },
  setAccent(accent: AccentKey): void {
    const next = { ...appearanceStore.get(), accent }
    appearanceStore.set(next)
    persistAppearance(next)
    applyAppearance(next)
  },
}