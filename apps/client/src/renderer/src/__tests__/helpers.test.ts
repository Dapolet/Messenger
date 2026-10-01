import { describe, expect, it } from "vitest"

import {
  coerceDate,
  displayName,
  fmtBytes,
  fmtChatTime,
  fmtClock,
  fmtLastSeen,
  initials,
  insertEmojiAtCursor,
  isMutedUntil,
  isSelf,
  isToday,
  MAX_MUTE_MS,
  msgExcerpt,
  msgKeyboard,
  msgMedia,
  msgText,
  muteUntilFromDuration,
  pollOf,
  QUICK_REACTIONS,
  recomputePoll,
  recomputeReactions,
  uuid,
} from "../ui/helpers"

const text = (text: string) => ({
  content: { type: { case: "text", value: { text } } },
})

const media = (file: unknown, caption?: string) => ({
  content: { type: { case: "media", value: { file, caption } } },
})

describe("ui or helpers", () => {
  it("msgText extracts the text from a text message and ignores others", () => {
    expect(msgText(text("hi") as any)).toBe("hi")
    expect(msgText({ content: { type: { case: "photo" } } } as any)).toBe("")
    expect(msgText({} as any)).toBe("")
  })

  it("msgText falls back to the caption for media messages", () => {
    expect(msgText(media({ id: "f1" }, "look at this") as any)).toBe("look at this")
    expect(msgText(media({ id: "f1" }) as any)).toBe("")
  })

  it("msgText reads the text half of an inline-keyboard message", () => {
    // The regression this arm exists for: without it a bot's reply summarised as
    // an empty string, so reply quotes, search results and the RichText
    // fallthrough all rendered blank for every message carrying a keyboard.
    const kb = (text?: string, rows: unknown[] = []) => ({
      content: {
        type: {
          case: "inlineKeyboard",
          value: { text: text === undefined ? undefined : { text }, inlineKeyboard: rows },
        },
      },
    })
    expect(msgText(kb("pick one") as any)).toBe("pick one")
    // A keyboard with no text is legal server-side and must not throw.
    expect(msgText(kb() as any)).toBe("")
    expect(msgText(kb(undefined, [{ buttons: [] }]) as any)).toBe("")
  })

  it("msgKeyboard returns the bot's rows untouched and empty for other content", () => {
    // Rows are passed through rather than flattened: the row grouping is the
    // bot's own layout decision and the bubble is the only thing that knows the
    // available width, so flattening here would discard it.
    const rows = [{ buttons: [{ text: "a", callbackData: "x" }] }]
    const msg = {
      content: {
        type: { case: "inlineKeyboard", value: { text: { text: "t" }, inlineKeyboard: rows } },
      },
    }
    expect(msgKeyboard(msg as any)).toBe(rows)
    expect(msgKeyboard(text("hi") as any)).toEqual([])
    expect(msgKeyboard({} as any)).toEqual([])
    // A keyboard whose content decoded without rows must not explode the bubble.
    expect(
      msgKeyboard({ content: { type: { case: "inlineKeyboard", value: {} } } } as any),
    ).toEqual([])
  })

  it("msgMedia extracts the file and caption, undefined otherwise", () => {
    const file = { id: "f1", kind: 1 /* Photo */, name: "a.png" }
    const got = msgMedia(media(file, "cap") as any)
    expect(got?.file?.id).toBe("f1")
    expect(got?.caption).toBe("cap")
    expect(msgMedia(text("hi") as any)).toBeUndefined()
    expect(msgMedia({} as any)).toBeUndefined()
  })

  it("msgExcerpt collapses text, labels photos, and names files", () => {
    expect(msgExcerpt(text("hello world") as any)).toBe("hello world")
    expect(msgExcerpt(text("  a\n\n  b  ") as any)).toBe("a b")
    const long = "x".repeat(120)
    expect(msgExcerpt(text(long) as any)).toBe(`${"x".repeat(61)}…`)
    expect(msgExcerpt(media({ id: "f1", kind: 1 /* Photo */ }) as any)).toBe("Photo")
    expect(msgExcerpt(media({ id: "f1", kind: 0 /* File */, name: "report.pdf" }) as any)).toBe(
      "report.pdf",
    )
    expect(
      msgExcerpt({ content: { type: { case: "text", value: { text: "" } } }, deletedAt: 9n } as any),
    ).toBe("Message deleted")
    expect(msgExcerpt({} as any)).toBe("")
  })

  it("fmtBytes renders compact human sizes", () => {
    expect(fmtBytes(0n)).toBe("")
    expect(fmtBytes(512n)).toBe("512 B")
    expect(fmtBytes(1536n)).toBe("1.5 KB")
    expect(fmtBytes(3_932_160n)).toBe("3.8 MB")
  })

  it("isSelf compares against the current user id", () => {
    expect(isSelf({ senderId: "u1" } as any, "u1")).toBe(true)
    expect(isSelf({ senderId: "u1" } as any, "u2")).toBe(false)
  })

  it("displayName falls back through display name, username, Unknown", () => {
    expect(displayName(null)).toBe("Unknown")
    expect(displayName(undefined)).toBe("Unknown")
    expect(displayName({} as any)).toBe("Unknown")
    expect(displayName({ username: "ada" } as any)).toBe("ada")
    expect(displayName({ displayName: "Ada" } as any)).toBe("Ada")
    expect(displayName({ displayName: "Ada", username: "ada" } as any)).toBe("Ada")
  })

  it("initials handles single word, two words, and empty", () => {
    expect(initials("Ada Lovelace")).toBe("AL")
    expect(initials("  ada  ")).toBe("AD")
    expect(initials("")).toBe("?")
  })

  it("fmtChatTime renders clock today and a day label otherwise", () => {
    const now = new Date()
    expect(fmtChatTime(now)).toMatch(/^\d{2}:\d{2}$/)
    expect(fmtChatTime(undefined)).toBe("")
    const past = new Date("2020-05-04T10:00:00")
    expect(fmtChatTime(past)).toMatch(/May|mai|may/)
  })

  it("date helpers survive stale cache values that are not Date instances", () => {
    // Older builds persisted Date fields as ISO strings; these must not throw.
    const iso = "2020-05-04T10:00:00.000Z"
    expect(fmtChatTime(iso as never)).toBe(fmtChatTime(new Date(iso)))
    expect(fmtClock(iso as never)).toBe(fmtClock(new Date(iso)))
    expect(isToday(iso as never)).toBe(isToday(new Date(iso)))
    expect(fmtChatTime("not-a-date" as never)).toBe("")
    expect(fmtClock("not-a-date" as never)).toBe("")
    expect(isToday("not-a-date" as never)).toBe(false)
  })

  it("coerceDate normalizes Dates, ISO strings and epoch values and rejects junk", () => {
    const d = new Date("2020-05-04T10:00:00.000Z")
    expect(coerceDate(d)).toBe(d)
    expect(coerceDate(d.toISOString())).toEqual(d)
    expect(coerceDate(d.getTime())).toEqual(d)
    expect(coerceDate(BigInt(d.getTime()))).toEqual(d)
    expect(coerceDate(new Date("nope"))).toBeUndefined()
    expect(coerceDate("nope")).toBeUndefined()
    expect(coerceDate(null)).toBeUndefined()
    expect(coerceDate(undefined)).toBeUndefined()
  })

  it("fmtLastSeen hides unknown and renders relative gaps", () => {
    expect(fmtLastSeen(0n)).toBe("offline")
    expect(fmtLastSeen(-5n)).toBe("offline")
    expect(fmtLastSeen(BigInt(Date.now() - 10_000))).toBe("last seen just now")
    expect(fmtLastSeen(BigInt(Date.now() - 5 * 60_000))).toBe("last seen 5m ago")
    expect(fmtLastSeen(BigInt(Date.now() - 5 * 3_600_000))).toBe("last seen 5h ago")
  })

  it("isToday matches the current calendar day", () => {
    expect(isToday(new Date())).toBe(true)
    expect(isToday(new Date("2020-01-01T00:00:00"))).toBe(false)
  })

  it("uuid is a valid UUIDv4 and unique", () => {
    const a = uuid()
    const b = uuid()
    expect(a).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    expect(a).not.toBe(b)
  })
})

describe("insertEmojiAtCursor", () => {
  it("inserts at the caret and returns the trailing caret position", () => {
    const out = insertEmojiAtCursor("hi bob", 3, 3, "😀")
    expect(out.text).toBe("hi 😀bob")
    expect(out.caret).toBe(5)
  })

  it("replaces a selected range", () => {
    const out = insertEmojiAtCursor("hello", 1, 4, "😀")
    expect(out.text).toBe("h😀o")
    expect(out.caret).toBe(3)
  })

  it("appends when the caret sits at the end", () => {
    const out = insertEmojiAtCursor("draft", 5, 5, "❤️")
    expect(out.text).toBe("draft❤️")
  })

  it("treats a multi-unit emoji as UTF-16 length 2 for the caret", () => {
    const out = insertEmojiAtCursor("ab", 1, 1, "🎉")
    expect(out.caret).toBe(3)
    expect(out.text).toBe("a🎉b")
  })

  it("clamps out-of-range selections to the string bounds", () => {
    // -3 → 0, 99 → len: the whole "ab" becomes the selection, so only the
    // emoji remains.
    const out = insertEmojiAtCursor("ab", -3, 99, "👍")
    expect(out.text).toBe("👍")
    expect(out.caret).toBe(2)
  })
})

describe("recomputeReactions", () => {
  it("adds a reaction when I hold none", () => {
    expect(recomputeReactions([{ emoji: "👍", count: 2, mine: false }], undefined, "👍")).toEqual([
      { emoji: "👍", count: 3, mine: true },
    ])
  })

  it("replaces my held reaction when I pick a new emoji", () => {
    const cur = [
      { emoji: "👍", count: 1, mine: true },
      { emoji: "❤️", count: 3, mine: false },
    ]
    expect(recomputeReactions(cur, "👍", "❤️")).toEqual([{ emoji: "❤️", count: 4, mine: true }])
  })

  it("sorts ascending by emoji and drops zero counts", () => {
    const cur = [
      { emoji: "👍", count: 1, mine: true },
      { emoji: "❤️", count: 1, mine: false },
    ]
    expect(recomputeReactions(cur, "👍", undefined)).toEqual([{ emoji: "❤️", count: 1, mine: false }])
  })

  it("removing a non-held emoji is a no-op", () => {
    expect(recomputeReactions([{ emoji: "👍", count: 2, mine: false }], undefined, undefined)).toEqual([
      { emoji: "👍", count: 2, mine: false },
    ])
  })

  it("re-picking my held emoji keeps the count (no double add)", () => {
    const cur = [{ emoji: "👍", count: 1, mine: true }]
    expect(recomputeReactions(cur, "👍", "👍")).toEqual([{ emoji: "👍", count: 1, mine: true }])
  })

  it("QUICK_REACTIONS is a stable non-empty palette", () => {
    expect(QUICK_REACTIONS.length).toBeGreaterThan(3)
    expect(new Set(QUICK_REACTIONS).size).toBe(QUICK_REACTIONS.length)
  })
})

const pollMsg = (poll: unknown) => ({ content: { type: { case: "poll", value: { poll } } } })

const snap = () => ({
  question: "Tea or coffee?",
  options: [
    { text: "Tea", id: 1, votes: 3, mine: false, pct: 75 },
    { text: "Coffee", id: 2, votes: 1, mine: false, pct: 25 },
  ],
  closed: false,
  anonymous: false,
  totalVotes: 4n,
})

describe("pollOf", () => {
  it("returns the poll payload for poll messages and undefined otherwise", () => {
    expect(pollOf(pollMsg({ question: "Q", options: [] }) as any)?.question).toBe("Q")
    expect(pollOf({ content: { type: { case: "text", value: { text: "hi" } } } } as any)).toBeUndefined()
    expect(pollOf({} as any)).toBeUndefined()
  })
})

describe("recomputePoll", () => {
  it("registers a first vote by bumping its count", () => {
    const next = recomputePoll(snap(), undefined, 2)
    expect(next.options.map((o) => o.votes)).toEqual([3, 2])
    expect(next.options[1]?.mine).toBe(true)
    expect(next.options[0]?.mine).toBe(false)
    expect(next.totalVotes).toBe(5n)
  })

  it("moves a held vote to a new option, dropping the old one on the server", () => {
    const cur = snap()
    cur.options[1]!.mine = true
    const next = recomputePoll(cur, 2, 1)
    expect(next.options.map((o) => o.votes)).toEqual([4, 0])
    expect(next.options[0]?.mine).toBe(true)
    expect(next.options[1]?.mine).toBe(false)
    expect(next.totalVotes).toBe(4n)
  })

  it("withdraws the held vote", () => {
    expect(recomputePoll(snap(), 1, undefined).options.map((o) => o.votes)).toEqual([2, 1])
    expect(recomputePoll(snap(), 1, undefined).totalVotes).toBe(3n)
  })

  it("keeps one vote per user when tapping the same option again", () => {
    const next = recomputePoll(snap(), 1, 1)
    expect(next.options[1]?.votes).toBe(1)
    expect(next.totalVotes).toBe(4n)
  })

  it("computes integer floor percentages like the server", () => {
    const cur = {
      question: "Q",
      options: [{ text: "a", id: 1, votes: 1, mine: false }, { text: "b", id: 2, votes: 1, mine: false }],
      closed: false,
      anonymous: true,
      totalVotes: 2n,
    }
    const next = recomputePoll(cur, undefined, 1)
    expect(next.options[0]?.pct).toBe(66)
    expect(next.options[1]?.pct).toBe(33)
    expect(next.anonymous).toBe(true)
  })
})

describe("msgExcerpt for rich kinds", () => {
  it("labels voice, sticker, location, contact, and poll", () => {
    expect(
      msgExcerpt({ content: { type: { case: "voice", value: { durationMs: 5000 } } } } as any),
    ).toBe("Voice message")
    expect(
      msgExcerpt({ content: { type: { case: "sticker", value: { emoji: "❤️" } } } } as any),
    ).toBe("Sticker")
    expect(
      msgExcerpt({ content: { type: { case: "location", value: {} } } } as any),
    ).toBe("📍 Location")
    expect(
      msgExcerpt({ content: { type: { case: "contact", value: { userId: "u1" } } } } as any),
    ).toBe("Contact")
    expect(msgExcerpt(pollMsg({ question: "Tea or coffee?" }) as any)).toBe("Tea or coffee?")
    expect(msgExcerpt(pollMsg({}) as any)).toBe("Poll")
  })
})
/**
 * Regression: "Mute forever" stored `Date.now() + 253_402_300_799_000`, i.e. the
 * year 10056. `toISOString()` renders that as Go's *extended-year* form
 * ("+010056-09-25T…"), which the server's `time.Time` cannot unmarshal, so the
 * mute request 400'd and the optimistic row snapped straight back to unmuted.
 * The clamp is the whole fix, so the exact ISO string is the assertion.
 */
describe("muteUntilFromDuration", () => {
  const NOW = Date.parse("2026-09-26T12:00:00.000Z")

  it("adds short durations to now", () => {
    expect(muteUntilFromDuration(3_600_000, NOW).toISOString()).toBe("2026-09-26T13:00:00.000Z")
    expect(muteUntilFromDuration(8 * 3_600_000, NOW).toISOString()).toBe("2026-09-26T20:00:00.000Z")
    expect(muteUntilFromDuration(24 * 3_600_000, NOW).toISOString()).toBe("2026-09-27T12:00:00.000Z")
    expect(muteUntilFromDuration(7 * 24 * 3_600_000, NOW).toISOString()).toBe("2026-10-03T12:00:00.000Z")
  })

  it("saturates 'forever' at 9999-12-31T23:59:59Z", () => {
    const until = muteUntilFromDuration(Number.MAX_SAFE_INTEGER, NOW)
    expect(until.toISOString()).toBe("9999-12-31T23:59:59.000Z")
  })

  it("never emits an extended-year ISO string", () => {
    for (const ms of [3_600_000, 86_400_000, Number.MAX_SAFE_INTEGER, 1e15, 1e17]) {
      expect(muteUntilFromDuration(ms, NOW).toISOString()).not.toMatch(/^\+/)
    }
  })

  it("clamps rather than overflowing for absurd durations", () => {
    expect(muteUntilFromDuration(Number.MAX_SAFE_INTEGER, NOW).getTime()).toBe(MAX_MUTE_MS)
    expect(muteUntilFromDuration(1e18, NOW).getTime()).toBe(MAX_MUTE_MS)
  })

  it("is monotonic in the duration", () => {
    const short = muteUntilFromDuration(3_600_000, NOW).getTime()
    const long = muteUntilFromDuration(7 * 24 * 3_600_000, NOW).getTime()
    expect(long).toBeGreaterThan(short)
  })
})

describe("isMutedUntil", () => {
  const NOW = Date.parse("2026-09-26T12:00:00.000Z")

  it("is true only for a future deadline", () => {
    expect(isMutedUntil(new Date(NOW + 1000), NOW)).toBe(true)
    expect(isMutedUntil(new Date(NOW - 1000), NOW)).toBe(false)
    expect(isMutedUntil(new Date(NOW), NOW)).toBe(false)
  })

  it("is false when unset or unparseable", () => {
    expect(isMutedUntil(undefined, NOW)).toBe(false)
    expect(isMutedUntil(null, NOW)).toBe(false)
    expect(isMutedUntil("not a date", NOW)).toBe(false)
  })

  it("accepts an ISO string, which is how cached rows are rehydrated", () => {
    expect(isMutedUntil("9999-12-31T23:59:59.000Z", NOW)).toBe(true)
  })
})
