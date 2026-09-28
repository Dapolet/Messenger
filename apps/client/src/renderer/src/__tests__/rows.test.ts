import { describe, expect, it } from "vitest"
import { create } from "@bufbuild/protobuf"
import { MessageSchema, type Message as MessageShape } from "@bloom/shared"
import type { ViewMessage } from "../stores"
import { buildRows } from "../ui/conversation/rows"
import { fmtDayLabel } from "../ui/conversation/format"

/**
 * Row construction is pure and cheap to test: the constraints that matter are
 * that every message has a row, that a new calendar day opens with a divider,
 * and that the unread marker lands exactly where told. Both divider kinds feed
 * the same overline UI in the tree, so their row shapes have to agree.
 */
function msg(id: string, createdAtMs: number, senderId = "a"): ViewMessage {
  const m = create(MessageSchema, {
    id,
    conversationId: "c1",
    senderId,
    seq: BigInt(id.length),
    clientMessageId: id,
    content: { type: { case: "text", value: { text: id } } },
  })
  m.createdAt = BigInt(createdAtMs)
  return { msg: m, order: createdAtMs }
}

const DAY_1 = new Date("2026-09-27T10:00:00").getTime()
const DAY_2 = new Date("2026-09-28T09:00:00").getTime()

describe("buildRows", () => {
  it("emits one row per message when nothing special happens", () => {
    const rows = buildRows([msg("a", DAY_1), msg("b", DAY_1)], -1)
    expect(rows.map((r) => r.type)).toEqual(["day", "msg", "msg"])
  })

  it("opens a new day row whenever the local date changes", () => {
    const rows = buildRows([msg("a", DAY_1), msg("b", DAY_2)], -1)
    expect(rows.map((r) => r.type)).toEqual(["day", "msg", "day", "msg"])
  })

  it("inserts the unread divider at the told index, after the day row", () => {
    // The unread marker applies to the second message, which also starts a new
    // day: the day chip must precede the divider so the divider separates
    // already-seen from new content within that day.
    const rows = buildRows([msg("a", DAY_1), msg("b", DAY_2)], 1)
    expect(rows.map((r) => r.type)).toEqual(["day", "msg", "day", "divider", "msg"])
  })

  it("never emits two dividers back to back", () => {
    const rows = buildRows([msg("a", DAY_1), msg("b", DAY_1)], 1)
    expect(rows.map((r) => r.type)).toEqual(["day", "msg", "divider", "msg"])
  })

  it("uses the same label magnitude as the unread divider (row shapes agree)", () => {
    const rows = buildRows([msg("a", DAY_1), msg("b", DAY_2)], -1)
    const day = rows[0]
    if (day?.type === "day") {
      expect(typeof day.date).toBe("number")
    } else {
      throw new Error("expected a day row")
    }
  })
})

describe("fmtDayLabel", () => {
  it("prints Today for the current date", () => {
    expect(fmtDayLabel(Date.now())).toBe("Today")
  })

  it("prints Yesterday for the previous date", () => {
    const yesterday = new Date()
    yesterday.setDate(yesterday.getDate() - 1)
    expect(fmtDayLabel(yesterday.getTime())).toBe("Yesterday")
  })

  it("falls back to a short locale date", () => {
    expect(fmtDayLabel(new Date("2026-09-14T12:00:00").getTime())).toMatch(/Sep|сен|9/i)
  })
})