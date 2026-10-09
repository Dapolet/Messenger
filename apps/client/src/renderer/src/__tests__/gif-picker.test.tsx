/**
 * @vitest-environment jsdom
 */
import { render, screen, waitFor, cleanup, act, fireEvent } from "@testing-library/react"
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest"
import * as api from "../api"
import "../i18n"
import { GifPanel, resetGifAvailability, useGifAvailability } from "../ui/conversation/GifPicker"

vi.mock("../api", () => ({
  searchGifs: vi.fn(),
  ApiError: class ApiError extends Error {
    constructor(
      public readonly status: number,
      message: string,
    ) {
      super(message)
    }
  },
}))

const gif = (id: string): api.GifResult => ({
  id,
  preview_url: `https://preview.example/${id}.gif`,
  media_url: `https://media.example/${id}.gif`,
  width: 480,
  height: 270,
})

/**
 * jsdom has no IntersectionObserver, and the tile uses one to defer preview
 * fetches. Treating every tile as immediately visible is what most tests want;
 * the ones that care pass a function that decides instead.
 */
function stubObserver(visible: (el: Element) => boolean = () => true) {
  class IO {
    constructor(private cb: IntersectionObserverCallback) {}
    observe(el: Element) {
      this.cb([{ isIntersecting: visible(el), target: el } as IntersectionObserverEntry], this as never)
    }
    unobserve(): void {}
    disconnect(): void {}
    takeRecords(): [] {
      return []
    }
    root = null
    rootMargin = ""
    thresholds: number[] = []
  }
  vi.stubGlobal("IntersectionObserver", IO)
}

/**
 * jsdom implements neither URL.createObjectURL nor its revoke, and the panel is
 * built on object urls. Stubbed with a counter so a test can tell one from the
 * other rather than matching a fixed string.
 */
let urlSeq = 0
function stubObjectUrls() {
  const created: string[] = []
  const revoked: string[] = []
  urlSeq = 0
  vi.stubGlobal("URL", Object.assign(URL, {
    createObjectURL: () => {
      const u = `blob:obj-${++urlSeq}`
      created.push(u)
      return u
    },
    revokeObjectURL: (u: string) => revoked.push(u),
  }))
  return { created, revoked }
}

function stubFetch(impl: (url: string) => Promise<Response>) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string) => impl(String(url))),
  )
}

const ok = () => new Response(new Blob(["x"]), { status: 200 })

/** Types into the panel's search box the way React actually observes a change. */
function type(q: string) {
  fireEvent.change(screen.getByRole("textbox"), { target: { value: q } })
}

beforeEach(() => {
  vi.mocked(api.searchGifs).mockReset()
  resetGifAvailability()
  vi.useRealTimers()
  // Default: every tile counts as visible. Tests that care about deferral
  // override with stubObserver(() => false).
  stubObserver()
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe("GifPanel search", () => {
  it("coalesces a burst of typing into one request for the final term", async () => {
    // Providers bill per request, so keystrokes arriving faster than the
    // debounce must cost one call, not one per character.
    vi.mocked(api.searchGifs).mockResolvedValue([gif("a")])
    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={vi.fn()} />)

    for (const ch of ["c", "ca", "cat"]) type(ch)
    await act(async () => {
      await new Promise((r) => setTimeout(r, 400))
    })

    expect(api.searchGifs).toHaveBeenCalledTimes(1)
    expect(api.searchGifs).toHaveBeenCalledWith("cat")
  })

  it("searches again once typing pauses past the debounce", async () => {
    // The honest other half: a settled term is a search the user asked for, and
    // suppressing it would leave the grid showing results for a prefix.
    vi.mocked(api.searchGifs).mockResolvedValue([gif("a")])
    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={vi.fn()} />)

    for (const ch of ["c", "ca", "cat"]) {
      type(ch)
      await act(async () => {
        await new Promise((r) => setTimeout(r, 350))
      })
    }

    expect(api.searchGifs).toHaveBeenCalledTimes(3)
    expect(vi.mocked(api.searchGifs).mock.calls.map((c) => c[0])).toEqual(["c", "ca", "cat"])
  })

  it("does not search a whitespace-only query", async () => {
    vi.mocked(api.searchGifs).mockResolvedValue([])
    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={vi.fn()} />)

    type("   ")
    await act(async () => {
      await new Promise((r) => setTimeout(r, 400))
    })

    expect(api.searchGifs).not.toHaveBeenCalled()
  })

  it("keeps the newest results when an older request answers later", async () => {
    // Out-of-order replies are ordinary for two queries fired 300ms apart. If
    // the slow first one wins, the grid shows "ca" results under a "cat" query.
    // Exercise the media fallback without a real fetch of preview.example.
    stubFetch(async () => { throw new Error("preview unavailable") })
    const slow = gif("slow")
    const fast = gif("fast")
    vi.mocked(api.searchGifs).mockImplementation((q: string) =>
      q === "ca"
        ? new Promise((r) => setTimeout(() => r([slow]), 700))
        : Promise.resolve([fast]),
    )
    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={vi.fn()} />)

    type("ca")
    await waitFor(() => expect(api.searchGifs).toHaveBeenCalledWith("ca"), { timeout: 2000 })
    type("cat")

    await waitFor(() => expect(screen.getByAltText("")).toHaveProperty("src", expect.stringContaining("fast")), {
      timeout: 3000,
    })
    await act(async () => { await new Promise((r) => setTimeout(r, 750)) })
    expect(screen.getAllByAltText("").some((i) => (i as HTMLImageElement).src.includes("slow"))).toBe(false)
  })

  it("reports an empty result set as such rather than as an error", async () => {
    vi.mocked(api.searchGifs).mockResolvedValue([])
    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={vi.fn()} />)

    type("zzz")

    await waitFor(() => expect(api.searchGifs).toHaveBeenCalledWith("zzz"), { timeout: 2000 })
    await waitFor(() => expect(screen.getByText(/no gifs found/i)).toBeTruthy(), { timeout: 3000 })
  })

  it("hides the tab when the server reports no provider mid-session", async () => {
    // 404 is the server saying it has no provider. Keeping the panel open would
    // show a search box whose every keystroke fails.
    const markUnavailable = vi.fn()
    vi.mocked(api.searchGifs).mockRejectedValue(new api.ApiError(404, "not found"))
    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={markUnavailable} />)

    type("cat")

    await waitFor(() => expect(markUnavailable).toHaveBeenCalled(), { timeout: 3000 })
  })

  it("shows a provider outage as an error instead of hiding the tab", async () => {
    // Only 404 means "unconfigured". A provider that is down is temporary, and
    // hiding the tab for the rest of the session would be wrong.
    const markUnavailable = vi.fn()
    vi.mocked(api.searchGifs).mockRejectedValue(new api.ApiError(502, "bad gateway"))
    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={markUnavailable} />)

    type("cat")

    await waitFor(() => expect(screen.getByText("bad gateway")).toBeTruthy(), { timeout: 3000 })
    expect(markUnavailable).not.toHaveBeenCalled()
  })
})

describe("GifPanel previews", () => {
  it("shows previews from blob urls, never the provider url", async () => {
    // The app's CSP is img-src 'self' blob: data:. A remote src is blocked
    // before it is requested, so the grid would be empty rectangles unless every
    // preview is fetched and handed to <img> as an object url.
    stubObserver()
    stubFetch(async (url) => {
      if (url.includes("preview.example")) return ok()
      return new Response(null, { status: 404 })
    })
    stubObjectUrls()
    vi.mocked(api.searchGifs).mockResolvedValue([gif("a")])

    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={vi.fn()} />)
    type("cat")

    await waitFor(() => expect(api.searchGifs).toHaveBeenCalledWith("cat"), { timeout: 2000 })
    await waitFor(() => {
      const img = screen.getByAltText("") as HTMLImageElement
      expect(img.getAttribute("src")).toBe("blob:obj-1")
      expect(img.getAttribute("src")).not.toContain("preview.example")
    }, { timeout: 3000 })
  })

  it("falls back to the media url when the preview cannot be fetched", async () => {
    stubObserver()
    stubFetch(async (url) => (url.includes("preview.example") ? new Response(null, { status: 500 }) : ok()))
    stubObjectUrls()
    vi.mocked(api.searchGifs).mockResolvedValue([gif("a")])

    render(<GifPanel onSend={vi.fn()} disabled={false} markUnavailable={vi.fn()} />)
    type("cat")

    await waitFor(() => {
      const img = screen.getByAltText("") as HTMLImageElement
      expect(img.getAttribute("src")).toBe("https://media.example/a.gif")
    }, { timeout: 3000 })
  })

  it("sends the whole result on tap, not just the preview", async () => {
    // The parent needs media_url, which the <img> never shows. Passing the
    // preview instead would send a low-resolution still frame.
    stubObserver()
    stubFetch(async () => ok())
    stubObjectUrls()
    const onSend = vi.fn()
    const result = gif("a")
    vi.mocked(api.searchGifs).mockResolvedValue([result])

    render(<GifPanel onSend={onSend} disabled={false} markUnavailable={vi.fn()} />)
    type("cat")
    await waitFor(() => expect(api.searchGifs).toHaveBeenCalled(), { timeout: 2000 })
    const tile = await screen.findByRole("button", { name: /send gif/i })
    await act(async () => {
      tile.click()
    })

    expect(onSend).toHaveBeenCalledWith(result)
    expect(onSend.mock.calls[0]![0].media_url).toBe("https://media.example/a.gif")
  })
})

describe("useGifAvailability", () => {
  function Probe({ enabled }: { enabled: boolean }) {
    const [available, checking, markUnavailable] = useGifAvailability(enabled)
    return (
      <div>
        <span data-testid="state">
          {checking ? "checking" : available ? "available" : "hidden"}
        </span>
        <button onClick={markUnavailable}>hide</button>
      </div>
    )
  }

  it("does not probe until the picker is opened", async () => {
    // A client that never opens the picker should make no provider request at
    // all, and certainly no probe on every mount.
    vi.mocked(api.searchGifs).mockResolvedValue([])
    const { rerender } = render(<Probe enabled={false} />)
    expect(screen.getByTestId("state").textContent).toBe("hidden")
    rerender(<Probe enabled={true} />)
    await waitFor(() => expect(api.searchGifs).toHaveBeenCalledTimes(1), { timeout: 3000 })
  })

  it("shows the tab when a provider answers", async () => {
    vi.mocked(api.searchGifs).mockResolvedValue([])
    render(<Probe enabled={true} />)
    await waitFor(() => expect(screen.getByTestId("state").textContent).toBe("available"), { timeout: 3000 })
  })

  it("hides the tab on 404", async () => {
    vi.mocked(api.searchGifs).mockRejectedValue(new api.ApiError(404, "not found"))
    render(<Probe enabled={true} />)
    await waitFor(() => expect(screen.getByTestId("state").textContent).toBe("hidden"), { timeout: 3000 })
  })

  it("keeps the tab on a non-404 failure", async () => {
    // Assuming "no provider" here would make a blip look like a missing
    // configuration, permanently, with nothing on screen to explain it.
    vi.mocked(api.searchGifs).mockRejectedValue(new api.ApiError(502, "bad gateway"))
    render(<Probe enabled={true} />)
    await waitFor(() => expect(screen.getByTestId("state").textContent).toBe("available"), { timeout: 3000 })
  })

  it("probes once per session, not once per open", async () => {
    vi.mocked(api.searchGifs).mockResolvedValue([])
    const { unmount } = render(<Probe enabled={true} />)
    await waitFor(() => expect(screen.getByTestId("state").textContent).toBe("available"), { timeout: 3000 })
    unmount()
    render(<Probe enabled={true} />)
    await new Promise((r) => setTimeout(r, 50))
    expect(api.searchGifs).toHaveBeenCalledTimes(1)
  })

  it("stays hidden once marked unavailable", async () => {
    vi.mocked(api.searchGifs).mockResolvedValue([])
    render(<Probe enabled={true} />)
    await waitFor(() => expect(screen.getByTestId("state").textContent).toBe("available"), { timeout: 3000 })
    await act(async () => {
      screen.getByRole("button", { name: "hide" }).click()
    })
    expect(screen.getByTestId("state").textContent).toBe("hidden")
  })
})