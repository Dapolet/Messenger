import { describe, expect, it } from "vitest"
import { EntityType } from "@bloom/shared"
import { isSafeLinkHref, parseMarkdown, segmentize } from "../ui/markdown"

function sliceBytes(raw: string, start: number, length: number): string {
  const bytes = new TextEncoder().encode(raw)
  return new TextDecoder().decode(bytes.subarray(start, start + length))
}

describe("parseMarkdown", () => {
  it("returns no entities for plain text", () => {
    expect(parseMarkdown("just a friendly hello")).toEqual([])
  })

  it("parses bold, italic, code and url tokens", () => {
    const raw = "see https://example.com and `x := 1` and **yes** and *no*"
    const out = parseMarkdown(raw)
    const byType: Record<string, string> = {}
    for (const e of out) byType[e.type] = sliceBytes(raw, e.offset, e.length)
    expect(byType[EntityType.URL]).toBe("https://example.com")
    expect(byType[EntityType.PRE]).toBe("x := 1")
    expect(byType[EntityType.BOLD]).toBe("yes")
    expect(byType[EntityType.ITALIC]).toBe("no")
  })

  it("keeps offsets in UTF-8 bytes, not code units", () => {
    const raw = "héllo **wörld**"
    const out = parseMarkdown(raw)
    const bold = out.find((e) => e.type === EntityType.BOLD)!
    // entity covers the inner text, so its offset starts right after "**":
    // h(1) + é(2) + l(1) + l(1) + o(1) + ' '(1) + ** (2) = 9 bytes
    expect(bold.offset).toBe(9)
    expect(sliceBytes(raw, bold.offset, bold.length)).toBe("wörld")
  })

  it("does not tokenise an email address as a mention", () => {
    const out = parseMarkdown("mail me@example.com today")
    expect(out.every((e) => e.type !== EntityType.MENTION)).toBe(true)
  })

  it("resolves mentions through the supplied resolver", () => {
    const raw = "ping @alice"
    const out = parseMarkdown(raw, (u) => (u === "alice" ? "u1" : undefined))
    const mention = out.find((e) => e.type === EntityType.MENTION)!
    expect(sliceBytes(raw, mention.offset, mention.length)).toBe("@alice")
    expect(mention.userId).toBe("u1")
  })
})

describe("segmentize", () => {
  it("splits plain and entity runs around multi-byte text", () => {
    const text = "héllo **wörld**!"
    const entities = parseMarkdown(text)
    const segs = segmentize(text, entities)
    expect(segs.map((s) => s.text).join("")).toBe(text)
    const bold = segs.find((s) => s.kind === "bold")
    expect(bold?.text).toBe("wörld")
  })

  it("returns a single plain segment when entities are empty", () => {
    const segs = segmentize("hi there", [])
    expect(segs).toEqual([{ kind: "plain", text: "hi there" }])
  })
})

describe("isSafeLinkHref", () => {
  it("accepts http and https targets", () => {
    expect(isSafeLinkHref("https://bloom.dev/x")).toBe(true)
    expect(isSafeLinkHref("http://example.com/")).toBe(true)
    // URL parser normalises the scheme case before the comparison.
    expect(isSafeLinkHref("HTTPS://EXAMPLE.com")).toBe(true)
  })

  it("refuses schemes that must never become an href", () => {
    expect(isSafeLinkHref("javascript:alert(1)")).toBe(false)
    expect(isSafeLinkHref("data:text/html,<script>alert(1)</script>")).toBe(false)
    expect(isSafeLinkHref("file:///etc/hosts")).toBe(false)
    expect(isSafeLinkHref("ftp://example.com/f")).toBe(false)
  })

  it("refuses a scheme-less string and garbage", () => {
    expect(isSafeLinkHref("example.com/no-scheme")).toBe(false)
    expect(isSafeLinkHref("not a url")).toBe(false)
    expect(isSafeLinkHref("")).toBe(false)
  })
})