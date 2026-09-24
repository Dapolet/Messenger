import { File as FileShape, MediaKind, Message } from "@morse/shared"
import type { User } from "@morse/shared"
import i18n from "../i18n"

export function msgText(msg: Message): string {
  const content = msg.content
  if (content?.type.case === "text") return content.type.value?.text ?? ""
  if (content?.type.case === "media") return content.type.value?.caption ?? ""
  return ""
}

/** Media attachment of a message, if any. */
export function msgMedia(msg: Message): { file?: FileShape; caption: string } | undefined {
  const content = msg.content
  if (content?.type.case !== "media") return undefined
  const media = content.type.value
  return { file: media?.file, caption: media?.caption ?? "" }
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

/** HH:MM in the device's local timezone. */
export function fmtClock(date: Date): string {
  return `${pad(date.getHours())}:${pad(date.getMinutes())}`
}

/** Compact label for the chat list: time today, "D MMM" otherwise. */
export function fmtChatTime(date?: Date): string {
  if (!date) return ""
  const now = new Date()
  const sameDay = date.toDateString() === now.toDateString()
  if (sameDay) return fmtClock(date)
  const yesterday = new Date(now)
  yesterday.setDate(now.getDate() - 1)
  if (date.toDateString() === yesterday.toDateString()) return i18n.t("helper.yesterday")
  return date.toLocaleDateString(undefined, { day: "numeric", month: "short" })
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

export function isToday(date: Date): boolean {
  return date.toDateString() === new Date().toDateString()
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