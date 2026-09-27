import { describe, expect, it } from "vitest"
import { highlight } from "../ui/MessageSearch"

/**
 * The three-part split the search rows render: prefix, the matched term, and
 * the remainder. The point is that concatenating the three always reproduces the
 * excerpt exactly — a panel that dropped a character would silently corrupt
 * every row it draws.
 */
describe("search excerpt highlight", () => {
  it("splits around the matched term", () => {
    expect(highlight("the harbour cam clip", "harbour")).toEqual(["the ", "harbour", " cam clip"])
  })

  it("matches case-insensitively but preserves the excerpt's own casing", () => {
    expect(highlight("The Harbour clip", "harbour")).toEqual(["The ", "Harbour", " clip"])
  })

  it("returns the excerpt untouched when the term is not in it", () => {
    // A video hit is found through its indexed filename, but its one-line
    // excerpt is the generic "Video message" label, so the search term genuinely
    // will not appear in the text the row renders.
    expect(highlight("Video message", "harbour")).toEqual(["Video message", "", ""])
  })

  it("returns the excerpt untouched for an empty query", () => {
    expect(highlight("anything", "")).toEqual(["anything", "", ""])
    expect(highlight("anything", "   ")).toEqual(["anything", "", ""])
  })

  it("finds a term inside a hyphenated filename", () => {
    // Filenames are the reason this search exists, and the name is indexed as
    // separate tokens while the excerpt still shows the joined original.
    expect(highlight("harbour-cam.webm", "cam")).toEqual(["harbour-", "cam", ".webm"])
  })

  it("marks only the first occurrence", () => {
    const [before, mark, after] = highlight("harbour and harbour", "harbour")
    expect(mark).toBe("harbour")
    // A one-line excerpt has at most one match worth pointing at.
    expect(before).toBe("")
    expect(after).toBe(" and harbour")
  })

  it("always reassembles to the original excerpt", () => {
    const cases: [string, string][] = [
      ["the harbour cam clip", "harbour"],
      ["Harbour-Cam.webm", "harbour"],
      ["Video message", "harbour"],
      ["", "x"],
    ]
    for (const [excerpt, query] of cases) {
      const parts = highlight(excerpt, query)
      expect(parts.join("")).toBe(excerpt)
    }
  })
})
