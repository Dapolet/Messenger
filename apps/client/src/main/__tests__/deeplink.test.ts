import { describe, expect, it } from "vitest"
import { DEEP_LINK_SCHEMES, parseDeepLink } from "../deeplink"

// Every case is run against each registered scheme, because `morse` is retained
// only for links already shared in other people's chats. Those links are as real
// as the `bloom` ones and must resolve identically, so a divergence is a bug
// rather than a cosmetic difference.
const SCHEMES = [...DEEP_LINK_SCHEMES]

describe("parseDeepLink", () => {
  it.each(SCHEMES)("reads a chat target (%s)", (scheme) => {
    const p = parseDeepLink(`${scheme}://chat/abc123`)
    expect(p.chatId).toBe("abc123")
    expect(p.joinToken).toBeUndefined()
  })

  it.each(SCHEMES)("reads an invite token (%s)", (scheme) => {
    const p = parseDeepLink(`${scheme}://join/tok_9f3a`)
    expect(p.joinToken).toBe("tok_9f3a")
    expect(p.chatId).toBeUndefined()
  })

  it.each(SCHEMES)("is case-insensitive about the verb but not the payload (%s)", (scheme) => {
    // The scheme verb is a fixed word, so its case carries no meaning. The chat
    // id and invite token are opaque and must survive untouched — a chat id is
    // case-sensitive, and lowercasing an invite token would just break it.
    expect(parseDeepLink(`${scheme}://CHAT/AbC`).chatId).toBe("AbC")
    expect(parseDeepLink(`${scheme}://JOIN/TokAbC`).joinToken).toBe("TokAbC")
  })

  it.each(SCHEMES)("always carries the raw url through, recognised or not (%s)", (scheme) => {
    // The main process focuses the window on any payload, so an unrecognised
    // link still has to come back with something to show.
    const url = `${scheme}://nonsense/1`
    expect(parseDeepLink(url).url).toBe(url)
    expect(parseDeepLink(url).chatId).toBeUndefined()
    expect(parseDeepLink(url).joinToken).toBeUndefined()
  })

  it.each(SCHEMES)("requires a payload, so a bare verb opens nothing (%s)", (scheme) => {
    // "bloom://join" on its own is not an invite; treating it as one would
    // redeem the empty token and surface a server error for a link that was
    // never really a link.
    expect(parseDeepLink(`${scheme}://join`).joinToken).toBeUndefined()
    expect(parseDeepLink(`${scheme}://chat`).chatId).toBeUndefined()
  })

  it.each(SCHEMES)("tolerates trailing and doubled slashes (%s)", (scheme) => {
    expect(parseDeepLink(`${scheme}://join/tok/`).joinToken).toBe("tok")
    expect(parseDeepLink(`${scheme}://chat//abc`).chatId).toBe("abc")
  })

  it.each(SCHEMES)("takes the token from a joined path, not the tail of a longer one (%s)", (scheme) => {
    // The token is a single opaque segment. Anything after it belongs to
    // whatever produced the link and must not be folded into the token.
    expect(parseDeepLink(`${scheme}://join/tok/extra/more`).joinToken).toBe("tok")
  })

  it("keeps parsing links shared under the old morse scheme", () => {
    // Regression guard for the rename: these links live in other people's chat
    // history and cannot be rewritten from here, so dropping the scheme would
    // silently break every invite already sent.
    expect(parseDeepLink("morse://join/Qo_qyt_hNGQPsWN81TXPpjPTfSDpWCjpE5zedQs1VTs").joinToken).toBe(
      "Qo_qyt_hNGQPsWN81TXPpjPTfSDpWCjpE5zedQs1VTs",
    )
    expect(parseDeepLink("morse://chat/abc123").chatId).toBe("abc123")
  })

  it("ignores a url that is neither scheme", () => {
    const p = parseDeepLink("https://example.com/chat/abc")
    expect(p.chatId).toBeUndefined()
    expect(p.joinToken).toBeUndefined()
  })

  it("does not treat a scheme prefix as a match when it is not a whole scheme", () => {
    // Guards the prefix strip: "bloomx://" must not be read as "bloom" with an
    // "x" left on the verb.
    const p = parseDeepLink("bloomx://chat/abc")
    expect(p.chatId).toBeUndefined()
  })
})
