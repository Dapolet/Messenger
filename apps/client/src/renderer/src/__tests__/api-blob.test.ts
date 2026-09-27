import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

// `api.ts` memoizes the download per file id, so every test re-imports it to get
// a clean cache. Without that, one test's download would satisfy the next.
async function freshApi(): Promise<typeof import("../api")> {
  vi.resetModules()
  return import("../api")
}

function stubDownload(status = 200): { calls: () => number } {
  let calls = 0
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      calls++
      return {
        ok: status >= 200 && status < 300,
        status,
        blob: async () => new Blob([new Uint8Array(8)], { type: "audio/webm" }),
      }
    }),
  )
  vi.stubGlobal("URL", {
    ...URL,
    createObjectURL: () => "blob:stub",
    revokeObjectURL: () => {},
  })
  return { calls: () => calls }
}

describe("fileBlob / fileBlobUrl share one download", () => {
  beforeEach(() => {
    vi.resetModules()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  it("reads the bytes once when a caller wants both the blob and the URL", async () => {
    // The regression this guards: a voice bubble needs an object URL for <audio>
    // and a Blob for the waveform. Asking for each separately used to mean the
    // clip was downloaded twice and held in memory twice.
    const { calls } = stubDownload()
    const api = await freshApi()

    const blob = await api.fileBlob("f1")
    const url = await api.fileBlobUrl("f1")

    expect(calls()).toBe(1)
    expect(blob).toBeInstanceOf(Blob)
    expect(url).toBe("blob:stub")
  })

  it("reads the bytes once for concurrent callers of the same file", async () => {
    // Bubbles mount together as the virtualizer scrolls, so this races in
    // practice. Without memoizing the in-flight request, a burst of bubbles
    // would each start their own download.
    const { calls } = stubDownload()
    const api = await freshApi()

    await Promise.all([
      api.fileBlob("f1"),
      api.fileBlobUrl("f1"),
      api.fileBlob("f1"),
    ])

    expect(calls()).toBe(1)
  })

  it("still serves repeat object-URL lookups from cache", async () => {
    const { calls } = stubDownload()
    const api = await freshApi()

    expect(await api.fileBlobUrl("f1")).toBe("blob:stub")
    expect(await api.fileBlobUrl("f1")).toBe("blob:stub")
    expect(calls()).toBe(1)
  })

  it("keeps different files independent", async () => {
    const { calls } = stubDownload()
    const api = await freshApi()

    await api.fileBlob("f1")
    await api.fileBlob("f2")
    expect(calls()).toBe(2)
  })

  it("revokes the object URL it evicts, so the bytes are actually released", async () => {
    // Dropping the map entry alone would not free anything: an object URL pins
    // its Blob in the URL registry until it is revoked.
    const revoked: string[] = []
    let n = 0
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => ({ ok: true, status: 200, blob: async () => new Blob([new Uint8Array(4)]) })),
    )
    vi.stubGlobal("URL", {
      ...URL,
      createObjectURL: () => `blob:stub-${++n}`,
      revokeObjectURL: (u: string) => revoked.push(u),
    })
    const api = await freshApi()

    // One past the cap. The oldest must be revoked, the newest must survive.
    for (let i = 0; i < 301; i++) {
      await api.fileBlobUrl(`f${i}`)
    }

    expect(revoked).toContain("blob:stub-1")
    expect(revoked).not.toContain("blob:stub-301")
    // And the evicted id re-downloads rather than resolving to a dead URL.
    const before = n
    await api.fileBlobUrl("f0")
    expect(n).toBeGreaterThan(before)
  })

  it("does not cache a failed download, so a retry can still succeed", async () => {
    // The trap: memoizing the promise instead of the resolved blob would strand
    // a transient 500 in the cache for the life of the window, and the bubble's
    // own retry button would be useless.
    let calls = 0
    vi.stubGlobal("URL", { ...URL, createObjectURL: () => "blob:stub" })
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        calls++
        if (calls === 1) return { ok: false, status: 500, blob: async () => new Blob() }
        return { ok: true, status: 200, blob: async () => new Blob([new Uint8Array(4)]) }
      }),
    )
    const api = await freshApi()

    await expect(api.fileBlob("f1")).rejects.toThrow()
    await expect(api.fileBlob("f1")).resolves.toBeInstanceOf(Blob)
    expect(calls).toBe(2)
  })
})
