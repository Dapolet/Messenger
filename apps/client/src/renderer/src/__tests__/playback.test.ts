import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import * as api from "../api"
import { playback, playbackStore, type PlaybackTrack } from "../stores"

const VOLUME_KEY = "bloom.volume"

/** Minimal localStorage stand-in; the node test env has none. */
function stubStorage(seed: Record<string, string> = {}): Map<string, string> {
  const store = new Map<string, string>(Object.entries(seed))
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
    clear: () => store.clear(),
  })
  return store
}

/**
 * A controllable stand-in for HTMLAudioElement (node has none). The playback
 * store attaches real event listeners to it, so tests drive state through
 * dispatchEvent exactly like a browser would.
 */
let lastAudio: FakeAudio | undefined
class FakeAudio extends EventTarget {
  src = ""
  currentTime = 0
  preload = ""
  volume = 1
  play = vi.fn((): Promise<void> => {
    this.dispatchEvent(new Event("play"))
    return Promise.resolve()
  })
  pause = vi.fn(() => this.dispatchEvent(new Event("pause")))
  load = vi.fn(() => {})
  removeAttribute = vi.fn(() => {})
  constructor() {
    super()
    lastAudio = this
  }
}

let lastVideo: FakeVideo | undefined
class FakeVideo extends EventTarget {
  src = ""
  currentTime = 0
  preload = ""
  volume = 1
  loop = false
  setAttribute = vi.fn(() => {})
  removeAttribute = vi.fn(() => {})
  play = vi.fn((): Promise<void> => {
    this.dispatchEvent(new Event("play"))
    return Promise.resolve()
  })
  pause = vi.fn(() => this.dispatchEvent(new Event("pause")))
  load = vi.fn(() => {})
  constructor() {
    super()
    lastVideo = this
  }
}

function track(key: string, fileId = `file-${key}`): PlaybackTrack {
  return { key, chatId: "chat-1", kind: "voice", title: key, fileId, durationMs: 60_000 }
}

function videoTrack(key: string, fileId = `file-${key}`): PlaybackTrack {
  return { key, chatId: "chat-1", kind: "video", title: key, fileId, durationMs: 15_000 }
}

/** Lets playByFileId's slow fetch resume after we have moved the store on. */
function danglingBlob(): Promise<string> {
  return new Promise(() => {})
}

describe("voice playback store", () => {
  beforeEach(() => {
    stubStorage()
    vi.stubGlobal("Audio", FakeAudio)
    vi.stubGlobal("Video", FakeVideo)
    vi.spyOn(api, "fileBlobUrl").mockResolvedValue("blob:resolved")
    playback.stop()
    playbackStore.set({ ...playbackStore.get(), volume: 1, playlist: [] })
  })

  afterEach(() => vi.unstubAllGlobals())

  it("starts playing the shared element on play and tracks elapsed time", () => {
    playback.play(track("a"), "blob:a")

    expect(playbackStore.get().track?.key).toBe("a")
    expect(playbackStore.get().playing).toBe(true)
    expect(playbackStore.get().elapsedMs).toBe(0)
    expect(lastAudio?.src).toMatch(/^blob:a/)
    expect(lastAudio?.play).toHaveBeenCalledTimes(1)

    lastAudio!.currentTime = 3
    lastAudio!.dispatchEvent(new Event("timeupdate"))
    expect(playbackStore.get().elapsedMs).toBe(3000)
  })

  it("toggles pause and resume through the element events", () => {
    playback.play(track("a"), "blob:a")
    const pausesBefore = lastAudio!.pause.mock.calls.length
    const playsBefore = lastAudio!.play.mock.calls.length

    playback.toggle()
    expect(playbackStore.get().playing).toBe(false)
    expect(lastAudio?.pause.mock.calls.length).toBe(pausesBefore + 1)

    playback.toggle()
    expect(playbackStore.get().playing).toBe(true)
    expect(lastAudio?.play.mock.calls.length).toBe(playsBefore + 1)
  })

  it("stop clears the bar and detaches the element src", () => {
    playback.play(track("a"), "blob:a")
    playback.stop()

    expect(playbackStore.get().track).toBeUndefined()
    expect(playbackStore.get().playing).toBe(false)
    expect(playbackStore.get().elapsedMs).toBe(0)
    expect(lastAudio?.removeAttribute).toHaveBeenCalledWith("src")
  })

  it("clamps, persists, and applies volume to the element", () => {
    const storage = stubStorage()
    playback.play(track("a"), "blob:a")
    playback.setVolume(0.4)
    expect(playbackStore.get().volume).toBe(0.4)
    expect(storage.get(VOLUME_KEY)).toBe("0.4")

    playback.setVolume(1.9)
    expect(playbackStore.get().volume).toBe(1)
    expect(storage.get(VOLUME_KEY)).toBe("1")

    playback.setVolume(-2)
    expect(playbackStore.get().volume).toBe(0)
    expect(storage.get(VOLUME_KEY)).toBe("0")
    expect(lastAudio?.volume).toBe(0)
  })

  it("seeks a running track through the element", () => {
    playback.play(track("a"), "blob:a")
    playback.seek(1500)

    expect(playbackStore.get().elapsedMs).toBe(1500)
    expect(lastAudio?.currentTime).toBe(1.5)
  })

  it("rolls to the next voice message on ended and clears after the last", () => {
    playback.setPlaylist([track("a"), track("b"), track("c")])
    playback.play(track("a"), "blob:a")

    lastAudio!.dispatchEvent(new Event("ended"))
    expect(playbackStore.get().track?.key).toBe("b")
    expect(playbackStore.get().playing).toBe(true)

    lastAudio!.dispatchEvent(new Event("ended"))
    expect(playbackStore.get().track?.key).toBe("c")

    lastAudio!.dispatchEvent(new Event("ended"))
    expect(playbackStore.get().track).toBeUndefined()
    expect(playbackStore.get().playing).toBe(false)
  })

  it("marks a track failed when its file cannot be loaded", () => {
    vi.mocked(api.fileBlobUrl).mockRejectedValueOnce(new Error("offline"))
    const a = track("a")
    playback.play(a, "blob:a")
    lastAudio!.dispatchEvent(new Event("error"))

    expect(playbackStore.get().failed).toBe("a")
    expect(playbackStore.get().playing).toBe(false)
  })

  it("skips within the playlist and wraps at both ends", () => {
    playback.setPlaylist([track("a"), track("b"), track("c")])
    playback.play(track("a"), "blob:a")

    // The choice commits synchronously; the blob URL only gates the sound.
    playback.skip(1)
    expect(playbackStore.get().track?.key).toBe("b")
    playback.skip(1)
    expect(playbackStore.get().track?.key).toBe("c")
    playback.skip(1)
    expect(playbackStore.get().track?.key).toBe("a")
    playback.skip(-1)
    expect(playbackStore.get().track?.key).toBe("c")
  })

  it("does not skip when the playlist has a single track", () => {
    playback.setPlaylist([track("only")])
    playback.play(track("only"), "blob:only")
    playback.skip(1)
    expect(playbackStore.get().track?.key).toBe("only")
  })

  it("keeps a running track that stays in a new playlist", () => {
    playback.setPlaylist([track("a"), track("b")])
    playback.play(track("a"), "blob:a")

    playback.setPlaylist([track("b"), track("a")])
    expect(playbackStore.get().track?.key).toBe("a")
  })

  it("stops a running track that is left out of a new playlist", () => {
    playback.setPlaylist([track("a")])
    playback.play(track("a"), "blob:a")

    playback.setPlaylist([track("other")])
    expect(playbackStore.get().track).toBeUndefined()
    expect(playbackStore.get().playing).toBe(false)
  })

  it("ignores a slow fetch once the user has skipped on", async () => {
    playback.setPlaylist([track("a"), track("b"), track("c")])
    playback.play(track("a"), "blob:a")

    vi.mocked(api.fileBlobUrl).mockImplementationOnce(danglingBlob)
    playback.skip(1) // b commits immediately, its blob URL never resolves
    expect(playbackStore.get().track?.key).toBe("b")

    playback.skip(1) // user moves on before b's download lands
    expect(playbackStore.get().track?.key).toBe("c")

    await new Promise((r) => setImmediate(r))
    expect(playbackStore.get().track?.key).toBe("c")
    expect(playbackStore.get().playing).toBe(true)
  })

  it("does not resurrect a track stopped while its file was downloading", async () => {
    playback.setPlaylist([track("a"), track("b")])
    playback.play(track("a"), "blob:a")

    vi.mocked(api.fileBlobUrl).mockImplementationOnce(danglingBlob)
    playback.skip(1) // b starts downloading
    expect(playbackStore.get().track?.key).toBe("b")

    playback.stop()
    await new Promise((r) => setImmediate(r))
    expect(playbackStore.get().track).toBeUndefined()
    expect(playbackStore.get().playing).toBe(false)
  })

  it("plays a round video on its bubble element and drives the bar controls", () => {
    const el = new FakeVideo()
    const v = videoTrack("v")

    playback.playVideo(v, el as unknown as HTMLVideoElement, "blob:v")
    expect(playbackStore.get().track?.key).toBe("v")
    expect(playbackStore.get().track?.kind).toBe("video")
    expect(playbackStore.get().playing).toBe(true)
    expect(el.src).toBe("blob:v")
    expect(el.play).toHaveBeenCalledTimes(1)

    playback.toggle()
    expect(playbackStore.get().playing).toBe(false)
    expect(el.pause).toHaveBeenCalledTimes(1)
    playback.toggle()
    expect(playbackStore.get().playing).toBe(true)

    playback.setVolume(0.4)
    expect(el.volume).toBe(0.4)

    playback.stop()
    expect(playbackStore.get().track).toBeUndefined()
    expect(playbackStore.get().playing).toBe(false)
    // A video bubble keeps its src so a later tap replays instantly.
    expect(el.removeAttribute).not.toHaveBeenCalled()
  })

  it("ignores playVideo before the bubble's <video> exists", () => {
    // The first tap fetches the blob and only then mounts the element; handing
    // the store a null element must not commit a track no surface can carry.
    playback.playVideo(videoTrack("v"), null as unknown as HTMLVideoElement, "blob:v")
    expect(playbackStore.get().track).toBeUndefined()
    expect(playbackStore.get().playing).toBe(false)
  })

  it("rolls elapsed time of a round video through its element", () => {
    const el = new FakeVideo()
    playback.playVideo(videoTrack("v"), el as unknown as HTMLVideoElement, "blob:v")

    el.currentTime = 4
    el.dispatchEvent(new Event("timeupdate"))
    expect(playbackStore.get().elapsedMs).toBe(4000)
  })

  it("skips from a voice track onto a round video via the shared audio", async () => {
    playback.setPlaylist([track("a"), videoTrack("v")])
    playback.play(track("a"), "blob:a")

    playback.skip(1)
    const s = playbackStore.get()
    expect(s.track?.key).toBe("v")
    expect(s.track?.kind).toBe("video")
    // The blob URL gate resolves on a microtask before the sound is wired.
    await new Promise((r) => setImmediate(r))
    // Without a mounted bubble the clip's sound plays on the shared audio.
    expect(lastAudio?.src).toBe("blob:resolved")
    expect(lastAudio?.play).toHaveBeenCalled()
  })

  it("adopts a bubble that scrolls into view while its video plays on the audio", () => {
    playback.setPlaylist([track("a"), videoTrack("v")])
    playback.play(track("a"), "blob:a")
    playback.skip(1)

    const audio = lastAudio!
    audio.currentTime = 5
    audio.dispatchEvent(new Event("timeupdate"))
    expect(playbackStore.get().elapsedMs).toBe(5000)

    const el = new FakeVideo()
    playback.registerVideo(videoTrack("v"), el as unknown as HTMLVideoElement)
    // The picture takes over where the sound was, transferring progress.
    expect(el.currentTime).toBe(5)
    expect(el.play).toHaveBeenCalled()
    expect(audio.pause).toHaveBeenCalled()
    playback.setVolume(0.3)
    expect(el.volume).toBe(0.3)
    expect(audio.volume).toBe(1)
  })

  it("stops when the surface bubble leaves the list", () => {
    const el = new FakeVideo()
    const v = videoTrack("v")
    playback.playVideo(v, el as unknown as HTMLVideoElement, "blob:v")

    playback.unregisterVideo(v, el as unknown as HTMLVideoElement)
    expect(playbackStore.get().track).toBeUndefined()
    expect(playbackStore.get().playing).toBe(false)
    expect(el.pause).toHaveBeenCalled()
  })

  it("cedes a playing video surface when a voice track starts", () => {
    const el = new FakeVideo()
    playback.playVideo(videoTrack("v"), el as unknown as HTMLVideoElement, "blob:v")

    playback.play(track("a"), "blob:a")
    expect(playbackStore.get().track?.kind).toBe("voice")
    expect(playbackStore.get().track?.key).toBe("a")
    expect(el.pause).toHaveBeenCalled()
  })
})