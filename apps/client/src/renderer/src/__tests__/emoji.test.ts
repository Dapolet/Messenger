import { describe, expect, it } from "vitest"
import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

import { insertEmojiAtCursor } from "../ui/helpers"

/**
 * The picker list is a plain array in Conversation.tsx, read as source rather
 * than imported: it is not exported, and importing Conversation.tsx would pull
 * the whole component tree (and its Electron-only imports) into a unit test for
 * what is really a data-integrity check.
 */
const source = readFileSync(
  fileURLToPath(new URL("../ui/Conversation.tsx", import.meta.url)),
  "utf8",
)
const block = source.split("const PICKER_EMOJI = [")[1]?.split("\n]")[0] ?? ""
const PICKER_EMOJI: string[] = [...block.matchAll(/"([^"]+)"/g)].map((m) => m[1] ?? "")

/** Mirrors maxEmojiLen in apps/server/internal/messages/service.go. */
const SERVER_EMOJI_RUNE_CAP = 16

describe("picker emoji list", () => {
  it("is not empty and is actually a list of emoji", () => {
    expect(PICKER_EMOJI.length).toBeGreaterThan(0)
    // Each entry is a short run of non-ASCII code points rather than an ASCII
    // word: a stray "smile" or "TODO" here would render as literal text in the
    // picker and as a reaction nobody can read back.
    for (const em of PICKER_EMOJI) {
      expect([...em].every((ch) => ch.codePointAt(0)! > 0x7f)).toBe(true)
    }
  })

  // The grid renders with key={em}, so a repeated entry is not a cosmetic
  // duplicate: React reuses the first node's state and the later copy is
  // unreachable, and the same string sent as two reactions collapses into one.
  it("has no duplicates", () => {
    const seen = new Set<string>()
    const dupes = PICKER_EMOJI.filter((em) => (seen.has(em) ? true : (seen.add(em), false)))
    expect(dupes).toEqual([])
  })

  // The server rejects a longer reaction outright, and these strings double as
  // reactions, so an entry over the cap would be a button that fails on use.
  it("keeps every entry inside the server's rune cap", () => {
    for (const em of PICKER_EMOJI) {
      expect([...em].length).toBeLessThanOrEqual(SERVER_EMOJI_RUNE_CAP)
    }
  })

  it("carries no whitespace, which would break the reaction key", () => {
    for (const em of PICKER_EMOJI) {
      expect(/\s/.test(em)).toBe(false)
    }
  })

  it("keeps the everyday reactions reachable at the top of the grid", () => {
    // Only the faces can be asserted here. The grid holds 300-odd entries in a
    // scrolling box, so the highest-volume entries of the *other* themes —
    // 👍, ❤️, 🔥 — cannot all sit above the fold without displacing each other,
    // and a test that demanded it would be asserting a smaller list than the
    // feature actually ships. What matters is that the two visible rows are
    // common faces rather than the long tail of rare ones.
    const top = PICKER_EMOJI.slice(0, 16)
    for (const em of ["😂", "😭", "😍", "🥰", "😎", "😁", "🤣", "😊"]) {
      expect(top).toContain(em)
    }
    // Nothing in the visible rows should be a face that is rarely sent.
    for (const em of top) {
      expect(["💀", "👻", "🤡", "😈", "🤠"]).not.toContain(em)
    }
  })
})

describe("insertEmojiAtCursor", () => {
  it("inserts a multi-rune emoji as one unit", () => {
    // ❤️ is U+2764 U+FE0F: two code points, one glyph. Splitting between them
    // would leave a bare heart-plus on screen and an unrenderable reaction.
    const out = insertEmojiAtCursor("hi bob", 6, 6, "❤️")
    expect(out.text).toBe("hi bob❤️")
    expect(out.caret).toBe(8)
  })
})
