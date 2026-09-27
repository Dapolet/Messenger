/**
 * Voice-message waveform: decoding a clip down to a small peak array, and the
 * geometry that ties the rendered bar's length to the clip's duration.
 *
 * Two constraints shape this module. The message list is virtualized, so a
 * bubble mounts and unmounts on every scroll pass; peaks are therefore cached
 * by file id and concurrent callers share one decode. And the bars are a FIXED
 * count rendered with `flex-1`, so a single decode stays valid for every width
 * — a clip still showing its minimum width grows in place once `<audio>`
 * reports the real duration, without re-decoding.
 */

/** Bar count. Fixed: the track is `flex-1` per bar, so width changes are free. */
export const WAVEFORM_BUCKETS = 40

/** Track height in px. Must stay fixed so the virtualizer's row height is stable. */
export const WAVEFORM_TRACK_H = 32

/** Shortest track, for clips at or under MIN_FULL_MS. */
export const MIN_TRACK_W = 64
/** Longest track. Matches the old fixed `w-56` so nothing grows past the old size. */
export const MAX_TRACK_W = 224
/** Below this duration the track is at its minimum. */
const MIN_FULL_MS = 1_000
/** At or above this duration the track is at its maximum. 15 minutes, which is
 *  the client's recording cap (Conversation.tsx) and the server's
 *  `maxVoiceDurationMs` (apps/server/internal/messages/service.go). */
const FULL_MS = 15 * 60 * 1000

/**
 * Decoding skips clips above this size. A 15-minute Opus recording is a couple
 * of MB, so this only excludes long pasted files, where the decode cost is not
 * worth a cosmetic bar.
 */
export const MAX_DECODE_BYTES = 8 << 20

/**
 * Low enough that a 15-minute clip is ~29MB of float32 instead of ~345MB.
 *
 * Verified in Electron/Chromium: `decodeAudioData` does resample to the context
 * rate, so this holds. It does NOT downmix, though — the decoded buffer keeps
 * the source's channel count, so a stereo clip costs twice this. The recorder
 * asks for no channel constraint, so that case is reachable on a stereo input
 * device; MAX_DECODE_BYTES is what keeps it bounded either way.
 */
const DECODE_SAMPLE_RATE = 8_000

/** Cache depth. Enough that scrolling back and forth does not re-decode. */
export const CACHE_LIMIT = 50

/** Thinnest a bar may render before the track stops fitting more of them. */
const BAR_MIN_W = 3
/** Gap between bars, in px. */
const BAR_GAP = 1

/**
 * How many bars a track of this width can show without going sub-pixel. The
 * decode is always WAVEFORM_BUCKETS peaks; a short track just draws a collapsed
 * subset, so the same array serves every width.
 */
export function barCount(trackW: number): number {
  const fits = Math.floor((trackW + BAR_GAP) / (BAR_MIN_W + BAR_GAP))
  return Math.max(1, Math.min(WAVEFORM_BUCKETS, Number.isFinite(trackW) ? fits : 1))
}

/** Reduces a peak array to `count` bars, taking each group's loudest bucket. */
export function collapsePeaks(peaks: number[], count: number): number[] {
  if (count <= 0 || peaks.length === 0) return []
  if (count >= peaks.length) return peaks
  const out = new Array<number>(count).fill(0)
  const per = peaks.length / count
  for (let c = 0; c < count; c++) {
    const start = Math.floor(c * per)
    const end = Math.min(peaks.length, Math.max(start + 1, Math.floor((c + 1) * per)))
    let peak = 0
    for (let i = start; i < end; i++) if (peaks[i]! > peak) peak = peaks[i]!
    out[c] = peak
  }
  return out
}

/**
 * Bar length as a function of duration, on a square-root curve from
 * MIN_TRACK_W at one second to MAX_TRACK_W at fifteen minutes.
 *
 * The curve matters. Voice notes are overwhelmingly 3-60s, so a straight line
 * across the full 15-minute cap crushes the entire realistic range into the
 * bottom fifth of the bar and a 3s note ends up the same size as a 60s one.
 * The root curve spends most of the available length where the clips actually
 * are while still reaching the maximum at the cap, and it stays monotone, so a
 * longer recording never draws a shorter bar.
 *
 * `0` (a pasted file whose duration is only known after metadata loads) and junk
 * values give the minimum.
 */
export function waveformTrackWidth(durationMs: number): number {
  if (!Number.isFinite(durationMs) || durationMs <= MIN_FULL_MS) return MIN_TRACK_W
  if (durationMs >= FULL_MS) return MAX_TRACK_W
  const t =
    (Math.sqrt(durationMs) - Math.sqrt(MIN_FULL_MS)) /
    (Math.sqrt(FULL_MS) - Math.sqrt(MIN_FULL_MS))
  return Math.round(MIN_TRACK_W + t * (MAX_TRACK_W - MIN_TRACK_W))
}

/**
 * Buckets a mono PCM channel into `buckets` normalized peaks. Each bucket takes
 * its absolute maximum, so a short transient still shows up as a tall bar
 * instead of being averaged away.
 */
export function peaksFromPcm(channel: Float32Array, buckets: number): number[] {
  if (buckets <= 0) return []
  if (channel.length === 0) return new Array<number>(buckets).fill(0)
  const out = new Array<number>(buckets).fill(0)
  const per = channel.length / buckets
  for (let b = 0; b < buckets; b++) {
    const start = Math.floor(b * per)
    const end = Math.min(channel.length, Math.max(start + 1, Math.floor((b + 1) * per)))
    let peak = 0
    for (let i = start; i < end; i++) {
      const s = channel[i]!
      const v = s < 0 ? -s : s
      if (v > peak) peak = v
    }
    out[b] = peak
  }
  // Normalize against the loudest bucket, floored so near-silent clips do not
  // get amplified into full-scale noise.
  let loudest = 0
  for (const p of out) if (p > loudest) loudest = p
  if (loudest <= 0.02) return out
  for (let b = 0; b < buckets; b++) out[b] = Math.min(1, out[b]! / loudest)
  return out
}

/**
 * A deterministic stand-in envelope for clips we do not decode (too large, or
 * a codec the platform cannot handle). It is a placeholder, not the audio's
 * real shape, but it keeps the bar from going flat and stays stable across
 * renders and remounts.
 */
export function syntheticPeaks(durationMs: number, buckets: number): number[] {
  if (buckets <= 0) return []
  const out = new Array<number>(buckets).fill(0)
  // A longer clip gets a slower envelope, so the placeholder echoes the
  // duration the way the track width does.
  const ms = Number.isFinite(durationMs) && durationMs > 0 ? durationMs : 0
  const seed = Math.max(1, Math.round(Math.sqrt(ms) * 997))
  for (let b = 0; b < buckets; b++) {
    const a = Math.sin((b + seed) * 0.7) * 0.5
    const c = Math.sin((b + seed) * 1.9) * 0.3
    const d = Math.sin((b + seed) * 4.1) * 0.2
    out[b] = Math.max(0.08, Math.min(1, 0.5 + (a + c + d) * 0.5))
  }
  return out
}

/**
 * Decodes `blob` to normalized peaks. Falls back to the synthetic envelope rather
 * than rejecting when the clip is too large or the platform cannot decode the
 * codec, so the caller never has to handle a missing waveform.
 */
export async function decodeWaveformPeaks(
  blob: Blob,
  buckets: number,
  durationMs: number,
): Promise<number[]> {
  const fallback = (): number[] => syntheticPeaks(durationMs, buckets)
  try {
    // Checked against the Blob's length, not the decoded buffer's: this is the
    // guard that actually bounds memory. Once the body is an ArrayBuffer the
    // bytes are already resident and a length check there is too late to matter.
    if (blob.size === 0 || blob.size > MAX_DECODE_BYTES) return fallback()
    // decodeAudioData resamples to the context's rate, so the low sample rate is
    // what keeps a long clip's PCM buffer small.
    const ctx = new OfflineAudioContext(1, 1, DECODE_SAMPLE_RATE)
    const audio = await ctx.decodeAudioData(await blob.arrayBuffer())
    return peaksFromPcm(audio.getChannelData(0), buckets)
  } catch {
    return fallback()
  }
}

const peaksCache = new Map<string, number[]>()
const inFlight = new Map<string, Promise<number[]>>()

function remember(fileId: string, peaks: number[]): number[] {
  peaksCache.delete(fileId)
  peaksCache.set(fileId, peaks)
  while (peaksCache.size > CACHE_LIMIT) {
    const oldest = peaksCache.keys().next()
    if (oldest.done) break
    peaksCache.delete(oldest.value)
  }
  return peaks
}

/** Cached peaks for a file id, if it has been decoded already. */
export function cachedPeaks(fileId: string): number[] | undefined {
  const hit = peaksCache.get(fileId)
  // Re-insert so a re-readed clip counts as recently used: the cache should
  // evict what nobody is looking at, not what was decoded longest ago.
  if (hit) remember(fileId, hit)
  return hit
}

/**
 * Decodes a file id once and shares the result between every caller, which
 * matters because the virtualizer unmounts bubbles as they scroll away: the
 * decode is left running to completion and lands in the cache, so scrolling
 * back is instant. It is deliberately not aborted on unmount — the bytes are
 * already downloaded by the time this runs, and killing the decode would strand
 * every concurrent caller.
 */
export function waveformPeaks(
  fileId: string,
  blob: Blob,
  durationMs: number,
  buckets: number = WAVEFORM_BUCKETS,
): Promise<number[]> {
  const hit = cachedPeaks(fileId)
  if (hit) return Promise.resolve(hit)
  const shared = inFlight.get(fileId)
  if (shared) return shared
  const task = decodeWaveformPeaks(blob, buckets, durationMs).then((p) => {
    inFlight.delete(fileId)
    return remember(fileId, p)
  })
  inFlight.set(fileId, task)
  return task
}
