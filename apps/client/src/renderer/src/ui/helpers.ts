import { Message } from "@morse/shared"
import type { User } from "@morse/shared"

export function msgText(msg: Message): string {
  const content = msg.content
  if (content?.type.case === "text") return content.type.value?.text ?? ""
  return ""
}

export function isSelf(msg: Message, selfId: string): boolean {
  return msg.senderId === selfId
}

export function displayName(user?: User | null): string {
  if (!user) return "Unknown"
  return user.displayName || user.username || "Unknown"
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
  if (date.toDateString() === yesterday.toDateString()) return "yesterday"
  return date.toLocaleDateString(undefined, { day: "numeric", month: "short" })
}

/** Relative-ish last-seen label; 0 means unknown or privacy-hidden. */
export function fmtLastSeen(lastSeenAt: bigint): string {
  if (lastSeenAt <= 0n) return "offline"
  const date = new Date(Number(lastSeenAt))
  const diffMs = Date.now() - Number(lastSeenAt)
  if (diffMs < 60_000) return "last seen just now"
  if (diffMs < 3_600_000) return `last seen ${Math.floor(diffMs / 60_000)}m ago`
  if (diffMs < 86_400_000) {
    const diffH = Math.floor(diffMs / 3_600_000)
    return `last seen ${diffH}h ago`
  }
  return `last seen ${date.toLocaleDateString()}`
}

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