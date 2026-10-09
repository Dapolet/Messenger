import Dexie from "dexie"
import type { File as FileShape, Message, Poll, User } from "@bloom/shared"
import type { TextEntityInput } from "./bloom"
import type { ChatItem } from "./stores"
import { coerceDate } from "./ui/helpers"

// offline.ts — Dexie-backed local cache + persistent outbox.
//
// Tables:
//   chats    (id)             whole ChatItem rows.
//   messages ([chatId+seqKey]) server messages per conversation; messageId
//                              index for id-based removal. seqKey is a
//                              zero-padded 16-hex encoding of the uint64 seq so
//                              the key stays a valid IndexedDB composite string
//                              with lexicographic order == numeric order.
//   users    (id)             User rows for offline peer/sender display.
//   outbox   (clientMessageId) optimistic sends awaiting replay.
//   drafts   (chatId)         per-chat draft text.
//   meta     (key)            misc kv (reserved).
//
// IndexedDB keys must be number/string/Date/Array — BigInt is NOT a valid key
// (and fake-indexeddb cannot even clone it), so every stored value passes
// through a BigInt/Date-safe JSON round-trip (`revive`).
//
// Everything is best-effort: if IndexedDB is unavailable (SSR/node test env)
// every call degrades to a no-op, so in-memory behavior is unchanged.

const DB_NAME = "bloom"
const MAX_UINT64 = 18446744073709551615n
const SEQ_WIDTH = 16

export interface OutboxRow {
  clientMessageId: string
  chatId: string
  kind: "text" | "media" | "forward" | "voice" | "video" | "sticker" | "gif" | "location" | "contact" | "poll"
  text?: string
  file?: FileShape
  caption?: string
  replyToSeq?: bigint
  /** Entities derived by the composer; replayed word-for-word with the text. */
  entities?: TextEntityInput[]
  /** Forward rows: where the copy is taken from. */
  sourceChatId?: string
  sourceMessageId?: string
  /** Voice and video rows: recorder-measured duration in milliseconds. */
  durationMs?: number
  /** Sticker rows: the emoji depicted by the artwork. */
  emoji?: string
  /** Location rows: GPS pin + optional label. */
  latitude?: number
  longitude?: number
  locationName?: string
  /** Contact rows: the shared Bloom user. */
  userId?: string
  /** Poll rows: question/options/anonymous as composed — server renumbers ids. */
  poll?: { question: string; options: { text: string; id: number }[]; anonymous: boolean }
  createdAt: bigint
}

interface ChatRow {
  id: string
  data: ChatItem
}

interface MessageRow {
  chatId: string
  seqKey: string
  messageId: string
  data: Message
}

interface UserRow {
  id: string
  data: User
}

interface DraftRow {
  chatId: string
  draft: string
}

interface MetaRow {
  key: string
  value: unknown
}

/** Encode a uint64 as a fixed-width lowercase hex string (key-safe, order-preserving). */
function seqKeyOf(seq: bigint): string {
  return seq.toString(16).padStart(SEQ_WIDTH, "0")
}

const SEQ_LOW = "0".repeat(SEQ_WIDTH)
const SEQ_HIGH = "f".repeat(SEQ_WIDTH)

// BigInt/Date-safe JSON: IndexedDB keys reject BigInt, and fake-indexeddb
// cannot structured-clone it either, so all values are serialized with tags.
function toJsonSafe<T>(value: T): T {
  return JSON.parse(
    JSON.stringify(value, (_key, v) => {
      if (typeof v === "bigint") return { $big: v.toString() }
      if (v instanceof Date) return { $date: v.toISOString() }
      return v
    }),
    (_key, v) => {
      if (v && typeof v === "object" && "$big" in v && typeof v.$big === "string")
        return BigInt(v.$big)
      if (v && typeof v === "object" && "$date" in v && typeof v.$date === "string")
        return new Date(v.$date)
      return v
    },
  ) as T
}

let db: Dexie | undefined
let initialized = false
let account = "legacy"

function discardPendingWrites(): void {
  if (msgTimer !== undefined) clearTimeout(msgTimer)
  if (chatTimer !== undefined) clearTimeout(chatTimer)
  msgTimer = undefined
  chatTimer = undefined
  msgRows = []
  pendingChats = undefined
}

/** Switch accounts before allowing their stores to read or write caches. */
export function setAccount(id: string | undefined): void {
  discardPendingWrites()
  db?.close()
  db = undefined
  initialized = false
  account = id === undefined ? "signed-out" : encodeURIComponent(id)
}

function init(): Dexie | undefined {
  if (initialized) return db
  initialized = true
  if (typeof indexedDB === "undefined") return undefined
  try {
    db = new Dexie(`${DB_NAME}:${account}`)
    db.version(1).stores({
      chats: "id",
      messages: "[chatId+seqKey], messageId",
      users: "id",
      outbox: "clientMessageId",
      drafts: "chatId",
      meta: "key",
    })
  } catch {
    db = undefined
  }
  return db
}

// --- write coalescing for messages (WS pushes come in bursts) ---------------

let msgRows: MessageRow[] = []
let msgTimer: ReturnType<typeof setTimeout> | undefined

function flushMessagesSync(): void {
  msgTimer = undefined
  const rows = msgRows
  msgRows = []
  const d = init()
  if (!d || rows.length === 0) return
  void d
    .table<MessageRow>("messages")
    .bulkPut(rows.map((r) => ({ ...r, data: toJsonSafe(r.data) })))
    .catch(() => {})
}

function enqueueMessageRows(rows: MessageRow[]): void {
  msgRows.push(...rows)
  if (msgRows.length >= 250) {
    flushMessagesSync()
    return
  }
  if (msgTimer === undefined) msgTimer = setTimeout(flushMessagesSync, 800)
}

// --- chats ------------------------------------------------------------------

let chatTimer: ReturnType<typeof setTimeout> | undefined
let pendingChats: ChatItem[] | undefined

export function cacheChats(items: ChatItem[]): void {
  pendingChats = items
  if (chatTimer !== undefined) return
  chatTimer = setTimeout(() => {
    chatTimer = undefined
    void persistChatRows()
  }, 400)
}

function persistChatRows(): Promise<void> {
  const d = init()
  const rows = pendingChats
  pendingChats = undefined
  if (!d || !rows) return Promise.resolve()
  return d
    .table<ChatRow>("chats")
    .bulkPut(rows.map((i) => ({ id: i.id, data: toJsonSafe(i) })))
    .then(() => undefined)
    .catch(() => {})
}

export async function getCachedChats(): Promise<ChatItem[]> {
  const d = init()
  if (!d) return []
  try {
    const rows = await d.table<ChatRow>("chats").toArray()
    return rows.map((r) => {
      const item = toJsonSafe<ChatItem>(r.data)
      return {
        ...item,
        lastMessageAt: coerceDate(item.lastMessageAt),
        mutedUntil: coerceDate(item.mutedUntil),
      }
    })
  } catch {
    return []
  }
}

// --- users ------------------------------------------------------------------

export async function cacheUsers(users: User[]): Promise<void> {
  const d = init()
  if (!d || users.length === 0) return
  try {
    await d
      .table<UserRow>("users")
      .bulkPut(users.map((u) => ({ id: u.id, data: toJsonSafe(u) })))
  } catch {
    /* best-effort */
  }
}

export async function getCachedUsers(ids: string[]): Promise<User[]> {
  const d = init()
  if (!d || ids.length === 0) return []
  try {
    const rows = await d.table<UserRow>("users").bulkGet(ids)
    return rows
      .filter((r): r is UserRow => Boolean(r))
      .map((r) => toJsonSafe<User>(r.data))
  } catch {
    return []
  }
}

// --- messages ---------------------------------------------------------------

export async function cacheMessages(chatId: string, msgs: Message[]): Promise<void> {
  if (msgs.length === 0) return
  const d = init()
  if (!d) return
  const rows = msgs
    .filter((m) => m.seq > 0n && m.id !== "")
    .map((m) => ({
      chatId,
      seqKey: seqKeyOf(m.seq),
      messageId: m.id,
      data: m,
    }))
  if (rows.length === 0) return
  enqueueMessageRows(rows)
}

export async function removeMessage(chatId: string, messageId: string): Promise<void> {
  const d = init()
  if (!d) return
  void chatId
  try {
    await d
      .table<MessageRow>("messages")
      .where("messageId")
      .equals(messageId)
      .delete()
  } catch {
    /* best-effort */
  }
}

export async function getCachedRecent(
  chatId: string,
  limit = 50,
): Promise<{ rows: Message[]; watermark: bigint }> {
  const d = init()
  if (!d) return { rows: [], watermark: 0n }
  try {
    const collected: MessageRow[] = []
    await d
      .table<MessageRow>("messages")
      .where("[chatId+seqKey]")
      .between([chatId, SEQ_LOW], [chatId, SEQ_HIGH], true, true)
      .reverse()
      .limit(limit)
      .each((r) => collected.push(r))
    const messages = collected.slice().reverse().map((r) => toJsonSafe<Message>(r.data))
    const watermark = messages.reduce((acc, m) => (m.seq > acc ? m.seq : acc), 0n)
    return { rows: messages, watermark }
  } catch {
    return { rows: [], watermark: 0n }
  }
}

export async function getCachedBefore(
  chatId: string,
  beforeSeq: bigint,
  limit = 50,
): Promise<{ rows: Message[]; watermark: bigint }> {
  const d = init()
  if (!d || beforeSeq <= 1n) return { rows: [], watermark: 0n }
  try {
    const collected: MessageRow[] = []
    await d
      .table<MessageRow>("messages")
      .where("[chatId+seqKey]")
      .between([chatId, SEQ_LOW], [chatId, seqKeyOf(beforeSeq - 1n)], true, true)
      .reverse()
      .limit(limit)
      .each((r) => collected.push(r))
    const messages = collected.slice().reverse().map((r) => toJsonSafe<Message>(r.data))
    const watermark = messages.reduce((acc, m) => (m.seq > acc ? m.seq : acc), 0n)
    return { rows: messages, watermark }
  } catch {
    return { rows: [], watermark: 0n }
  }
}

// --- drafts -----------------------------------------------------------------

export async function setCachedDraft(chatId: string, draft: string): Promise<void> {
  const d = init()
  if (!d) return
  try {
    await d.table<DraftRow>("drafts").put({ chatId, draft })
  } catch {
    /* best-effort */
  }
}

export async function getCachedDrafts(): Promise<{ chatId: string; draft: string }[]> {
  const d = init()
  if (!d) return []
  try {
    const rows = await d.table<DraftRow>("drafts").toArray()
    return rows.map((r) => ({ chatId: r.chatId, draft: r.draft }))
  } catch {
    return []
  }
}

// --- outbox -----------------------------------------------------------------

export async function enqueueOutbox(row: OutboxRow): Promise<void> {
  const d = init()
  if (!d) return
  try {
    await d.table<OutboxRow>("outbox").put(toJsonSafe(row))
  } catch {
    /* best-effort */
  }
}

export async function removeOutbox(clientMessageId: string): Promise<void> {
  const d = init()
  if (!d) return
  try {
    await d.table<OutboxRow>("outbox").delete(clientMessageId)
  } catch {
    /* best-effort */
  }
}

export async function listOutbox(): Promise<OutboxRow[]> {
  const d = init()
  if (!d) return []
  try {
    const rows = await d.table<OutboxRow>("outbox").toArray()
    return rows.map((r) => toJsonSafe<OutboxRow>(r))
  } catch {
    return []
  }
}

// --- lifecycle --------------------------------------------------------------

/** Write any coalesced rows immediately (e.g. on going offline). Async so
 * tests can wait for the write to land before reading. */
export async function flush(): Promise<void> {
  const jobs: Promise<void>[] = []
  if (msgTimer !== undefined) {
    clearTimeout(msgTimer)
    msgTimer = undefined
  }
  if (chatTimer !== undefined) {
    clearTimeout(chatTimer)
    chatTimer = undefined
  }
  const d = init()
  if (d && msgRows.length > 0) {
    const rows = msgRows
    msgRows = []
    jobs.push(
      d
        .table<MessageRow>("messages")
        .bulkPut(rows.map((r) => ({ ...r, data: toJsonSafe(r.data) })))
        .then(() => undefined)
        .catch(() => {}),
    )
  }
  if (d && pendingChats !== undefined) {
    jobs.push(persistChatRows())
  }
  await Promise.all(jobs)
}

export async function clearCache(): Promise<void> {
  discardPendingWrites()
  const d = init()
  if (!d) return
  try {
    await Promise.all(d.tables.map((t) => t.clear()))
  } catch {
    /* best-effort */
  }
}