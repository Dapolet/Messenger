import { describe, expect, it } from "vitest"

import {
  displayName,
  fmtChatTime,
  fmtLastSeen,
  initials,
  isSelf,
  isToday,
  msgText,
  uuid,
} from "../ui/helpers"

const text = (text: string) => ({
  content: { type: { case: "text", value: { text } } },
})

describe("ui or helpers", () => {
  it("msgText extracts the text from a text message and ignores others", () => {
    expect(msgText(text("hi") as any)).toBe("hi")
    expect(msgText({ content: { type: { case: "photo" } } } as any)).toBe("")
    expect(msgText({} as any)).toBe("")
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