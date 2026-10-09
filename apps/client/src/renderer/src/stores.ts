import { create } from "@bufbuild/protobuf"
import { useSyncExternalStore } from "react"
import {
  ContactContentSchema,
  EntityType,
  File as FileShape,
  LocationContentSchema,
  MediaContentSchema,
  MediaKind,
  MessageContent as MessageContentShape,
  MessageContentSchema,
  MessageKind,
  MessageSchema,
  Message as MessageShape,
  Poll as PollShape,
  PollContentSchema,
  PollOptionSchema,
  PollSchema,
  ReactionSchema,
  GifContentSchema,
  StickerContentSchema,
  User,
  VideoContentSchema,
  VoiceContentSchema,
} from "@bloom/shared"
import * as api from "./api"
import * as cache from "./offline"
import { unsubscribePushLocal } from "./push"
import type { TextEntityInput } from "./bloom"
import { msgExcerpt, QUICK_FILTERS, type PollSnapshot, type QuickFilter } from "./ui/helpers"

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

type SessionPhase = "loading" | "anon" | "ready" | "unavailable"

interface SessionState {
  phase: SessionPhase
  user?: User
}

export const sessionStore = createStore<SessionState>({ phase: "loading" })

let accountEpoch = 0

export const session = {
  async restore(): Promise<void> {
    const epoch = accountEpoch
    try {
      const user = await api.restoreSession()
      if (epoch !== accountEpoch) return
      cache.setAccount(user?.id)
      accountEpoch++
      sessionStore.set(user ? { phase: "ready", user } : { phase: "anon" })
      if (user) void cache.cacheUsers([user])
    } catch (err) {
      if (epoch !== accountEpoch) return
      console.error("session restore failed", err)
      sessionStore.set({ phase: "unavailable" })
    }
  },
  async login(destination: string, code: string): Promise<User> {
    const epoch = accountEpoch
    const { user } = await api.verifyCode(destination, code)
    if (epoch !== accountEpoch) throw new Error("Session changed during login")
    accountEpoch++
    cache.setAccount(user.id)
    sessionStore.set({ phase: "ready", user })
    void cache.cacheUsers([user])
    return user
  },
  logout(): void {
    accountEpoch++
    // Remove this device's session server-side (best effort) so it stops
    // showing in the device list; local state below is cleared regardless.
    api.logoutSession()
    api.clearTokens()
    void unsubscribePushLocal()
    sessionStore.set({ phase: "anon" })
    // Drop per-account in-memory state so a different user signing in never
    // sees the previous account's chats, folders, messages, or presence.
    chatsStore.set({ items: [], loaded: false, loading: false, search: [], searching: false, searchQuery: "" })
    foldersStore.set({ items: [], activeId: undefined, loaded: false, loading: false, error: undefined, saving: false })
    conversation.clear()
    chatInfo.reset()
    playback.stop()
    playback.setPlaylist([])
    permissionCatalogue = undefined
    searchToken++
    presenceStore.set({ map: {} })
    typingStore.set({ map: {} })
    void cache.clearCache()
    cache.setAccount(undefined)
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

// Monotonic token for in-flight user searches; the last-issued token wins.
// Module-scoped rather than stored: it is request bookkeeping, not UI state, and
// nothing renders from it.
let searchToken = 0

function sortChats(items: ChatItem[]): ChatItem[] {
  return [...items].sort((a, b) => {
    // Saved Messages always sorts to the very top, ahead of user pins.
    const aSaved = a.kind === "saved"
    const bSaved = b.kind === "saved"
    if (aSaved !== bSaved) return aSaved ? -1 : 1
    if (a.isPinned !== b.isPinned) return a.isPinned ? -1 : 1
    return (b.lastMessageAt?.getTime() ?? 0) - (a.lastMessageAt?.getTime() ?? 0)
  })
}

function persistChats(): void {
  void cache.cacheChats(chatsStore.get().items)
}

async function hydrateDrafts(): Promise<void> {
  const epoch = accountEpoch
  const drafts = await cache.getCachedDrafts()
  if (epoch !== accountEpoch || drafts.length === 0) return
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
    const epoch = accountEpoch
    chatsStore.set({ ...chatsStore.get(), loading: true, error: undefined })
    // Cache-first: paint whatever we have instantly, then reconcile via API.
    const cached = await cache.getCachedChats()
    if (epoch !== accountEpoch) return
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
      if (epoch !== accountEpoch) return
      chatsStore.set({ ...chatsStore.get(), items, loaded: true, loading: false })
      void cache.cacheChats(items)
      void cache.cacheUsers(items.map((i) => i.peer).filter((u): u is User => Boolean(u)))
      await hydrateDrafts()
    } catch (err) {
      if (epoch !== accountEpoch) return
      if (cached.length === 0) {
        chatsStore.set({
          ...chatsStore.get(),
          loading: false,
          error: err instanceof Error ? err.message : "failed to load chats",
        })
      }
    }
    // Saved Messages may not exist yet on a fresh account, so the list above can
    // be missing it. Kicked off after the authoritative list has landed so its
    // upsert is never overwritten by a later list response.
    void chats.ensureSaved()
  },

  /**
   * Refetches the chat list from the API, skipping the cache-first paint.
   * Used after the server revokes our conversation membership: the cached list
   * still holds conversations we can no longer see, so painting it first would
   * flash exactly the rows this call exists to remove.
   */
  async reload(): Promise<void> {
    const epoch = accountEpoch
    try {
      const items = sortChats(await api.listChats())
      if (epoch !== accountEpoch) return
      chatsStore.set({ ...chatsStore.get(), items, loaded: true, loading: false, error: undefined })
      void cache.cacheChats(items)
      void cache.cacheUsers(items.map((i) => i.peer).filter((u): u is User => Boolean(u)))
      await hydrateDrafts()
      void chats.ensureSaved()
    } catch {
      if (epoch !== accountEpoch) return
      // Keep whatever is on screen: a failed refresh must not blank the list.
      chatsStore.set({ ...chatsStore.get(), loading: false })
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
  async remove(id: string): Promise<void> {
    const epoch = accountEpoch
    const cur = chatsStore.get()
    const prev = cur.items
    chatsStore.set({ ...cur, items: cur.items.filter((i) => i.id !== id) })
    persistChats()
    try {
      await api.deleteChat(id)
    } catch (err) {
      if (epoch !== accountEpoch) return
      chatsStore.set({ ...chatsStore.get(), items: prev })
      persistChats()
      throw err
    }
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
  /**
   * Search for users to start a direct chat with.
   *
   * Two things this deliberately does not do. It does not own `searchQuery` —
   * the <input> in ChatList is bound to that field and writes it on every
   * keystroke, so writing the trimmed value back from here ate a trailing space
   * mid-word and jumped the cursor. And it does not dedupe on "same query as
   * last time": the input has already updated `searchQuery` by the time the
   * debounce fires, so that guard compared every call against the *current* text
   * and silently discarded any search issued while another was in flight, with
   * no effect left to retry it. `searchToken` replaces it — a stale response
   * from a superseded query is dropped rather than allowed to overwrite newer
   * results.
   */
  async search(q: string): Promise<void> {
    const token = ++searchToken
    chatsStore.set({ ...chatsStore.get(), searching: true })
    try {
      const search = await api.searchUsers(q)
      if (token !== searchToken) return
      chatsStore.set({ ...chatsStore.get(), search, searching: false })
      void cache.cacheUsers(search)
    } catch {
      if (token !== searchToken) return
      chatsStore.set({ ...chatsStore.get(), search: [], searching: false })
    }
  },
  async startDirect(userId: string): Promise<ChatItem | undefined> {
    const epoch = accountEpoch
    const dto = await api.startDirect(userId)
    if (epoch !== accountEpoch) return
    chats.upsert(dto)
    // Bump the token so a search still in flight cannot repopulate the dropdown
    // for a chat the user has already opened.
    searchToken++
    chatsStore.set({ ...chatsStore.get(), search: [], searchQuery: "", searching: false })
    if (dto.peer) void cache.cacheUsers([dto.peer])
    return dto
  },
  /**
   * Makes sure a Saved Messages chat exists locally, get-or-creating it
   * server-side. Cheap no-op once the chat is in the list. Failures are
   * swallowed: the chat is recreated on the next load and the server
   * get-or-create is race-safe, so every device converges on the same one.
   */
  async ensureSaved(): Promise<void> {
    const epoch = accountEpoch
    if (chatsStore.get().items.some((i) => i.kind === "saved")) return
    try {
      const dto = await api.getOrCreateSaved()
      if (epoch !== accountEpoch) return
      // Re-read after the await: a concurrent load() may have replaced the list
      // and already brought the saved chat in.
      if (chatsStore.get().items.some((i) => i.kind === "saved")) return
      chats.upsert(dto)
    } catch {
      return
    }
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
    // Same reason as startDirect: clearing the box must also abandon whatever
    // the old query is still returning, or the dropdown comes back on its own.
    searchToken++
    chatsStore.set({ ...chatsStore.get(), search: [], searchQuery: "", searching: false })
  },
}

// ---------------------------------------------------------------------------
// folders
// ---------------------------------------------------------------------------

export type FolderItem = api.FolderDTO
export type FolderFilter = api.FolderFilterDTO

interface FoldersState {
  items: FolderItem[]
  activeId: string | undefined
  loaded: boolean
  loading: boolean
  error?: string
  saving: boolean
}

export const foldersStore = createStore<FoldersState>({
  items: [],
  activeId: undefined,
  loaded: false,
  loading: false,
  error: undefined,
  saving: false,
})

export function emptyFolderFilter(): FolderFilter {
  return { include_chat_ids: [], exclude_chat_ids: [], unread_only: false }
}

export const folders = {
  async load(): Promise<void> {
    const epoch = accountEpoch
    foldersStore.set({ ...foldersStore.get(), loading: true, error: undefined })
    try {
      const items = (await api.listFolders()).sort((a, b) => a.position - b.position)
      if (epoch !== accountEpoch) return
      const cur = foldersStore.get()
      // Drop a now-deleted active folder so the tab bar falls back to "All".
      const activeId = items.some((f) => f.id === cur.activeId) ? cur.activeId : undefined
      foldersStore.set({ ...cur, items, activeId, loaded: true, loading: false })
    } catch (err) {
      if (epoch !== accountEpoch) return
      foldersStore.set({
        ...foldersStore.get(),
        loading: false,
        error: err instanceof Error ? err.message : "failed to load folders",
      })
    }
  },
  setActive(id: string | undefined): void {
    foldersStore.set({ ...foldersStore.get(), activeId: id })
  },
  /** Apply a server-confirmed folder (create/update) into the tab-bar order. */
  apply(folder: FolderItem): void {
    const cur = foldersStore.get()
    const items = cur.items.some((f) => f.id === folder.id)
      ? cur.items.map((f) => (f.id === folder.id ? folder : f))
      : [...cur.items, folder]
    items.sort((a, b) => a.position - b.position)
    foldersStore.set({ ...cur, items })
  },
  remove(id: string): void {
    const cur = foldersStore.get()
    foldersStore.set({
      ...cur,
      items: cur.items.filter((f) => f.id !== id),
      activeId: cur.activeId === id ? undefined : cur.activeId,
    })
  },
  async create(name: string, filter: FolderFilter): Promise<FolderItem | undefined> {
    const epoch = accountEpoch
    foldersStore.set({ ...foldersStore.get(), saving: true })
    try {
      const created = await api.createFolder(name, filter)
      if (epoch !== accountEpoch) return undefined
      folders.apply(created)
      return created
    } catch {
      if (epoch !== accountEpoch) return undefined
      return undefined
    } finally {
      if (epoch === accountEpoch) foldersStore.set({ ...foldersStore.get(), saving: false })
    }
  },
  async update(id: string, patch: { name?: string; filter?: FolderFilter }): Promise<boolean> {
    const epoch = accountEpoch
    foldersStore.set({ ...foldersStore.get(), saving: true })
    try {
      const updated = await api.updateFolder(id, patch)
      if (epoch !== accountEpoch) return false
      folders.apply(updated)
      return true
    } catch {
      if (epoch !== accountEpoch) return false
      return false
    } finally {
      if (epoch === accountEpoch) foldersStore.set({ ...foldersStore.get(), saving: false })
    }
  },
  async removeRemote(id: string): Promise<boolean> {
    const epoch = accountEpoch
    try {
      await api.deleteFolder(id)
      if (epoch !== accountEpoch) return false
      folders.remove(id)
      return true
    } catch {
      if (epoch !== accountEpoch) return false
      return false
    }
  },
  async reorder(folderIds: string[]): Promise<boolean> {
    const epoch = accountEpoch
    const prev = foldersStore.get().items
    // Optimistic: mirror the requested order immediately, roll back on failure.
    const byId = new Map(prev.map((f) => [f.id, f]))
    const reordered = folderIds
      .map((id, i) => {
        const f = byId.get(id)
        return f ? { ...f, position: i } : undefined
      })
      .filter((f): f is FolderItem => Boolean(f))
    if (reordered.length === prev.length) {
      foldersStore.set({ ...foldersStore.get(), items: reordered })
    }
    try {
      await api.reorderFolders(folderIds)
      if (epoch !== accountEpoch) return false
      return true
    } catch {
      if (epoch !== accountEpoch) return false
      foldersStore.set({ ...foldersStore.get(), items: prev })
      return false
    }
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

// Client-local record of the poll option this user holds per message, used to
// stamp `mine` back onto mine-cleared broadcasts (mirroring myReactions).
// 0 means the user has no vote; polls are re-fetch-authoritative on device
// reload and for anonymous polls mine is never rendered.
const myPollVotes = new Map<string, number>()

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

function bigIntMax(a: bigint, b: bigint): bigint {
  return a > b ? a : b
}

/**
 * Stamps delivery/read state onto a hydrated message from the peer's
 * watermarks. Shared by the page-fetch seed and the live receipt stream so the
 * two can never disagree about what a given seq means.
 *
 * A read implies a delivered, and optimistic (not-yet-acked, seq 0) messages
 * are left alone: they have no server seq to compare against.
 */
function withReceipts(item: ViewMessage, read: bigint, delivered: bigint): ViewMessage {
  if (item.optimistic || item.msg.seq === 0n) return item
  if (read >= item.msg.seq && item.read !== true) return { ...item, read: true, delivered: true }
  if (delivered >= item.msg.seq && item.delivered !== true) return { ...item, delivered: true }
  return item
}

/** Hydrates a page of messages, seeding receipt ticks from the peer watermarks. */
function hydrateWithReceipts(
  page: { messages: MessageShape[]; peerReadSeq: bigint; peerDeliveredSeq: bigint },
): ViewMessage[] {
  return sortMessages(
    page.messages.map((m) =>
      withReceipts({ msg: m, order: orderCounter++ }, page.peerReadSeq, page.peerDeliveredSeq),
    ),
  )
}

function forwardedTextOf(m: MessageShape): string {
  // Optimistic forward copies are plain text until the server ack replaces
  // them with the authoritative content; the excerpt stands in for any kind.
  return msgExcerpt(m)
}

export const conversation = {
  async open(chatId: string, selfId: string): Promise<void> {
    const epoch = accountEpoch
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
      if (epoch !== accountEpoch || messagesStore.get().chatId !== chatId) return
      messagesStore.set((cur) => ({
        ...cur,
        items: hydrateWithReceipts(page),
        watermark: page.watermark,
        peerReadSeq: page.peerReadSeq,
        peerDeliveredSeq: page.peerDeliveredSeq,
        loading: false,
        hasMore: page.messages.length === 50,
        pinned: pin,
      }))
      void cache.cacheMessages(chatId, page.messages)
    } catch (err) {
      const cur = messagesStore.get()
      const cached = await cache.getCachedRecent(chatId, 50)
      if (epoch !== accountEpoch || messagesStore.get().chatId !== chatId) return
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
    const epoch = accountEpoch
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
      if (epoch !== accountEpoch || messagesStore.get().chatId !== chatId) return
      messagesStore.set((cur) => ({
        ...cur,
        items: hydrateWithReceipts(page),
        watermark: page.watermark,
        peerReadSeq: page.peerReadSeq,
        peerDeliveredSeq: page.peerDeliveredSeq,
        loading: false,
        hasMore: page.messages.length === 50,
        pinned: pin,
      }))
      void cache.cacheMessages(chatId, page.messages)
    } catch (err) {
      const cur = messagesStore.get()
      const cached = await cache.getCachedRecent(chatId, 50)
      if (epoch !== accountEpoch || messagesStore.get().chatId !== chatId) return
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
    const epoch = accountEpoch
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
      // The user may have switched chats while the page was in flight, and live
      // receipts/messages may have landed too. Re-read instead of reusing the
      // pre-await snapshot so this page can never clobber them.
      const latest = messagesStore.get()
      if (epoch !== accountEpoch || latest.chatId !== chatId) return
      const existing = new Set(latest.items.map((i) => i.msg.id))
      const fresh = page.messages
        .filter((m) => !existing.has(m.id))
        .map((m) => ({ msg: m, order: orderCounter++ }))
      // Watermarks only ever move forward, so keep the higher of the live and
      // refetched values rather than letting an older page rewind the ticks.
      const peerReadSeq = bigIntMax(latest.peerReadSeq, page.peerReadSeq)
      const peerDeliveredSeq = bigIntMax(latest.peerDeliveredSeq, page.peerDeliveredSeq)
      messagesStore.set({
        ...latest,
        items: sortMessages([
          ...fresh.map((i) => withReceipts(i, peerReadSeq, peerDeliveredSeq)),
          ...latest.items,
        ]),
        watermark: bigIntMax(latest.watermark, page.watermark),
        peerReadSeq,
        peerDeliveredSeq,
        loadingOlder: false,
        hasMore: page.messages.length === 50,
      })
      void cache.cacheMessages(chatId, page.messages)
    } catch {
      // Offline fallback: serve the next cached page so history keeps scrolling.
      if (epoch !== accountEpoch || messagesStore.get().chatId !== chatId) return
      const cached = await cache.getCachedBefore(chatId, before, 50)
      if (epoch !== accountEpoch || messagesStore.get().chatId !== chatId) return
      const c = messagesStore.get()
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
    // Root posts whose reply count this batch changed, and by how much. Collected
    // rather than applied inside the loop because a reply's root is usually
    // earlier in `items` and may not be paged in yet — there is then nothing to
    // bump, and the count the next page fetch brings is authoritative anyway.
    const bumped = new Map<string, number>()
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
        // Only a reply that was just added counts. An update to a reply already
        // held — an edit, a deletion, the same envelope delivered twice — must
        // not inflate the post's total, and the count is the server's number
        // rather than something derived here.
        if (m.threadRootId) bumped.set(m.threadRootId, (bumped.get(m.threadRootId) ?? 0) + 1)
      }
    }
    for (const [rootId, n] of bumped) {
      const ri = items.findIndex((i) => i.msg.id === rootId)
      const root = ri >= 0 ? items[ri] : undefined
      if (root) {
        items[ri] = {
          ...root,
          msg: { ...root.msg, commentCount: root.msg.commentCount + n },
        } as ViewMessage
      }
    }
    messagesStore.set({ ...cur, items: sortMessages(items), watermark })
    const first = msgs[0]
    if (first) {
      void cache.cacheMessages(first.conversationId, msgs)
      // The bumped counts are part of what the next page fetch would return, and
      // a page that skips the root would otherwise leave this device's copy
      // permanently behind the server's.
      for (const rootId of bumped.keys()) {
        const root = items.find((i) => i.msg.id === rootId)
        if (root) void cache.cacheMessages(first.conversationId, [root.msg])
      }
    }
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
  enqueueVideo(
    file: FileShape,
    durationMs: number,
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const content: MessageContentShape = create(MessageContentSchema, {
      type: { case: "video", value: create(VideoContentSchema, { file, durationMs }) },
    })
    this.enqueueLocalContent(content, MessageKind.VIDEO, clientMessageId, selfId, createdAt, replyToSeq, {
      kind: "video",
      file,
      durationMs,
    })
  },
  enqueueVoice(
    file: FileShape,
    durationMs: number,
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const content: MessageContentShape = create(MessageContentSchema, {
      type: { case: "voice", value: create(VoiceContentSchema, { file, durationMs }) },
    })
    this.enqueueLocalContent(content, MessageKind.VOICE, clientMessageId, selfId, createdAt, replyToSeq, {
      kind: "voice",
      file,
      durationMs,
    })
  },
  enqueueSticker(
    file: FileShape,
    emoji: string,
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const content: MessageContentShape = create(MessageContentSchema, {
      type: { case: "sticker", value: create(StickerContentSchema, { file, emoji }) },
    })
    this.enqueueLocalContent(content, MessageKind.STICKER, clientMessageId, selfId, createdAt, replyToSeq, {
      kind: "sticker",
      file,
      emoji,
    })
  },
  enqueueGif(
    file: FileShape,
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const content: MessageContentShape = create(MessageContentSchema, {
      type: { case: "gif", value: create(GifContentSchema, { file }) },
    })
    // GIF rather than MEDIA, even though the bytes are an image either way. The
    // kind is what tells a client to animate it and what tells the server to
    // store it as a gif, and a client that only knows MEDIA would show the first
    // frame forever.
    this.enqueueLocalContent(content, MessageKind.GIF, clientMessageId, selfId, createdAt, replyToSeq, {
      kind: "gif",
      file,
    })
  },
  enqueueLocation(
    latitude: number,
    longitude: number,
    name: string,
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const content: MessageContentShape = create(MessageContentSchema, {
      type: {
        case: "location",
        value: create(LocationContentSchema, { latitude, longitude, name }),
      },
    })
    this.enqueueLocalContent(content, MessageKind.LOCATION, clientMessageId, selfId, createdAt, replyToSeq, {
      kind: "location",
      latitude,
      longitude,
      locationName: name,
    })
  },
  enqueueContact(
    userId: string,
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const content: MessageContentShape = create(MessageContentSchema, {
      type: { case: "contact", value: create(ContactContentSchema, { userId }) },
    })
    this.enqueueLocalContent(content, MessageKind.CONTACT, clientMessageId, selfId, createdAt, replyToSeq, {
      kind: "contact",
      userId,
    })
  },
  enqueuePoll(
    poll: {
      question: string
      options: { text: string; id: number }[]
      anonymous: boolean
    },
    clientMessageId: string,
    selfId: string,
    replyToSeq?: bigint,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const createdAt = BigInt(Date.now())
    const content: MessageContentShape = create(MessageContentSchema, {
      type: {
        case: "poll",
        value: create(PollContentSchema, {
          poll: create(PollSchema, {
            question: poll.question,
            options: poll.options.map((o) => create(PollOptionSchema, o)),
            closed: false,
            anonymous: poll.anonymous,
            totalVotes: 0n,
          }),
        }),
      },
    })
    this.enqueueLocalContent(content, MessageKind.POLL, clientMessageId, selfId, createdAt, replyToSeq, {
      kind: "poll",
      poll: { question: poll.question, options: poll.options, anonymous: poll.anonymous },
    })
  },
  enqueueLocalContent(
    content: MessageShape["content"],
    kind: MessageKind,
    clientMessageId: string,
    selfId: string,
    createdAt: bigint,
    replyToSeq?: bigint,
    outbox?: Omit<cache.OutboxRow, "clientMessageId" | "chatId" | "createdAt">,
  ): void {
    const cur = messagesStore.get()
    if (!cur.chatId) return
    const msg = create(MessageSchema, {
      conversationId: cur.chatId,
      clientMessageId,
      senderId: selfId,
      createdAt,
      kind,
      replyToSeq,
      content,
    })
    messagesStore.set({
      ...cur,
      items: sortMessages([
        ...cur.items,
        { msg, optimistic: true, sendStatus: "sending", order: orderCounter++ },
      ]),
    })
    const row: cache.OutboxRow = {
      clientMessageId,
      chatId: cur.chatId,
      createdAt,
      kind: outbox?.kind ?? "text",
      ...outbox,
    }
    void cache.enqueueOutbox(row)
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
  /**
   * Applies a poll snapshot (from a broadcast or an optimistic voter update)
   * onto the message. Broadcasts clear `mine` per-observer; we restamp it from
   * myPollVotes so the vote highlight survives. Anonymous polls render without
   * mine regardless. Accepts either a decoded proto Poll or a plain
   * PollSnapshot so optimistic helpers don't need the schema.
   */
  pollUpdated(conversationId: string, messageId: string, poll: PollShape | PollSnapshot): void {
    const cur = messagesStore.get()
    if (cur.chatId !== conversationId) return
    const mineOption = myPollVotes.get(messageId) ?? 0
    const mine = Boolean(mineOption)
    const stamp = poll.options.map((o) =>
      create(PollOptionSchema, {
        text: o.text,
        id: o.id,
        votes: o.votes,
        mine: !poll.anonymous && mine && o.id === mineOption,
        pct: o.pct,
      }),
    )
    const next = create(PollSchema, {
      question: poll.question,
      options: stamp,
      closed: poll.closed,
      anonymous: poll.anonymous,
      totalVotes: poll.totalVotes,
    })
    messagesStore.set({
      ...cur,
      items: cur.items.map((i) =>
        i.msg.id === messageId
          ? {
              ...i,
              msg: {
                ...i.msg,
                content: create(MessageContentSchema, {
                  type: { case: "poll", value: create(PollContentSchema, { poll: next }) },
                }),
              },
            }
          : i,
      ),
    })
    const changed = messagesStore
      .get()
      .items.filter((i) => i.msg.id === messageId)
      .map((i) => i.msg)
    if (changed.length > 0) {
      void cache.cacheMessages(conversationId, changed)
    }
  },
  rememberPollVote(messageId: string, optionId: number | undefined): void {
    if (optionId === undefined) myPollVotes.delete(messageId)
    else myPollVotes.set(messageId, optionId)
  },
  /** Whether the observing user has an active vote on the poll message. */
  myPollOption(messageId: string): number {
    return myPollVotes.get(messageId) ?? 0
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
    const peerDeliveredSeq = kind === "delivered" ? bigIntMax(cur.peerDeliveredSeq, seq) : cur.peerDeliveredSeq
    const peerReadSeq = kind === "read" ? bigIntMax(cur.peerReadSeq, seq) : cur.peerReadSeq
    const items = cur.items.map((i) => withReceipts(i, peerReadSeq, peerDeliveredSeq))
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

// ---------------------------------------------------------------------------
// jump-to-message
// ---------------------------------------------------------------------------

interface JumpState {
  /** Chat the jump belongs to, so a stale request is ignored after a switch. */
  chatId: string
  seq: bigint
  /**
   * Bumped on every request. The open conversation compares it against the one
   * it consumed so the same hit clicked twice does not scroll twice, and so a
   * request that arrives while the wrong chat is open is simply left pending.
   */
  token: number
}

export const jumpStore = createStore<JumpState>({ chatId: "", seq: 0n, token: 0 })

export const jump = {
  request(chatId: string, seq: bigint): void {
    const cur = jumpStore.get()
    jumpStore.set({ chatId, seq, token: cur.token + 1 })
  },
  /** Clears the pending request once a conversation has acted on it. */
  clear(): void {
    const cur = jumpStore.get()
    if (cur.token === 0) return
    jumpStore.set({ chatId: "", seq: 0n, token: 0 })
  },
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

export type Theme = "system" | "dark" | "light"
export type ResolvedTheme = "dark" | "light"

interface AppearanceState {
  theme: Theme
}

const APPEARANCE_KEY = "bloom.appearance"
// Deliberately still the pre-rename name: it is the on-disk key existing installs
// already hold, and reading it is what carries their theme across the rename.
const LEGACY_APPEARANCE_KEY = "morse.appearance"
const SYSTEM_THEME_QUERY = "(prefers-color-scheme: dark)"

function isTheme(value: unknown): value is Theme {
  return value === "system" || value === "dark" || value === "light"
}

function systemTheme(): ResolvedTheme {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return "light"
  return window.matchMedia(SYSTEM_THEME_QUERY).matches ? "dark" : "light"
}

export function resolveTheme(theme: Theme): ResolvedTheme {
  return theme === "system" ? systemTheme() : theme
}

function readStoredAppearance(): AppearanceState {
  let theme: Theme = "system"
  try {
    const current = localStorage.getItem(APPEARANCE_KEY)
    const raw = current ?? localStorage.getItem(LEGACY_APPEARANCE_KEY)
    if (raw) {
      const parsed = JSON.parse(raw) as { theme?: unknown }
      if (isTheme(parsed.theme)) theme = parsed.theme
      if (!current) localStorage.setItem(APPEARANCE_KEY, JSON.stringify({ theme }))
    }
  } catch {
    return { theme }
  }
  return { theme }
}

function applyAppearance(state: AppearanceState): void {
  if (typeof document === "undefined") return
  document.documentElement.setAttribute("data-theme", resolveTheme(state.theme))
}

function persistAppearance(state: AppearanceState): void {
  try {
    localStorage.setItem(APPEARANCE_KEY, JSON.stringify(state))
  } catch {
    return
  }
}

export const appearanceStore = createStore<AppearanceState>(readStoredAppearance())

applyAppearance(appearanceStore.get())

if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
  const media = window.matchMedia(SYSTEM_THEME_QUERY)
  const updateSystemTheme = (): void => {
    if (appearanceStore.get().theme === "system") applyAppearance(appearanceStore.get())
  }
  if (typeof media.addEventListener === "function") media.addEventListener("change", updateSystemTheme)
  else media.addListener(updateSystemTheme)
}

export const appearance = {
  setTheme(theme: Theme): void {
    const next = { ...appearanceStore.get(), theme }
    appearanceStore.set(next)
    persistAppearance(next)
    applyAppearance(next)
  },
}

// ---------------------------------------------------------------------------
// sidebar quick-filter chip visibility
// ---------------------------------------------------------------------------

/**
 * Which of the six built-in sidebar chips (All, Unread, Pinned, Private, Groups,
 * Channels) the user has hidden. Like wallpaper this is a client-only UI
 * preference -- it shapes the chat list but never round-trips to the server --
 * so it lives in localStorage under its own key.
 */
export interface QuickFiltersState {
  hidden: QuickFilter[]
}

const QUICK_FILTERS_KEY = "bloom.quickfilters"

function readQuickFilters(): QuickFiltersState {
  const valid = new Set(QUICK_FILTERS.map((f) => f.key))
  try {
    const raw = localStorage.getItem(QUICK_FILTERS_KEY)
    if (raw) {
      const parsed = JSON.parse(raw) as { hidden?: unknown }
      if (Array.isArray(parsed?.hidden)) {
        const hidden = parsed.hidden.filter(
          (k): k is QuickFilter => typeof k === "string" && valid.has(k as QuickFilter),
        )
        return { hidden }
      }
    }
  } catch {
    return { hidden: [] }
  }
  return { hidden: [] }
}

export const quickFiltersStore = createStore<QuickFiltersState>(readQuickFilters())

export const quickFilters = {
  toggle(key: QuickFilter): void {
    const { hidden } = quickFiltersStore.get()
    const next: QuickFiltersState = {
      hidden: hidden.includes(key) ? hidden.filter((k) => k !== key) : [...hidden, key],
    }
    quickFiltersStore.set(next)
    try {
      localStorage.setItem(QUICK_FILTERS_KEY, JSON.stringify(next))
    } catch {
      return
    }
  },
}

// ---------------------------------------------------------------------------
// chat wallpaper
// ---------------------------------------------------------------------------

/**
 * Wallpapers are a single global (per-device) preference, deliberately not
 * server-backed: `custom` is a data URL in localStorage, so it does not sync
 * across devices and is lost on a fresh profile.
 */
export type WallpaperKind = "pattern" | "black" | "snow" | "sakura" | "custom"

/** The particle overlay a wallpaper kind asks for, if any. */
export type FallingEffect = "snow" | "sakura"

export interface WallpaperStyle {
  backgroundImage?: string
  backgroundColor?: string
  effect?: FallingEffect
}

interface WallpaperState {
  kind: WallpaperKind
  custom?: string
}

const WALLPAPER_KEY = "bloom.wallpaper"

/** Bundled default pattern, copied from the app's public assets. */
export const DEFAULT_WALLPAPER_URL = "/pattern.svg"

/** Custom wallpapers live in localStorage; anything larger risks a quota throw. */
export const MAX_WALLPAPER_BYTES = 2_500_000

function isWallpaperKind(value: unknown): value is WallpaperKind {
  return value === "pattern" || value === "black" || value === "snow" || value === "sakura" || value === "custom"
}

/** A custom wallpaper is only usable if it is an inline image. */
function isWallpaperDataUrl(value: unknown): value is string {
  return typeof value === "string" && /^data:image\//.test(value)
}

function readStoredWallpaper(): WallpaperState {
  const fallback: WallpaperState = { kind: "pattern" }
  try {
    const raw = localStorage.getItem(WALLPAPER_KEY)
    if (!raw) return fallback
    const parsed = JSON.parse(raw) as { kind?: unknown; custom?: unknown }
    if (!isWallpaperKind(parsed.kind)) return fallback
    // The uploaded image is kept whatever the selected kind is, so switching to
    // snow and back does not force a re-pick. A "custom" kind without its image
    // is meaningless, so that combination degrades to the default.
    const custom = isWallpaperDataUrl(parsed.custom) ? parsed.custom : undefined
    if (parsed.kind === "custom" && custom === undefined) return fallback
    return { kind: parsed.kind, ...(custom ? { custom } : {}) }
  } catch {
    return fallback
  }
}

function persistWallpaper(state: WallpaperState): void {
  try {
    localStorage.setItem(WALLPAPER_KEY, JSON.stringify(state))
  } catch {
    return
  }
}

/**
 * Resolves a wallpaper kind to the inline style + particle effect the
 * conversation view applies. Pure, so it is unit-testable without a DOM.
 */
export function wallpaperStyle(state: WallpaperState): WallpaperStyle {
  switch (state.kind) {
    case "black":
      return { backgroundColor: "#000000" }
    case "snow":
      return { effect: "snow" }
    case "sakura":
      return { effect: "sakura" }
    case "custom":
      return isWallpaperDataUrl(state.custom)
        ? { backgroundImage: `url("${state.custom}")` }
        : { backgroundImage: `url("${DEFAULT_WALLPAPER_URL}")` }
    case "pattern":
    default:
      return { backgroundImage: `url("${DEFAULT_WALLPAPER_URL}")` }
  }
}

export const wallpaperStore = createStore<WallpaperState>(readStoredWallpaper())

function setWallpaper(next: WallpaperState): void {
  wallpaperStore.set(next)
  persistWallpaper(next)
}

export const wallpaper = {
  /**
   * Picks a gallery wallpaper. Any previously uploaded image is retained so the
   * "Custom" swatch can switch back to it without re-picking the file.
   */
  setKind(kind: WallpaperKind): void {
    const cur = wallpaperStore.get()
    // "custom" is only meaningful with an image behind it.
    const next = kind === "custom" && !isWallpaperDataUrl(cur.custom) ? "pattern" : kind
    setWallpaper({ kind: next, ...(cur.custom ? { custom: cur.custom } : {}) })
  },
  /** Stores an uploaded image as the custom wallpaper and selects it. */
  setCustom(dataUrl: string): void {
    if (!isWallpaperDataUrl(dataUrl)) return
    setWallpaper({ kind: "custom", custom: dataUrl })
  },
  /** Forgets the uploaded image and returns to the bundled default. */
  clearCustom(): void {
    setWallpaper({ kind: "pattern" })
  },
}

// ---------------------------------------------------------------------------
// media playback (the now-playing bar)
//
// Voice messages and round videos both run through this one slice: exactly one
// clip plays at a time and the bar on top of the shell is the transport for
// whatever that is. Voice plays on a single shared <audio> element owned here;
// a round video needs its picture, so its bubble's <video> is *registered* as
// the active surface and driven through the same actions. The playlist is the
// open chat's media messages, in list order.
// ---------------------------------------------------------------------------

export type PlaybackKind = "voice" | "video"

export interface PlaybackTrack {
  /** Stable identity: `${chatId}/${messageId}`. */
  key: string
  chatId: string
  kind: PlaybackKind
  /** Label shown in the now-playing bar (the conversation's name/peer). */
  title: string
  fileId: string
  /** Recorder-measured duration in milliseconds. */
  durationMs: number
}

interface PlaybackState {
  /** Open chat's media messages; the prev/next playlist. */
  playlist: PlaybackTrack[]
  /** The track on the active surface, or undefined once stopped. */
  track?: PlaybackTrack
  playing: boolean
  elapsedMs: number
  /** 0..1, persisted across sessions. */
  volume: number
  /** Key of the track whose last load failed, driving the bubble's retry. */
  failed?: string
}

const VOLUME_KEY = "bloom.volume"

function readVolume(): number {
  try {
    const v = Number(localStorage.getItem(VOLUME_KEY))
    return Number.isFinite(v) && v >= 0 && v <= 1 ? v : 1
  } catch {
    return 1
  }
}

export const playbackStore = createStore<PlaybackState>({
  playlist: [],
  playing: false,
  elapsedMs: 0,
  volume: readVolume(),
})

// The active media element. Voice always plays on one shared <audio> created
// lazily (the node test env has no DOM). A round video registers its bubble's
// <video> as the surface so the bar's controls reach the picture; a video
// track whose bubble is not in the viewport falls back to the shared <audio>,
// so its sound is still owned and controllable until the bubble scrolls back
// in and adoptVideo takes over.
const wired = new WeakSet<EventTarget>()
let playbackAudio: HTMLAudioElement | undefined
let videoSurface: { trackKey: string; el: HTMLVideoElement } | undefined
let lastEl: HTMLMediaElement | undefined

function getAudio(): HTMLAudioElement {
  if (playbackAudio) return playbackAudio
  const el = new Audio()
  el.preload = "metadata"
  el.volume = playbackStore.get().volume
  wireMedia(el)
  playbackAudio = el
  return el
}

/**
 * Attaches the store's media listeners once per element. Kept off the React
 * cascade: the <audio> never renders, and a bubble's <video> feeds the bar
 * through this too instead of duplicating handlers as element props.
 */
function wireMedia(el: HTMLMediaElement): void {
  if (wired.has(el)) return
  wired.add(el)
  el.addEventListener("timeupdate", () => {
    const t = playbackStore.get().track
    if (t?.key)
      playbackStore.set((s) =>
        s.track?.key === t.key ? { ...s, elapsedMs: Math.round(el.currentTime * 1000) } : s,
      )
  })
  el.addEventListener("play", () =>
    playbackStore.set((s) => (s.track ? { ...s, playing: true, failed: undefined } : s)),
  )
  el.addEventListener("pause", () =>
    playbackStore.set((s) => (s.track ? { ...s, playing: false } : s)),
  )
  el.addEventListener("error", () =>
    playbackStore.set((s) => ({ ...s, playing: false, failed: s.track?.key })),
  )
  // A finished clip rolls on to the next message in the open chat; at the end
  // of the run the bar clears. Round-video bubbles keep `loop`, so their ended
  // never fires and a clip replays itself until the user or the bar stops it.
  el.addEventListener("ended", () => {
    const s = playbackStore.get()
    const i = s.playlist.findIndex((t) => t.key === s.track?.key)
    const next = i >= 0 ? s.playlist[i + 1] : undefined
    if (next) void playByFileId(next)
    else stopPlayback()
  })
}

/**
 * The element a track plays on. Voice lands on the shared <audio>; a round
 * video whose bubble is in view uses that bubble's <video>, otherwise its
 * sound plays on the shared <audio> until the bubble scrolls back into view
 * and registerVideo adopts it.
 */
function elementFor(track: PlaybackTrack): HTMLMediaElement {
  if (track.kind === "video" && videoSurface?.trackKey === track.key) return videoSurface.el
  // A visible bubble that was the surface for a different track is paused as a
  // side effect of startInto ceding; nothing else holds a picture.
  return getAudio()
}

function stopPlayback(): void {
  if (lastEl) {
    lastEl.pause()
    if (lastEl === playbackAudio) {
      lastEl.removeAttribute("src")
      try {
        lastEl.load()
      } catch {
        /* no src means there is nothing to load */
      }
    }
  }
  // A stopped transport owns no surface: the bar clears, and the next track
  // re-claims the element it starts on.
  videoSurface = undefined
  lastEl = undefined
  playbackStore.set((s) => ({
    ...s,
    track: undefined,
    playing: false,
    elapsedMs: 0,
    failed: undefined,
  }))
}

/** Commits a track choice to the store; the bar and bubbles switch at once. */
function commit(track: PlaybackTrack): void {
  playbackStore.set((s) => ({ ...s, track, elapsedMs: 0, playing: true, failed: undefined }))
}

/**
 * Points an element at a resolved blob URL and starts it, ceding the surface
 * from whatever played before. The one place a track actually starts sounding.
 */
function startInto(track: PlaybackTrack, el: HTMLMediaElement, url: string): void {
  if (lastEl && lastEl !== el) lastEl.pause()
  wireMedia(el)
  el.volume = playbackStore.get().volume
  lastEl = el
  if (el.src !== url) {
    el.src = url
  } else {
    // Replaying the same clip, or retrying after a decode error, needs a real
    // reload; assigning the same src again would be a no-op.
    try {
      el.load()
    } catch {
      /* the previous healthy playback is fine to reuse */
    }
  }
  el.currentTime = 0
  el.play().catch(() => playbackStore.set((s) => ({ ...s, playing: false, failed: track.key })))
}

async function playByFileId(track: PlaybackTrack): Promise<void> {
  // Commit the choice right away so the bubble and the bar switch the instant
  // the user skips; the download only decides when the sound starts.
  commit(track)
  const url = await api.fileBlobUrl(track.fileId).catch(() => undefined)
  // The playlist may have moved on, or playback stopped, while the file
  // downloaded; the fetch must not resurrect a stale track.
  if (playbackStore.get().track?.key !== track.key) return
  if (!url) {
    playbackStore.set((s) => ({ ...s, playing: false, failed: track.key }))
    return
  }
  startInto(track, elementFor(track), url)
}

export const playback = {
  /** Replaces the open chat's playlist; a running track from elsewhere stops. */
  setPlaylist(playlist: PlaybackTrack[]): void {
    const s = playbackStore.get()
    if (s.track && !playlist.some((t) => t.key === s.track!.key)) stopPlayback()
    playbackStore.set({ ...playbackStore.get(), playlist })
  },
  /** Starts a voice track from its already-resolved blob URL. */
  play(track: PlaybackTrack, url: string): void {
    commit(track)
    startInto(track, getAudio(), url)
  },
  /** Starts a round video on its bubble's <video> and claims it as the bar's surface. */
  playVideo(track: PlaybackTrack, el: HTMLVideoElement, url: string): void {
    // A caller that has no mounted element yet must not commit a track no
    // surface can carry; the bubble mounts the <video> first and retries.
    if (!el) return
    videoSurface = { trackKey: track.key, el }
    commit(track)
    startInto(track, el, url)
  },
  /**
   * Adopts a round-video bubble that scrolls into view while its own track is
   * already playing on the hidden fallback: progress and volume transfer, the
   * fallback yields, and the picture resumes where the sound was.
   */
  registerVideo(track: PlaybackTrack, el: HTMLVideoElement): void {
    if (!el) return
    wireMedia(el)
    const s = playbackStore.get()
    if (s.track?.key !== track.key || !s.playing) return
    if (videoSurface?.trackKey === track.key || lastEl === el) return
    if (lastEl) lastEl.pause()
    el.volume = s.volume
    el.currentTime = s.elapsedMs / 1000
    videoSurface = { trackKey: track.key, el }
    lastEl = el
    void el
      .play()
      .catch(() => playbackStore.set((q) => ({ ...q, playing: false, failed: track.key })))
  },
  /** A bubble leaving the list drops its surface; playback stops with it. */
  unregisterVideo(track: PlaybackTrack, el: HTMLVideoElement): void {
    if (videoSurface?.trackKey !== track.key || lastEl !== el) return
    stopPlayback()
  },
  pause(): void {
    lastEl?.pause()
  },
  resume(): void {
    const s = playbackStore.get()
    if (!s.track || !lastEl) return
    void lastEl.play().catch(() => undefined)
  },
  /** Pauses a running track, resumes a paused one. */
  toggle(): void {
    if (playbackStore.get().playing) playback.pause()
    else playback.resume()
  },
  seek(ms: number): void {
    if (!lastEl || !playbackStore.get().track) return
    lastEl.currentTime = Math.max(0, ms / 1000)
    playbackStore.set((s) => ({ ...s, elapsedMs: ms }))
  },
  setVolume(v: number): void {
    const next = Math.max(0, Math.min(1, v))
    if (lastEl) lastEl.volume = next
    try {
      localStorage.setItem(VOLUME_KEY, String(next))
    } catch {
      /* node tests have no storage; the setting simply does not persist */
    }
    playbackStore.set((s) => ({ ...s, volume: next }))
  },
  /** Moves within the playlist; wraps rather than stopping at either end. */
  skip(dir: 1 | -1): void {
    const s = playbackStore.get()
    if (s.playlist.length < 2) return
    const i = s.playlist.findIndex((t) => t.key === s.track?.key)
    const j = ((i < 0 ? 0 : i + dir) + s.playlist.length) % s.playlist.length
    const next = s.playlist[j]
    if (next) void playByFileId(next)
  },
  /** Stops playback and clears the bar. */
  stop(): void {
    stopPlayback()
  },
}

// ---------------------------------------------------------------------------
// chat info (groups and channels)
// ---------------------------------------------------------------------------
//
// One slice backs the info panel of whichever group or channel is open. The
// server is the authority for authority: `myPermissions` and each member's
// `permissions` arrive resolved, and nothing in this slice or the UI derives a
// capability from a role name. Actions send the intent and, on refusal, leave
// the state untouched and surface the error — a control the client should not
// have offered is a missing control, not a 403 the user reads.

export type MemberItem = api.MemberDTO
export type InviteItem = api.InviteLinkDTO
export type JoinRequestItem = api.JoinRequestDTO

interface ChatInfoState {
  chatId?: string
  info?: api.ChatInfoDTO
  /** Accumulated across pages; `hasMoreMembers` says whether more exist. */
  members: MemberItem[]
  links: InviteItem[]
  requests: JoinRequestItem[]
  permissions: string[]
  loading: boolean
  saving: boolean
  linksLoading: boolean
  requestsLoading: boolean
  /** The one-time token from the most recent link creation, shown once. */
  freshToken?: string
  error?: string
}

const emptyChatInfo: ChatInfoState = {
  chatId: undefined,
  info: undefined,
  members: [],
  links: [],
  requests: [],
  permissions: [],
  loading: false,
  saving: false,
  linksLoading: false,
  requestsLoading: false,
  freshToken: undefined,
  error: undefined,
}

export const chatInfoStore = createStore<ChatInfoState>({ ...emptyChatInfo })

/** The one permission list, shared by every group panel in the session. */
let permissionCatalogue: string[] | undefined

function errorText(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback
}

export const chatInfo = {
  /**
   * Loads the panel for a chat. Switching chats resets first so the previous
   * chat's members are never on screen under the new chat's title, even for the
   * moment before the fetch lands.
   */
  async load(chatId: string, page?: { limit?: number; offset?: number }): Promise<void> {
    const epoch = accountEpoch
    chatInfoStore.set({ ...emptyChatInfo, chatId, loading: true })
    try {
      const [info, permissions] = await Promise.all([
        api.getChatInfo(chatId, page),
        chatInfo.loadPermissions(),
      ])
      if (epoch !== accountEpoch) return
      // A slow response for a chat the user has since left must not overwrite
      // the panel they are now looking at.
      if (chatInfoStore.get().chatId !== chatId) return
      chatInfoStore.set({
        ...chatInfoStore.get(),
        info,
        members: [...info.members],
        permissions,
        loading: false,
      })
      // The invite and request panes are separate permissions from reading the
      // panel, so each is only fetched when the caller holds the matching one.
      if (info.myPermissions.includes("can_manage_invite_links")) {
        void chatInfo.loadLinks(chatId)
      }
      if (info.myPermissions.includes("can_review_join_requests")) {
        void chatInfo.loadRequests(chatId)
      }
    } catch (err) {
      if (epoch !== accountEpoch) return
      if (chatInfoStore.get().chatId !== chatId) return
      chatInfoStore.set({
        ...chatInfoStore.get(),
        loading: false,
        error: errorText(err, "failed to load chat info"),
      })
    }
  },

  /** Cached across chats: the vocabulary is the same for the whole session. */
  async loadPermissions(): Promise<string[]> {
    const epoch = accountEpoch
    if (permissionCatalogue) return permissionCatalogue
    try {
      const permissions = await api.listPermissions()
      if (epoch !== accountEpoch) return []
      permissionCatalogue = permissions
    } catch {
      if (epoch !== accountEpoch) return []
      // A missing catalogue costs the editor its pickers, not the panel, so the
      // failure is swallowed and the empty list is simply what the UI renders.
      permissionCatalogue = []
    }
    return permissionCatalogue
  },

  /** Appends the next member page, keyed by how many are already held. */
  async loadMoreMembers(): Promise<void> {
    const epoch = accountEpoch
    const { chatId, info, members } = chatInfoStore.get()
    if (!chatId || !info?.hasMoreMembers) return
    try {
      const page = await api.getChatInfo(chatId, { offset: members.length })
      if (epoch !== accountEpoch) return
      if (chatInfoStore.get().chatId !== chatId) return
      const cur = chatInfoStore.get()
      chatInfoStore.set({
        ...cur,
        // De-duplicating by id covers a roster that shifted between pages, where
        // the offset walk can repeat a member whose changed role would otherwise
        // appear twice.
        members: dedupeMembers([...members, ...page.members]),
        // Only the pagination facts move; `info.members` stays the server's first
        // page so the two never disagree about what page zero contained.
        info: {
          ...info,
          memberCount: page.memberCount,
          hasMoreMembers: page.hasMoreMembers,
        },
      })
    } catch {
      if (epoch !== accountEpoch) return
      // Leave the loaded pages in place: a failed extra page is not a reason to
      // drop the members already on screen.
    }
  },

  async loadLinks(chatId: string): Promise<void> {
    const epoch = accountEpoch
    chatInfoStore.set({ ...chatInfoStore.get(), linksLoading: true })
    try {
      const links = await api.listInviteLinks(chatId)
      if (epoch !== accountEpoch) return
      if (chatInfoStore.get().chatId !== chatId) return
      chatInfoStore.set({ ...chatInfoStore.get(), links, linksLoading: false })
    } catch (err) {
      if (epoch !== accountEpoch) return
      if (chatInfoStore.get().chatId !== chatId) return
      chatInfoStore.set({
        ...chatInfoStore.get(),
        linksLoading: false,
        error: errorText(err, "failed to load invite links"),
      })
    }
  },

  async loadRequests(chatId: string): Promise<void> {
    const epoch = accountEpoch
    chatInfoStore.set({ ...chatInfoStore.get(), requestsLoading: true })
    try {
      const requests = await api.listJoinRequests(chatId)
      if (epoch !== accountEpoch) return
      if (chatInfoStore.get().chatId !== chatId) return
      chatInfoStore.set({ ...chatInfoStore.get(), requests, requestsLoading: false })
    } catch (err) {
      if (epoch !== accountEpoch) return
      if (chatInfoStore.get().chatId !== chatId) return
      chatInfoStore.set({
        ...chatInfoStore.get(),
        requestsLoading: false,
        error: errorText(err, "failed to load join requests"),
      })
    }
  },

  /**
   * Mints a link and keeps its token in the store. The token is the only copy
   * the server will ever produce, so it stays here until the user dismisses the
   * dialog that shows it; `clearFreshToken` is how that dismissal is signalled.
   */
  async createLink(
    input: { label?: string; requires_approval?: boolean; max_uses?: number; expires_in_seconds?: number },
  ): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId } = chatInfoStore.get()
    if (!chatId) return false
    chatInfoStore.set({ ...chatInfoStore.get(), saving: true, error: undefined })
    try {
      const res = await api.createInviteLink(chatId, input)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        links: [res.link, ...chatInfoStore.get().links],
        freshToken: res.token,
        saving: false,
      })
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        saving: false,
        error: errorText(err, "failed to create invite link"),
      })
      return false
    }
  },

  clearFreshToken(): void {
    chatInfoStore.set({ ...chatInfoStore.get(), freshToken: undefined })
  },

  async revokeLink(linkId: string): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId, links } = chatInfoStore.get()
    if (!chatId) return false
    try {
      await api.revokeInviteLink(chatId, linkId)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        links: links.filter((l) => l.id !== linkId),
      })
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), error: errorText(err, "failed to revoke link") })
      return false
    }
  },

  async decideRequest(requestId: string, approve: boolean): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId, requests } = chatInfoStore.get()
    if (!chatId) return false
    try {
      await api.decideJoinRequest(chatId, requestId, approve)
      if (epoch !== accountEpoch) return false
      // A decided request leaves the queue, and an approved applicant joins the
      // roster — so the member list is re-read rather than patched.
      chatInfoStore.set({
        ...chatInfoStore.get(),
        requests: requests.filter((r) => r.id !== requestId),
      })
      await chatInfo.reloadMembers()
      if (epoch !== accountEpoch) return false
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), error: errorText(err, "failed to decide request") })
      return false
    }
  },

  async reloadMembers(): Promise<void> {
    const epoch = accountEpoch
    const { chatId } = chatInfoStore.get()
    if (!chatId) return
    try {
      const fresh = await api.getChatInfo(chatId, { limit: 100 })
      if (epoch !== accountEpoch) return
      if (chatInfoStore.get().chatId !== chatId) return
      chatInfoStore.set({ ...chatInfoStore.get(), info: fresh, members: fresh.members })
    } catch {
      if (epoch !== accountEpoch) return
      // Best effort: the panel keeps the roster it has.
    }
  },

  async updateMeta(patch: { title?: string; description?: string; slow_mode_seconds?: number }): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId, info } = chatInfoStore.get()
    if (!chatId) return false
    chatInfoStore.set({ ...chatInfoStore.get(), saving: true, error: undefined })
    // Patched locally so the field does not snap back while the request is in
    // flight; reverted from the server's answer if the write is refused.
    const prev = info
    if (info) {
      chatInfoStore.set({ ...chatInfoStore.get(), info: { ...info, ...patch } })
    }
    try {
      await api.updateChatMeta(chatId, patch)
      if (epoch !== accountEpoch) return false
      // The chat list shows the title too, so both surfaces are corrected.
      if (patch.title !== undefined) chats.patch(chatId, { title: patch.title })
      chatInfoStore.set({ ...chatInfoStore.get(), saving: false })
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        info: prev,
        saving: false,
        error: errorText(err, "failed to save"),
      })
      return false
    }
  },

  /**
   * Turns a channel's discussions on or off.
   *
   * The switch is patched locally so it does not snap back mid-request, but the
   * value is then taken from the server's response rather than kept: the write
   * can be refused for a permission this client never had, and adopting the
   * server's answer is what keeps an admin from looking at a switch that says
   * "on" while every reply is being rejected.
   */
  async setDiscussions(enabled: boolean): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId, info } = chatInfoStore.get()
    if (!chatId || !info) return false
    chatInfoStore.set({ ...chatInfoStore.get(), saving: true, error: undefined })
    if (info) {
      chatInfoStore.set({
        ...chatInfoStore.get(),
        info: { ...info, discussionsEnabled: enabled },
      })
    }
    try {
      const res = await api.setDiscussionsEnabled(chatId, enabled)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        info: { ...info, discussionsEnabled: res },
        saving: false,
      })
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        info,
        saving: false,
        error: errorText(err, "failed to save"),
      })
      return false
    }
  },

  /**
   * Changes one member's rank. The role is echoed in the member row, so it is
   * patched in place; the write still goes first-class through the server, which
   * is what enforces the strict lower-rank rule and refuses a client that tried
   * to promote its way up.
   */
  async setRole(userId: string, role: string): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId, members } = chatInfoStore.get()
    if (!chatId) return false
    chatInfoStore.set({ ...chatInfoStore.get(), saving: true, error: undefined })
    const prev = members
    chatInfoStore.set({
      ...chatInfoStore.get(),
      members: members.map((m) => (m.userId === userId ? { ...m, role } : m)),
    })
    try {
      await api.setMemberRole(chatId, userId, role)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), saving: false })
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        members: prev,
        saving: false,
        error: errorText(err, "failed to change role"),
      })
      return false
    }
  },

  /**
   * Grants and revokes in one call, then re-reads the member because the
   * effective set is the server's to compute: a grant in a channel can be
   * blocked by the kind's rank floor, so the client cannot predict the result
   * it is about to display.
   */
  async setPermissions(userId: string, grant: string[], revoke: string[]): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId } = chatInfoStore.get()
    if (!chatId) return false
    chatInfoStore.set({ ...chatInfoStore.get(), saving: true, error: undefined })
    try {
      await api.setMemberPerms(chatId, userId, grant, revoke)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), saving: false })
      await chatInfo.reloadMembers()
      if (epoch !== accountEpoch) return false
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        saving: false,
        error: errorText(err, "failed to change permissions"),
      })
      return false
    }
  },

  async addMembers(userIds: string[]): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId } = chatInfoStore.get()
    if (!chatId || userIds.length === 0) return false
    chatInfoStore.set({ ...chatInfoStore.get(), saving: true, error: undefined })
    try {
      await api.addMembers(chatId, userIds)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), saving: false })
      await chatInfo.reloadMembers()
      if (epoch !== accountEpoch) return false
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        saving: false,
        error: errorText(err, "failed to add members"),
      })
      return false
    }
  },

  async removeMember(userId: string): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId } = chatInfoStore.get()
    if (!chatId) return false
    try {
      await api.removeMember(chatId, userId)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({
        ...chatInfoStore.get(),
        members: chatInfoStore.get().members.filter((m) => m.userId !== userId),
      })
      await chatInfo.reloadMembers()
      if (epoch !== accountEpoch) return false
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), error: errorText(err, "failed to remove member") })
      return false
    }
  },

  async transfer(userId: string): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId } = chatInfoStore.get()
    if (!chatId) return false
    try {
      await api.transferOwnership(chatId, userId)
      if (epoch !== accountEpoch) return false
      // Both roles moved, so nothing local about either member is trustworthy.
      await chatInfo.reloadMembers()
      if (epoch !== accountEpoch) return false
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), error: errorText(err, "failed to transfer ownership") })
      return false
    }
  },

  /**
   * Leaves the chat. There is no local removal afterwards: the server has
   * already broadcast the removal, and the chat list drops it.
   */
  async leave(): Promise<boolean> {
    const epoch = accountEpoch
    const { chatId } = chatInfoStore.get()
    if (!chatId) return false
    try {
      await api.leaveGroup(chatId)
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...emptyChatInfo })
      return true
    } catch (err) {
      if (epoch !== accountEpoch) return false
      chatInfoStore.set({ ...chatInfoStore.get(), error: errorText(err, "failed to leave") })
      return false
    }
  },

  clearError(): void {
    chatInfoStore.set({ ...chatInfoStore.get(), error: undefined })
  },

  reset(): void {
    chatInfoStore.set({ ...emptyChatInfo })
  },
}

function dedupeMembers(members: MemberItem[]): MemberItem[] {
  const byId = new Map<string, MemberItem>()
  for (const m of members) byId.set(m.userId, m)
  return [...byId.values()]
}
