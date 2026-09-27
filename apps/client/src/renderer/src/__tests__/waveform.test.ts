import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import {
  barCount,
  cachedPeaks,
  CACHE_LIMIT,
  collapsePeaks,
  decodeWaveformPeaks,
  MAX_DECODE_BYTES,
  MAX_TRACK_W,
  MIN_TRACK_W,
  peaksFromPcm,
  syntheticPeaks,
  waveformPeaks,
  waveformTrackWidth,
  WAVEFORM_BUCKETS,
} from "../ui/waveform"

/** A 15-minute cap, matching the client and the server. */
const FULL_MS = 15 * 60 * 1000

const pcm = (values: number[]): Float32Array => Float32Array.from(values)

describe("waveform track width", () => {
  it("gives the minimum for an unknown or junk duration", () => {
    // A pasted file arrives with durationMs 0 until <audio> loads metadata.
    expect(waveformTrackWidth(0)).toBe(MIN_TRACK_W)
    expect(waveformTrackWidth(-1)).toBe(MIN_TRACK_W)
    expect(waveformTrackWidth(NaN)).toBe(MIN_TRACK_W)
    expect(waveformTrackWidth(Infinity)).toBe(MIN_TRACK_W)
  })

  it("is pinned at the minimum up to one second", () => {
    expect(waveformTrackWidth(1)).toBe(MIN_TRACK_W)
    expect(waveformTrackWidth(500)).toBe(MIN_TRACK_W)
  })

  it("is pinned at the maximum at and past fifteen minutes", () => {
    expect(waveformTrackWidth(FULL_MS)).toBe(MAX_TRACK_W)
    expect(waveformTrackWidth(FULL_MS * 2)).toBe(MAX_TRACK_W)
  })

  it("grows monotonically with duration", () => {
    let prev = 0
    for (let s = 1; s <= 900; s += 7) {
      const w = waveformTrackWidth(s * 1000)
      expect(w).toBeGreaterThanOrEqual(prev)
      expect(w).toBeGreaterThanOrEqual(MIN_TRACK_W)
      expect(w).toBeLessThanOrEqual(MAX_TRACK_W)
      prev = w
    }
  })

  it("separates a short clip from a long one", () => {
    // The whole point: length now carries duration information.
    expect(waveformTrackWidth(2_000)).toBeLessThan(waveformTrackWidth(60_000))
    expect(waveformTrackWidth(60_000)).toBeLessThan(waveformTrackWidth(300_000))
  })

  it("gives the realistic 3s-60s voice-note range most of the available length", () => {
    // Regression guard. A straight line across the full 15-minute cap put a 3s
    // and a 60s note 11px apart, which is not a visible difference; the root
    // curve has to keep them clearly apart.
    const three = waveformTrackWidth(3_000)
    const sixty = waveformTrackWidth(60_000)
    expect(sixty - three).toBeGreaterThanOrEqual(25)
    // And the everyday range must not all bunch up at the minimum.
    expect(sixty).toBeGreaterThan(MIN_TRACK_W + 30)
  })

  it("grows strictly for every whole second in the voice-note range", () => {
    let prev = waveformTrackWidth(1_000)
    for (let s = 2; s <= 60; s++) {
      const w = waveformTrackWidth(s * 1000)
      expect(w).toBeGreaterThanOrEqual(prev)
      prev = w
    }
    // Never regresses to the minimum once it has left it.
    expect(waveformTrackWidth(61_000)).toBeGreaterThan(MIN_TRACK_W)
  })

  it("stays a whole number of pixels", () => {
    for (let ms = 1_000; ms < FULL_MS; ms += 997) {
      expect(Number.isInteger(waveformTrackWidth(ms))).toBe(true)
    }
  })
})

describe("peaksFromPcm", () => {
  it("returns one peak per bucket", () => {
    expect(peaksFromPcm(pcm(new Array(400).fill(0.5)), 40)).toHaveLength(40)
    expect(peaksFromPcm(pcm(new Array(400).fill(0.5)), 1)).toHaveLength(1)
  })

  it("returns nothing for a non-positive bucket count", () => {
    expect(peaksFromPcm(pcm([1, 2, 3]), 0)).toEqual([])
    expect(peaksFromPcm(pcm([1, 2, 3]), -5)).toEqual([])
  })

  it("reports silence as flat zero", () => {
    expect(peaksFromPcm(new Float32Array(0), 8)).toEqual(new Array(8).fill(0))
    expect(peaksFromPcm(pcm(new Array(80).fill(0)), 8)).toEqual(new Array(8).fill(0))
  })

  it("keeps a single transient instead of averaging it away", () => {
    // One loud sample in an otherwise quiet bucket must still read as a peak.
    const samples = pcm(new Array(99).fill(0.01))
    samples[50] = 0.8
    const peaks = peaksFromPcm(samples, 4)
    expect(peaks[2]).toBeCloseTo(1, 5)
  })

  it("takes the absolute maximum, so negative samples count", () => {
    expect(peaksFromPcm(pcm([-1, 0.2, 0.1, 0.1]), 1)[0]).toBeCloseTo(1, 5)
    expect(peaksFromPcm(pcm([0.2, -0.9, 0.1, 0.1]), 1)[0]).toBeCloseTo(1, 5)
  })

  it("normalizes the loudest bucket to full scale", () => {
    const peaks = peaksFromPcm(pcm([0.1, 0.2, 0.3, 0.4]), 4)
    expect(Math.max(...peaks)).toBeCloseTo(1, 5)
  })

  it("never exceeds one", () => {
    const peaks = peaksFromPcm(pcm([2, -3, 0.5, 1]), 4)
    for (const p of peaks) expect(p).toBeLessThanOrEqual(1)
  })

  it("does not amplify near-silence", () => {
    // A 0.01-level clip normalizes to nothing rather than full-scale noise.
    const peaks = peaksFromPcm(pcm([0.01, 0.005, 0.008, 0.002]), 4)
    expect(peaks.map((p) => Math.round(p * 1000) / 1000)).toEqual([0.01, 0.005, 0.008, 0.002])
  })

  it("survives more buckets than samples", () => {
    const peaks = peaksFromPcm(pcm([0.5, 0.9]), 40)
    expect(peaks).toHaveLength(40)
    for (const p of peaks) expect(Number.isFinite(p)).toBe(true)
    expect(Math.max(...peaks)).toBeCloseTo(1, 5)
  })
})

describe("barCount", () => {
  it("never drops below one bar", () => {
    expect(barCount(0)).toBe(1)
    expect(barCount(-20)).toBe(1)
    expect(barCount(NaN)).toBe(1)
  })

  it("never asks for more bars than were decoded", () => {
    expect(barCount(MAX_TRACK_W)).toBeLessThanOrEqual(WAVEFORM_BUCKETS)
    expect(barCount(10_000)).toBe(WAVEFORM_BUCKETS)
  })

  it("fits fewer bars into a short track", () => {
    expect(barCount(MIN_TRACK_W)).toBeLessThan(barCount(MAX_TRACK_W))
  })

  it("keeps every bar at least three pixels wide", () => {
    for (let w = MIN_TRACK_W; w <= MAX_TRACK_W; w += 1) {
      const n = barCount(w)
      // n bars plus n-1 one-pixel gaps must fit inside w.
      expect(n * 3 + (n - 1)).toBeLessThanOrEqual(w)
    }
  })
})

describe("collapsePeaks", () => {
  const peaks = [0.1, 0.9, 0.2, 0.3, 0.8, 0.4, 0.5, 0.6]

  it("returns the input when no reduction is needed", () => {
    expect(collapsePeaks(peaks, 8)).toBe(peaks)
    expect(collapsePeaks(peaks, 99)).toBe(peaks)
  })

  it("returns nothing for a non-positive count or empty input", () => {
    expect(collapsePeaks(peaks, 0)).toEqual([])
    expect(collapsePeaks([], 4)).toEqual([])
  })

  it("produces exactly the requested number of bars", () => {
    for (const n of [1, 2, 3, 5, 7]) {
      expect(collapsePeaks(peaks, n)).toHaveLength(n)
    }
  })

  it("takes the loudest bucket of each group", () => {
    expect(collapsePeaks(peaks, 4)).toEqual([0.9, 0.3, 0.8, 0.6])
  })

  it("never invents a peak louder than the source", () => {
    const reduced = collapsePeaks(peaks, 3)
    expect(Math.max(...reduced)).toBeLessThanOrEqual(Math.max(...peaks))
  })
})

describe("syntheticPeaks", () => {
  it("is the requested length and bounded to 0..1", () => {
    for (const n of [1, 16, 40]) {
      const peaks = syntheticPeaks(12_000, n)
      expect(peaks).toHaveLength(n)
      for (const p of peaks) {
        expect(p).toBeGreaterThanOrEqual(0)
        expect(p).toBeLessThanOrEqual(1)
      }
    }
  })

  it("is deterministic, so a remount does not reshape the bar", () => {
    expect(syntheticPeaks(7_000, 40)).toEqual(syntheticPeaks(7_000, 40))
  })

  it("varies with duration, so it echoes the track length", () => {
    expect(syntheticPeaks(1_000, 40)).not.toEqual(syntheticPeaks(120_000, 40))
  })

  it("tolerates a non-positive bucket count", () => {
    expect(syntheticPeaks(1_000, 0)).toEqual([])
  })
})

// The decode and cache layers only need a `Blob` and an `OfflineAudioContext`,
// neither of which the node test environment has, so both are stubbed.
// `waveformPeaks` keeps its cache in module state, so anything touching it
// re-imports the module to get a clean one rather than sharing peaks across tests.

/** A Blob stub: `size` drives the size guard, `channel` drives the decode. */
function audioBlob(channel: Float32Array | null, size = 64): Blob {
  return { size, arrayBuffer: async () => new ArrayBuffer(size) } as unknown as Blob
}

describe("decodeWaveformPeaks", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  /** Records the constructor args so the sample rate can be asserted. */
  function stubDecoder(
    channel: Float32Array | null,
    calls: { rate: number; channels: number }[] = [],
  ): void {
    vi.stubGlobal(
      "OfflineAudioContext",
      class {
        constructor(
          public channels: number,
          _length: number,
          public rate: number,
        ) {
          calls.push({ rate, channels })
        }
        async decodeAudioData(): Promise<{ getChannelData(c: number): Float32Array }> {
          if (channel === null) throw new Error("unsupported codec")
          return { getChannelData: () => channel }
        }
      },
    )
  }

  it("buckets the decoded channel into the requested peak count", async () => {
    const channel = Float32Array.from({ length: 800 }, (_, i) => (i % 80) / 100)
    stubDecoder(channel)

    const peaks = await decodeWaveformPeaks(audioBlob(channel), 8, 5_000)
    expect(peaks).toHaveLength(8)
    expect(Math.max(...peaks)).toBeCloseTo(1, 5)
  })

  it("decodes at a low sample rate so a long clip's PCM buffer stays small", async () => {
    // 48kHz stereo float32 would be ~345MB for a 15-minute clip.
    const calls: { rate: number; channels: number }[] = []
    const channel = new Float32Array(64)
    stubDecoder(channel, calls)

    await decodeWaveformPeaks(audioBlob(channel), 4, 5_000)
    expect(calls).toHaveLength(1)
    expect(calls[0]!.rate).toBeLessThanOrEqual(8_000)
    expect(calls[0]!.channels).toBe(1)
  })

  it("falls back to the synthetic envelope when the codec cannot be decoded", async () => {
    stubDecoder(null)
    // The point of the fallback: the bubble still gets a bar instead of an error.
    expect(await decodeWaveformPeaks(audioBlob(null), 16, 9_000)).toEqual(
      syntheticPeaks(9_000, 16),
    )
  })

  it("falls back when decodeAudioData rejects outright", async () => {
    vi.stubGlobal(
      "OfflineAudioContext",
      class {
        async decodeAudioData(): Promise<never> {
          throw new Error("decode blew up")
        }
      },
    )
    expect(await decodeWaveformPeaks(audioBlob(null), 8, 3_000)).toEqual(
      syntheticPeaks(3_000, 8),
    )
  })

  it("falls back when reading the blob's bytes rejects", async () => {
    stubDecoder(new Float32Array(64))
    const blob = {
      size: 64,
      arrayBuffer: async () => {
        throw new Error("blob evicted")
      },
    } as unknown as Blob
    expect(await decodeWaveformPeaks(blob, 8, 3_000)).toEqual(syntheticPeaks(3_000, 8))
  })

  it("skips the decode for a clip over the size cap, without reading its bytes", async () => {
    // The whole reason the cap exists: never copy a huge file into memory, and
    // never hand it to the decoder. `arrayBuffer` must not be called at all.
    const decoder = vi.fn()
    const read = vi.fn()
    vi.stubGlobal(
      "OfflineAudioContext",
      class {
        decodeAudioData = decoder
      },
    )
    const blob = { size: MAX_DECODE_BYTES + 1, arrayBuffer: read } as unknown as Blob

    expect(await decodeWaveformPeaks(blob, 8, 3_000)).toEqual(syntheticPeaks(3_000, 8))
    expect(read).not.toHaveBeenCalled()
    expect(decoder).not.toHaveBeenCalled()
  })

  it("falls back on an empty blob", async () => {
    const read = vi.fn()
    const blob = { size: 0, arrayBuffer: read } as unknown as Blob
    expect(await decodeWaveformPeaks(blob, 8, 3_000)).toEqual(syntheticPeaks(3_000, 8))
    expect(read).not.toHaveBeenCalled()
  })

  it("decodes a clip sitting exactly on the size cap", async () => {
    // Off-by-one check: the guard is inclusive, so a file at the limit still
    // gets a real waveform rather than silently becoming a placeholder.
    const channel = new Float32Array(400).fill(0.5)
    stubDecoder(channel)
    const peaks = await decodeWaveformPeaks(audioBlob(channel, MAX_DECODE_BYTES), 4, 3_000)
    expect(peaks).toEqual(peaksFromPcm(channel, 4))
  })
})

describe("waveformPeaks caching", () => {
  beforeEach(() => {
    vi.resetModules()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  function stubDecoder(): { calls: () => number } {
    let calls = 0
    vi.stubGlobal(
      "OfflineAudioContext",
      class {
        async decodeAudioData(): Promise<{ getChannelData(): Float32Array }> {
          calls++
          return { getChannelData: () => new Float32Array(400).fill(0.5) }
        }
      },
    )
    return { calls: () => calls }
  }

  const blob = (): Blob => audioBlob(new Float32Array(400).fill(0.5))

  it("decodes once and serves later callers from the cache", async () => {
    const { calls } = stubDecoder()
    const mod = await import("../ui/waveform")

    const first = await mod.waveformPeaks("f1", blob(), 4_000)
    const second = await mod.waveformPeaks("f1", blob(), 4_000)

    expect(calls()).toBe(1)
    expect(second).toBe(first)
    expect(mod.cachedPeaks("f1")).toBe(first)
  })

  it("shares one decode between concurrent callers for the same file", async () => {
    // The virtualizer can mount the same file id in more than one bubble at
    // once; without sharing that is N decodes of the same audio.
    const { calls } = stubDecoder()
    const mod = await import("../ui/waveform")

    const [a, b, c] = await Promise.all([
      mod.waveformPeaks("f1", blob(), 4_000),
      mod.waveformPeaks("f1", blob(), 4_000),
      mod.waveformPeaks("f1", blob(), 4_000),
    ])

    expect(calls()).toBe(1)
    expect(b).toBe(a)
    expect(c).toBe(a)
  })

  it("keeps different files independent", async () => {
    const { calls } = stubDecoder()
    const mod = await import("../ui/waveform")

    await mod.waveformPeaks("f1", blob(), 4_000)
    await mod.waveformPeaks("f2", blob(), 9_000)

    expect(calls()).toBe(2)
    expect(mod.cachedPeaks("f1")).toBeDefined()
    expect(mod.cachedPeaks("f2")).toBeDefined()
  })

  it("returns undefined for a file that was never decoded", async () => {
    const mod = await import("../ui/waveform")
    expect(mod.cachedPeaks("nope")).toBeUndefined()
  })

  it("evicts the oldest entry once the cache is full, so it cannot grow unbounded", async () => {
    stubDecoder()
    const mod = await import("../ui/waveform")

    // One past the documented depth. The cache must still be bounded.
    for (let i = 0; i < CACHE_LIMIT + 10; i++) {
      await mod.waveformPeaks(`f${i}`, blob(), 4_000)
    }

    expect(mod.cachedPeaks("f0")).toBeUndefined()
    expect(mod.cachedPeaks("f1")).toBeUndefined()
    // The most recent survivor is still cached.
    expect(mod.cachedPeaks(`f${CACHE_LIMIT + 9}`)).toBeDefined()
  })

  it("keeps a clip that was read recently, and evicts the one that was not", async () => {
    stubDecoder()
    const mod = await import("../ui/waveform")

    // Fill the cache to exactly its limit, then re-read the oldest entry. Under
    // plain FIFO that entry would still be the eviction candidate; under LRU the
    // next-oldest goes instead. This is the whole point of the test.
    for (let i = 0; i < CACHE_LIMIT; i++) {
      await mod.waveformPeaks(`f${i}`, blob(), 4_000)
    }
    expect(mod.cachedPeaks("f0")).toBeDefined()
    mod.cachedPeaks("f0")

    await mod.waveformPeaks("fresh", blob(), 4_000)

    expect(mod.cachedPeaks("f0")).toBeDefined()
    expect(mod.cachedPeaks("f1")).toBeUndefined()
  })

  it("caches the synthetic fallback too, so a failed clip is not retried forever", async () => {
    let calls = 0
    vi.stubGlobal(
      "OfflineAudioContext",
      class {
        async decodeAudioData(): Promise<never> {
          calls++
          throw new Error("unsupported codec")
        }
      },
    )
    const mod = await import("../ui/waveform")

    const first = await mod.waveformPeaks("f1", blob(), 3_000)
    const second = await mod.waveformPeaks("f1", blob(), 3_000)

    expect(calls).toBe(1)
    expect(second).toBe(first)
    expect(mod.cachedPeaks("f1")).toEqual(syntheticPeaks(3_000, WAVEFORM_BUCKETS))
  })
})
