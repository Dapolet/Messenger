import { describe, expect, it } from "vitest"
import {
  extensionForMime,
  HOLD_TAP_MS,
  isSendableVideo,
  MAX_VIDEO_MS,
  MIN_VIDEO_MS,
  pickVideoMime,
  resolveRecordGesture,
  VIDEO_ASPECT,
  videoFileName,
} from "../ui/recording"

describe("pickVideoMime", () => {
  it("prefers webm when the browser supports it", () => {
    const got = pickVideoMime((t) => t.startsWith("video/webm"))
    expect(got.mimeType).toBe("video/webm;codecs=vp9,opus")
    expect(got.extension).toBe("webm")
  })

  it("falls back to bare webm when no codec string is accepted", () => {
    // Engines disagree about whether they accept a full codec list; the bare
    // container is the safety net that keeps recording possible.
    const got = pickVideoMime((t) => t === "video/webm")
    expect(got.mimeType).toBe("video/webm")
    expect(got.extension).toBe("webm")
  })

  it("uses mp4 on a host with no webm support, for Safari and iOS", () => {
    const got = pickVideoMime((t) => t.startsWith("video/mp4"))
    expect(got.mimeType).toBe("video/mp4;codecs=avc1")
    expect(got.extension).toBe("mp4")
  })

  it("still returns a usable type when nothing is supported", () => {
    // Better a container the OS may fix up than no recorder at all.
    const got = pickVideoMime(() => false)
    expect(got.mimeType).toBe("")
    expect(got.extension).toBe("webm")
  })
})

describe("extensionForMime", () => {
  it("maps mp4 and quicktime to mp4", () => {
    expect(extensionForMime("video/mp4")).toBe("mp4")
    expect(extensionForMime("video/quicktime")).toBe("mp4")
  })

  it("ignores codec parameters", () => {
    expect(extensionForMime("video/mp4;codecs=avc1.42E01E")).toBe("mp4")
    expect(extensionForMime("VIDEO/WEBM")).toBe("webm")
  })

  it("defaults to webm for anything unexpected", () => {
    expect(extensionForMime("")).toBe("webm")
    expect(extensionForMime("application/octet-stream")).toBe("webm")
  })
})

describe("isSendableVideo", () => {
  it("accepts a clip inside the inclusive 60s window", () => {
    expect(isSendableVideo(MIN_VIDEO_MS, 1024)).toBe(true)
    expect(isSendableVideo(MAX_VIDEO_MS - 1, 1024)).toBe(true)
  })

  it("accepts exactly the cap, because the client stops its timer there", () => {
    // The composer stops the recorder the instant elapsed hits MAX_VIDEO_MS, so
    // the boundary value has to be sendable or the last frame of every
    // full-length clip would be dropped.
    expect(isSendableVideo(MAX_VIDEO_MS, 1024)).toBe(true)
  })

  it("rejects a clip over the cap rather than showing a failed send", () => {
    expect(isSendableVideo(MAX_VIDEO_MS + 1, 1024)).toBe(false)
  })

  it("rejects empty and sub-threshold clips", () => {
    expect(isSendableVideo(5000, 0)).toBe(false)
    expect(isSendableVideo(MIN_VIDEO_MS - 1, 1024)).toBe(false)
  })
})

describe("constants", () => {
  it("agrees with the server's 60s cap", () => {
    // Mirrors maxVideoDurationMs in internal/messages/service.go. If these ever
    // drift, the client either truncates early or produces rejected sends.
    expect(MAX_VIDEO_MS).toBe(60_000)
  })

  it("keeps the tap threshold below the send threshold", () => {
    // A tap must never also count as a recording worth sending.
    expect(HOLD_TAP_MS).toBeLessThan(MIN_VIDEO_MS)
  })

  it("captures portrait 9:16 so a square crop keeps the subject", () => {
    expect(VIDEO_ASPECT).toBeCloseTo(9 / 16, 5)
  })
})

describe("videoFileName", () => {
  it("names the clip with its container and a timestamp", () => {
    expect(videoFileName("mp4", 1717171717171)).toBe("round-video-1717171717171.mp4")
  })

  it("falls back to webm with no extension", () => {
    expect(videoFileName("", 1)).toBe("round-video-1.webm")
  })
})

describe("resolveRecordGesture", () => {
  it("reads a short press as a tap, not a recording", () => {
    expect(resolveRecordGesture(0)).toBe("toggle")
    expect(resolveRecordGesture(80)).toBe("toggle")
    expect(resolveRecordGesture(HOLD_TAP_MS - 1)).toBe("toggle")
  })

  it("treats the threshold itself as a hold, not a tap", () => {
    // Inclusive on the send side: a press landing exactly on the threshold has
    // already cleared the tap window, so the two gestures never overlap.
    expect(resolveRecordGesture(HOLD_TAP_MS)).toBe("send")
    expect(resolveRecordGesture(HOLD_TAP_MS + 1)).toBe("send")
    expect(resolveRecordGesture(MAX_VIDEO_MS)).toBe("send")
  })

  it("decides from the press alone, with no dependency on the recorder", () => {
    // The regression this guards: the gesture used to be decided after awaiting
    // getUserMedia, so a press shorter than the round trip found no recorder and
    // could never reach the toggle branch. getUserMedia routinely takes longer
    // than the whole tap window once a permission prompt is involved, which made
    // the toggle unreachable in practice. Taking only a duration means the
    // answer is the same whether the recorder exists yet, exists later, or the
    // device has no camera at all.
    const quick = 60
    expect(resolveRecordGesture(quick)).toBe("toggle")
    // Called repeatedly, as a slow device would: the verdict must not drift.
    expect(resolveRecordGesture(quick)).toBe(resolveRecordGesture(quick))
    expect(resolveRecordGesture(quick)).toBe("toggle")
  })
})
