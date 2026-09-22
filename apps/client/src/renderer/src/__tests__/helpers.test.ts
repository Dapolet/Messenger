import { describe, expect, it } from "vitest"

import {
  displayName,
  fmtBytes,
  fmtChatTime,
  fmtLastSeen,
  initials,
  isSelf,
  isToday,
  msgExcerpt,
  msgMedia,
  msgText,
  QUICK_REACTIONS,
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