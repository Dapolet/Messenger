/**
 * Pure helpers for round-video recording.
 *
 * Everything here is deliberately free of DOM and MediaRecorder so it can be
 * unit tested; the composer owns the recorder lifecycle and calls into these
 * for the decisions that are easy to get subtly wrong (mime negotiation,
 * extension mapping, and the duration cap that has to agree with the server).
 */

/** Server-side cap on a video message, in milliseconds. Mirrors maxVideoDurationMs. */
export const MAX_VIDEO_MS = 60_000

/**
 * A press shorter than this is a tap on the button, not a recording.
 *
 * The mode toggle hangs off the same control as press-and-hold, so the
 * distinction has to be made on the way up. It is comfortably below the
 * getUserMedia round trip, so a genuine hold is never mistaken for a tap, and
 * comfortably above a normal click, so an intentional short press still counts.
 */
export const HOLD_TAP_MS = 180

/**
 * A press shorter than this is treated as a mis-tap, not a recording: the mic
 * permission prompt plus getUserMedia round trip makes it impossible to produce
 * a real clip that fast, so sending it would just upload a broken message.
 */
export const MIN_VIDEO_MS = 300

/**
 * What releasing the composer mic button should do, given how long it was held.
 *
 * - `toggle`: the press was a tap, so switch voice/video and throw away whatever
 *   the recorder managed to capture.
 * - `send`: the press was a real hold, so the recording is worth keeping.
 *
 * This takes the press duration and nothing else, on purpose. The earlier
 * version decided this after awaiting getUserMedia, which meant the answer
 * depended on whether a MediaRecorder happened to exist yet — and since the
 * round trip is longer than HOLD_TAP_MS, a tap could never reach the toggle
 * branch. Deciding from the duration alone keeps the UI toggle independent of
 * device and permission latency, which is exactly what a tap needs to feel
 * instant.
 */
export function resolveRecordGesture(durationMs: number): "toggle" | "send" {
  return durationMs < HOLD_TAP_MS ? "toggle" : "send"
}

/**
 * Candidate containers in preference order. VP9/VP8 in WebM is first because it
 * is what Chromium records natively at a low CPU cost; MP4 is the Safari and
 * iOS fallback, and H264/MP4 is tried second so a Safari host can still land on
 * a hardware encoder.
 */
const VIDEO_CANDIDATES: ReadonlyArray<readonly [string, string]> = [
  ["video/webm;codecs=vp9,opus", "webm"],
  ["video/webm;codecs=vp8,opus", "webm"],
  ["video/webm", "webm"],
  ["video/mp4;codecs=avc1", "mp4"],
  ["video/mp4", "mp4"],
]

/**
 * Picks the first candidate this browser says it can record.
 *
 * `MediaRecorder.isTypeSupported` is the only reliable probe, and it is
 * inconsistent about whether a bare container or a full codec string is
 * accepted, so the bare container is always kept as a last resort: without it a
 * browser that refuses every listed string would leave us with no way to record
 * at all, which is worse than a container the OS will fix up on its own.
 */
export function pickVideoMime(
  isSupported: (type: string) => boolean = defaultIsTypeSupported,
): { mimeType: string; extension: string } {
  for (const [mimeType, extension] of VIDEO_CANDIDATES) {
    if (isSupported(mimeType)) return { mimeType, extension }
  }
  return { mimeType: "", extension: "webm" }
}

function defaultIsTypeSupported(type: string): boolean {
  return typeof MediaRecorder !== "undefined" && MediaRecorder.isTypeSupported(type)
}

/** Container extension for a recorded blob's mime, defaulting to webm. */
export function extensionForMime(mime: string): string {
  const bare = mime.split(";")[0]?.trim().toLowerCase() ?? ""
  if (bare === "video/mp4" || bare === "video/quicktime") return "mp4"
  return "webm"
}

/** The mime we record with, falling back to webm when the blob reports none. */
export function mimeForRecording(blob: Blob, requested: string): string {
  if (blob.type) return blob.type
  return requested || "video/webm"
}

/**
 * True when a clip of `durationMs` is worth sending.
 *
 * The cap is inclusive on purpose: the composer stops the recorder the moment it
 * hits MAX_VIDEO_MS, so a clip that lands on the boundary reports exactly that
 * value and the server accepts it. A clip over the cap means the timer lost the
 * race against a blocked main thread, and the server would reject it anyway, so
 * it is dropped here rather than shown as a failed send.
 */
export function isSendableVideo(durationMs: number, size: number): boolean {
  return size > 0 && durationMs >= MIN_VIDEO_MS && durationMs <= MAX_VIDEO_MS
}

/** A recording filename, e.g. `round-video-1717171717171.mp4`. */
export function videoFileName(extension: string, now: number = Date.now()): string {
  return `round-video-${now}.${extension || "webm"}`
}

/**
 * The aspect ratio a round video is captured at.
 *
 * 9:16 portrait is deliberate: a circular bubble crops its content to a square,
 * so a portrait frame fills the circle while a landscape one loses its edges to
 * the crop. This is a hint only — the browser may hand back whatever the
 * hardware produces.
 */
export const VIDEO_ASPECT = 9 / 16
