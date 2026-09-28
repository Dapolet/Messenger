import { EntityType } from "@bloom/shared"
import type { TextEntityInput } from "../bloom"

// markdown.ts — the compose-side parser and the render-side segmenter for
// rich-text messages.
//
// The server validates TextEntity offsets/lengths as UTF-8 BYTE ranges against
// the stored text (see internal/messages/service_test.go), so parseMarkdown
// emits byte offsets. segmentize converts those back to code-unit spans so an
// entity at a byte boundary always lands on the same visible characters.

export type TextSegmentKind = "plain" | "bold" | "italic" | "pre" | "url" | "mention"

export interface TextSegment {
  kind: TextSegmentKind
  text: string
  url?: string
  userId?: string
}

interface RawMatch {
  start: number
  len: number
  type: EntityType
  url?: string
  userId?: string
}

const encoder = new TextEncoder()

function byteLen(s: string): number {
  return encoder.encode(s).length
}

/** Converts a UTF-8 byte offset back into a UTF-16 code-unit index. */
function byteToUnits(text: string, byteOffset: number): number {
  if (byteOffset <= 0) return 0
  if (byteOffset >= encoder.encode(text).length) return text.length
  const bytes = encoder.encode(text)
  let out = 0
  const decoder = new TextDecoder()
  return decoder.decode(bytes.subarray(0, byteOffset)).length
}

/**
 * Tokenizes compose text into entities. Order of precedence inside a token:
 * bold, code, URL, mention, italic — so `**x**` never also fires `*x*`, and a
 * URL that contains `*` is kept whole.
 *
 * resolveMention maps a @username to a user id (optional; mention entities are
 * still emitted without one). Usernames must not be glued to a preceding word
 * char so emails like a@b.com are never mis-tokenized.
 */
export function parseMarkdown(raw: string, resolveMention?: (username: string) => string | undefined): TextEntityInput[] {
  const found: RawMatch[] = []
  const re =
    /(\*\*(.+?)\*\*|`([^`\n]+)`|(https?:\/\/[^\s<>]+)|(?<![\w.])@([\w][\w.\-]*)\b|\*(?!\s)([^*\n]+?)(?<!\s)\*)/g
  let m: RegExpExecArray | null
  while ((m = re.exec(raw)) !== null) {
    if (m[2] !== undefined) {
      found.push({ start: m.index + 2, len: m[2].length, type: EntityType.BOLD })
    } else if (m[3] !== undefined) {
      found.push({ start: m.index + 1, len: m[3].length, type: EntityType.PRE })
    } else if (m[4] !== undefined) {
      found.push({ start: m.index, len: m[4].length, type: EntityType.URL, url: m[4] })
    } else if (m[5] !== undefined) {
      const uid = resolveMention?.(m[5])
      found.push({ start: m.index, len: m[5].length + 1, type: EntityType.MENTION, userId: uid })
    } else if (m[6] !== undefined) {
      found.push({ start: m.index + 1, len: m[6].length, type: EntityType.ITALIC })
    }
  }
  if (found.length === 0) return []

  // Keep tokens that do not overlap (earliest wins) so a nested `*` inside a
  // `**bold**` span, or a mention inside a URL, never double-renders.
  found.sort((a, b) => a.start - b.start || b.len - a.len)
  const kept: RawMatch[] = []
  for (const e of found) {
    const prev = kept[kept.length - 1]
    if (prev && e.start < prev.start + prev.len) continue
    kept.push(e)
  }

  return kept.map((e) => ({
    type: e.type,
    offset: byteLen(raw.slice(0, e.start)),
    length: byteLen(raw.slice(e.start, e.start + e.len)),
    ...(e.url !== undefined ? { url: e.url } : {}),
    ...(e.userId !== undefined ? { userId: e.userId } : {}),
  }))
}

/**
 * True when a URL-entity span may become a clickable link href. Only http(s)
 * qualifies. This is the display side of the server's safeURLEntity gate
 * (internal/messages/service.go): entities stored before that rule, or crafted
 * by a compromised server, must still render as inert text rather than an
 * anchor whose href can carry a javascript:/data: payload.
 */
export function isSafeLinkHref(url: string): boolean {
  try {
    const u = new URL(url)
    return u.protocol === "http:" || u.protocol === "https:"
  } catch {
    return false
  }
}

function entityKind(type: EntityType): TextSegmentKind {
  switch (type) {
    case EntityType.BOLD:
      return "bold"
    case EntityType.ITALIC:
      return "italic"
    case EntityType.MENTION:
      return "mention"
    case EntityType.URL:
      return "url"
    case EntityType.PRE:
      return "pre"
    default:
      return "plain"
  }
}

/**
 * Splits a message's text into renderable segments from its (byte-offset)
 * entities. Out-of-range entities are dropped; overlapping ones collapse to
 * the earliest. The concatenation of all segments always equals `text`.
 */
export function segmentize(text: string, entities: TextEntityInput[]): TextSegment[] {
  const segs: TextSegment[] = []
  let cursor = 0
  const sorted = entities
    .filter((e) => e.offset >= 0 && e.length > 0)
    .map((e) => ({
      e,
      start: byteToUnits(text, e.offset),
      end: byteToUnits(text, e.offset + e.length),
    }))
    .filter(({ start, end }) => start >= 0 && end > start && end <= text.length)
    .sort((a, b) => a.start - b.start)

  for (const { e, start, end } of sorted) {
    if (start < cursor) continue
    if (start > cursor) segs.push({ kind: "plain", text: text.slice(cursor, start) })
    segs.push({
      kind: entityKind(e.type),
      text: text.slice(start, end),
      url: e.url,
      userId: e.userId,
    })
    cursor = end
  }
  if (cursor < text.length) segs.push({ kind: "plain", text: text.slice(cursor) })
  return segs
}