import { File as FileShape, MediaKind, Message } from "@bloom/shared"
import type { KeyboardRow, User } from "@bloom/shared"
import i18n from "../i18n"

export function msgText(msg: Message): string {
  const content = msg.content
  if (content?.type.case === "text") return content.type.value?.text ?? ""
  if (content?.type.case === "media") return content.type.value?.caption ?? ""
  // An inline-keyboard message is a text message with buttons attached, and its
  // text half is a full TextContent. Without this arm a bot's reply reads as an
  // empty row: no reply quote, no search hit, no "you said" line.
  if (content?.type.case === "inlineKeyboard") return content.type.value?.text?.text ?? ""
  return ""
}

/**
 * Buttons attached to a message, if any.
 *
 * The rows are returned as-is rather than flattened, because the bot authored
 * the row grouping as a layout decision (up to 4 across) and the bubble is the
 * only place that knows the available width. Flattening here would throw away
 * the only signal the bot had about how its buttons should sit.
 */
export function msgKeyboard(msg: Message): KeyboardRow[] {
  const content = msg.content
  if (content?.type.case !== "inlineKeyboard") return []
  return content.type.value?.inlineKeyboard ?? []
}

/** Media attachment of a message, if any. */
export function msgMedia(msg: Message): { file?: FileShape; caption: string } | undefined {
  const content = msg.content
  if (content?.type.case !== "media") return undefined
  const media = content.type.value
  return { file: media?.file, caption: media?.caption ?? "" }
}

/** Poll payload of a poll message, if any. */
export interface PollOptionRow {
  text: string
  id: number
  votes: number
  mine: boolean
  pct?: number
}

export interface PollSnapshot {
  question: string
  options: PollOptionRow[]
  closed: boolean
  anonymous: boolean
  totalVotes: bigint
}

export function pollOf(msg: Message): PollSnapshot | undefined {
  const content = msg.content
  if (content?.type.case !== "poll") return undefined
  return content.type.value?.poll
}

/** One-line preview used in reply quotes and search result rows. */
export function msgExcerpt(msg: Message): string {
  const media = msgMedia(msg)
  if (media?.file) {
    return media.file.kind === MediaKind.PHOTO
      ? i18n.t("helper.photo")
      : media.file.name || i18n.t("conv.file")
  }
  if (media?.caption) return collapse(media.caption)
  const poll = pollOf(msg)
  if (poll) return poll.question ? collapse(poll.question) : i18n.t("helper.poll")
  const content = msg.content
  switch (content?.type.case) {
    case "video":
      return i18n.t("helper.videoMessage")
    case "voice":
      return i18n.t("helper.voiceMessage")
    case "sticker":
      return i18n.t("helper.sticker")
    case "location":
      return `📍 ${i18n.t("helper.location")}`
    case "contact":
      return i18n.t("helper.contact")
    default:
      break
  }
  if (msg.deletedAt !== undefined && msg.deletedAt > 0n) return i18n.t("helper.messageDeleted")
  return collapse(msgText(msg) || "")
}

function collapse(text: string): string {
  const single = text.replace(/\s+/g, " ").trim()
  return single.length > 64 ? `${single.slice(0, 61)}…` : single
}

/** 1.2 MB / 845 KB style sizes for file chips. */
export function fmtBytes(size: bigint): string {
  const n = Number(size)
  if (!Number.isFinite(n) || n <= 0) return ""
  const units = ["B", "KB", "MB", "GB"]
  let i = 0
  let v = n
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 10 || i === 0 ? Math.round(v) : v.toFixed(1)} ${units[i]}`
}

export function isSelf(msg: Message, selfId: string): boolean {
  return msg.senderId === selfId
}

export function displayName(user?: User | null): string {
  if (!user) return i18n.t("helper.unknown")
  return user.displayName || user.username || i18n.t("helper.unknown")
}

export function initials(name: string): string {
  const trimmed = name.trim()
  if (!trimmed) return "?"
  const words = trimmed.split(/\s+/)
  if (words.length === 1) return (words[0]?.slice(0, 2) ?? "?").toUpperCase()
  return ((words[0]?.[0] ?? "") + (words[1]?.[0] ?? "")).toUpperCase()
}

function pad(n: number): string {
  return n.toString().padStart(2, "0")
}

/**
 * Safely coerces a value into a valid Date. Cached chat/message rows written by
 * older builds persisted Date fields as ISO strings, so render-time consumers
 * must not assume a real Date instance or they will throw and blank the UI.
 */
export function coerceDate(value: unknown): Date | undefined {
  if (value instanceof Date) return Number.isNaN(value.getTime()) ? undefined : value
  if (typeof value === "bigint") {
    const d = new Date(Number(value))
    return Number.isNaN(d.getTime()) ? undefined : d
  }
  if (typeof value === "string" || typeof value === "number") {
    const d = new Date(value)
    return Number.isNaN(d.getTime()) ? undefined : d
  }
  return undefined
}

// ---- mute ------------------------------------------------------------------

/**
 * 9999-12-31T23:59:59Z as epoch ms: the widest instant Go's `time.Time` and
 * Postgres `timestamptz` both accept. "Forever" clamps here, because a later
 * date makes `Date#toISOString()` emit Go's *extended-year* format
 * ("+010056-09-25T12:41:47.883Z"), which the server cannot parse — the mute
 * request 400s and the optimistic row silently snaps back to unmuted.
 */
export const MAX_MUTE_MS = 253_402_300_799_000

/**
 * Turns a mute *duration* into the absolute deadline sent to the server,
 * saturating at MAX_MUTE_MS so "forever" stays inside RFC3339's 4-digit year.
 */
export function muteUntilFromDuration(ms: number, now: number = Date.now()): Date {
  return new Date(Math.min(now + ms, MAX_MUTE_MS))
}

/** True when `mutedUntil` is set and still in the future. */
export function isMutedUntil(mutedUntil: unknown, now: number = Date.now()): boolean {
  const d = coerceDate(mutedUntil)
  return d !== undefined && d.getTime() > now
}

/** HH:MM in the device's local timezone. */
export function fmtClock(date: Date): string {
  const d = coerceDate(date)
  if (!d) return ""
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** Compact label for the chat list: time today, "D MMM" otherwise. */
export function fmtChatTime(date?: Date): string {
  const d = coerceDate(date)
  if (!d) return ""
  const now = new Date()
  const sameDay = d.toDateString() === now.toDateString()
  if (sameDay) return fmtClock(d)
  const yesterday = new Date(now)
  yesterday.setDate(now.getDate() - 1)
  if (d.toDateString() === yesterday.toDateString()) return i18n.t("helper.yesterday")
  return d.toLocaleDateString(undefined, { day: "numeric", month: "short" })
}

/** Relative-ish last-seen label; 0 means unknown or privacy-hidden. */
export function fmtLastSeen(lastSeenAt: bigint): string {
  if (lastSeenAt <= 0n) return i18n.t("helper.offline")
  const date = new Date(Number(lastSeenAt))
  const diffMs = Date.now() - Number(lastSeenAt)
  if (diffMs < 60_000) return i18n.t("helper.lastSeenJustNow")
  if (diffMs < 3_600_000) return i18n.t("helper.lastSeenMins", { n: Math.floor(diffMs / 60_000) })
  if (diffMs < 86_400_000) return i18n.t("helper.lastSeenHours", { n: Math.floor(diffMs / 3_600_000) })
  return i18n.t("helper.lastSeenDate", { date: date.toLocaleDateString() })
}

/** Reaction row shape carried on Message.reactions. */
export interface ReactionRow {
  emoji: string
  count: number
  mine: boolean
}

/**
 * Computes the optimistic reaction summary after the current user sets or
 * removes emoji. heldEmoji is the observer's current reaction (if any);
 * targetEmoji undefined removes it. One reaction per user is preserved: an
 * old held emoji is dropped when switching. Pure, so it is unit-testable.
 */
export function recomputeReactions(
  current: ReactionRow[],
  heldEmoji: string | undefined,
  targetEmoji: string | undefined,
): ReactionRow[] {
  const counts = new Map<string, number>()
  for (const r of current) counts.set(r.emoji, r.count)
  const adjust = (emoji: string, delta: number): void => {
    const next = (counts.get(emoji) ?? 0) + delta
    if (next <= 0) counts.delete(emoji)
    else counts.set(emoji, next)
  }
  if (heldEmoji && heldEmoji !== targetEmoji) adjust(heldEmoji, -1)
  if (targetEmoji && targetEmoji !== heldEmoji) adjust(targetEmoji, 1)
  return [...counts.entries()]
    .sort((a, b) => (a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0))
    .map(([emoji, count]) => ({ emoji, count, mine: emoji === targetEmoji }))
}

/** Quick-reaction palette shown over a message. */
export const QUICK_REACTIONS = ["👍", "❤️", "😂", "😮", "😢", "🙏"]

/**
 * Computes the optimistic poll snapshot after the current user sets, moves or
 * withdraws a vote. heldOptionId is the observer's current choice (undefined
 * = none); targetOptionId undefined withdraws the vote. One vote per user is
 * preserved — an old held vote is dropped when switching. Percentages mirror
 * the server's integer rounding (floor). Pure, so it is unit-testable.
 */
export function recomputePoll(
  current: PollSnapshot,
  heldOptionId: number | undefined,
  targetOptionId: number | undefined,
): PollSnapshot {
  const counts = new Map<number, number>()
  for (const o of current.options) counts.set(o.id, o.votes)
  const adjust = (id: number, delta: number): void => {
    const next = (counts.get(id) ?? 0) + delta
    if (next <= 0) counts.delete(id)
    else counts.set(id, next)
  }
  if (heldOptionId !== undefined && heldOptionId !== targetOptionId) adjust(heldOptionId, -1)
  if (targetOptionId !== undefined && targetOptionId !== heldOptionId) adjust(targetOptionId, 1)
  const total = [...counts.values()].reduce((a, b) => a + b, 0)
  return {
    ...current,
    options: current.options.map((o) => {
      const votes = counts.get(o.id) ?? 0
      return {
        text: o.text,
        id: o.id,
        votes,
        mine: targetOptionId !== undefined && o.id === targetOptionId,
        pct: total > 0 ? Math.floor((votes * 100) / total) : undefined,
      }
    }),
    totalVotes: BigInt(total),
  }
}

export function isToday(date: Date): boolean {
  const d = coerceDate(date)
  return !!d && d.toDateString() === new Date().toDateString()
}

/**
 * insertEmojiAtCursor splices an emoji into a draft string at the given
 * selection, returning the replacement and the caret position that follows it.
 * Indexes are clamped to the string bounds so callers can pass raw DOM
 * selectionStart/End values. "length" is measured in UTF-16 code units so the
 * caret stays aligned with what setSelectionRange expects.
 */
export function insertEmojiAtCursor(
  text: string,
  selectionStart: number,
  selectionEnd: number,
  emoji: string,
): { text: string; caret: number } {
  const start = Math.max(0, Math.min(selectionStart, text.length))
  const end = Math.max(start, Math.min(selectionEnd, text.length))
  const next = `${text.slice(0, start)}${emoji}${text.slice(end)}`
  return { text: next, caret: start + emoji.length }
}

/** RFC 4122 v4 UUID with a fallback for non-secure contexts. */
export function uuid(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID()
  }
  return "xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx".replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0
    const v = c === "x" ? r : (r & 0x3) | 0x8
    return v.toString(16)
  })
}

// ---- folders --------------------------------------------------------------

/** Structural shape of a chat needed to evaluate folder membership. */
export interface FolderChat {
  id: string
  isArchived: boolean
  unreadCount: bigint
}

export interface FolderFilterLike {
  include_chat_ids?: string[]
  exclude_chat_ids?: string[]
  unread_only?: boolean
}

/**
 * folderMatches mirrors the server's folder resolution so the tab stays live
 * between refetches: archived chats never appear, an excluded chat is always
 * dropped (even if also included), a non-empty include list restricts the folder
 * to exactly those chats, and unread-only keeps only chats with unread messages.
 */
export function folderMatches(chat: FolderChat, filter: FolderFilterLike | undefined): boolean {
  if (chat.isArchived) return false
  const include = filter?.include_chat_ids ?? []
  const exclude = filter?.exclude_chat_ids ?? []
  if (exclude.includes(chat.id)) return false
  if (include.length > 0 && !include.includes(chat.id)) return false
  if (filter?.unread_only && chat.unreadCount <= 0n) return false
  return true
}

/** Visible chat ids for a folder, in the given (already sorted) chat order. */
export function chatsForFolder(
  chats: readonly FolderChat[],
  filter: FolderFilterLike | undefined,
): string[] {
  const out: string[] = []
  for (const c of chats) {
    if (folderMatches(c, filter)) out.push(c.id)
  }
  return out
}

// ---- quick filters ---------------------------------------------------------

/** Sidebar quick filters. Transient (client-only) and scoped to the open folder. */
export type QuickFilter = "all" | "unread" | "pinned" | "private" | "groups" | "channels"

/**
 * Declaration of every sidebar chip, in render order. Both the chat list (renders
 * them) and the folder manager (toggles which ones show) agree on this set, so a
 * filter can never exist in one place and not the other.
 */
export const QUICK_FILTERS: { key: QuickFilter; labelKey: string }[] = [
  { key: "all", labelKey: "chats.filterAll" },
  { key: "unread", labelKey: "chats.filterUnread" },
  { key: "pinned", labelKey: "chats.filterPinned" },
  { key: "private", labelKey: "chats.filterPrivate" },
  { key: "groups", labelKey: "chats.filterGroups" },
  { key: "channels", labelKey: "chats.filterChannels" },
]

/** Structural shape of a chat needed to evaluate a quick filter. */
export interface QuickFilterChat {
  kind: string
  isPinned: boolean
  unreadCount: bigint
}

/**
 * applyQuickFilter reports whether a chat survives the chip the user picked.
 * "all" accepts everything, so callers can test it first and skip building a
 * new array. Pure and client-only: nothing here is persisted or sent to the
 * server, and the chip is discarded when the sidebar unmounts.
 */
export function applyQuickFilter<T extends QuickFilterChat>(
  chat: T,
  filter: QuickFilter,
): boolean {
  switch (filter) {
    case "unread":
      return chat.unreadCount > 0n
    case "pinned":
      return chat.isPinned
    case "private":
      return chat.kind === "direct"
    case "groups":
      return chat.kind === "group"
    case "channels":
      return chat.kind === "channel"
    case "all":
    default:
      return true
  }
}