/**
 * Client-side media pipeline for Slice F: a photo is recompressed locally
 * (bounded dimensions + JPEG), a small preview JPEG is produced and linked to
 * it, and the payload is streamed through the resumable chunked uploader. The
 * server keeps a single-part path for small bodies; anything at or above
 * SMALL_UPLOAD goes through multipart so progress, cancel and resume work.
 */
import * as api from "../api"
import type { File as FileShape } from "@bloom/shared"

const FULL_MAX = 1600
const THUMB_MAX = 320
const SMALL_UPLOAD = 2 << 20

const STATIC_IMAGES = new Set(["image/jpeg", "image/png", "image/webp"])

export interface PreparedPhoto {
  full: File
  thumb?: File
  /** False when the browser could not decode/recompress the image: the
   * original bytes are uploaded as-is and no preview is linked. */
  processed: boolean
  width?: number
  height?: number
}

export type UploadStage = "upload" | "thumbnail"

export interface UploadProgress {
  sent: number
  total: number
  percent: number
  stage: UploadStage
}

/**
 * Decodes the image, re-encodes the full version down to at most FULL_MAX on
 * its longest edge (JPEG q0.85) and produces a THUMB_MAX-adjacent JPEG preview
 * (q0.72). Falls back to the untouched original when decoding fails.
 */
export async function preparePhoto(file: File): Promise<PreparedPhoto> {
  if (!file.type.startsWith("image/")) {
    return { full: file, processed: false }
  }
  if (!STATIC_IMAGES.has(file.type)) {
    // Animated/misc formats: keep the original payload, no preview.
    return { full: file, processed: false }
  }
  let bitmap: ImageBitmap
  try {
    bitmap = await createImageBitmap(file)
  } catch {
    return { full: file, processed: false }
  }
  try {
    const { width, height } = bitmap
    const full = await render(bitmap, FULL_MAX, "image/jpeg", 0.85)
    const thumb = await render(bitmap, THUMB_MAX, "image/jpeg", 0.72)
    bitmap.close()
    return {
      full:
        full.size > 0
          ? new File([full], jpegName(file.name), { type: "image/jpeg" })
          : file,
      thumb: thumb.size > 0 ? new File([thumb], thumbName(file.name), { type: "image/jpeg" }) : undefined,
      processed: full.size > 0 && thumb.size > 0,
      width,
      height,
    }
  } catch {
    bitmap.close()
    return { full: file, processed: false }
  }
}

async function render(
  bitmap: ImageBitmap,
  maxEdge: number,
  type: string,
  quality: number,
): Promise<Blob> {
  const scale = Math.min(1, maxEdge / Math.max(bitmap.width, bitmap.height))
  const w = Math.max(1, Math.round(bitmap.width * scale))
  const h = Math.max(1, Math.round(bitmap.height * scale))
  const canvas = document.createElement("canvas")
  canvas.width = w
  canvas.height = h
  const g = canvas.getContext("2d")
  if (!g) return new Blob()
  g.imageSmoothingQuality = "high"
  g.drawImage(bitmap, 0, 0, w, h)
  return encode(canvas, type, quality)
}

async function encode(
  canvas: HTMLCanvasElement,
  type: string,
  quality: number,
): Promise<Blob> {
  return new Promise((resolve, reject) => {
    canvas.toBlob((b) => (b ? resolve(b) : reject(new Error("encode failed"))), type, quality)
  })
}

function jpegName(name: string): string {
  const base = name.replace(/\.[^./\\]+$/, "") || "photo"
  return `${base}.jpg`
}

function thumbName(name: string): string {
  return jpegName(name).replace(/\.jpg$/, ".thumb.jpg")
}

/**
 * Uploads a full attachment for sending: images go through the compress +
 * preview + link pipeline, other files stream as-is. Returns the authoritative
 * wire file (carrying thumbnail_file_id for linked photos). Signal aborts a
 * chunked upload server-side; a single-part transfer is cancelled in-flight.
 */
export async function uploadAttachment(
  file: File,
  onProgress: (p: UploadProgress) => void,
  signal?: AbortSignal,
): Promise<FileShape> {
  const push = (sent: number, total: number, stage: UploadStage) =>
    onProgress({ sent, total, percent: total ? Math.round((sent / total) * 100) : 0, stage })

  if (!file.type.startsWith("image/")) {
    return uploadAny(file, "file", push, signal, "upload")
  }

  const prepared = await preparePhoto(file)
  const kind = prepared.processed || prepared.full.type.startsWith("image/") ? "photo" : "file"
  const full = prepared.processed ? prepared.full : file
  const photo = await uploadAny(full, kind, push, signal, "upload")

  if (prepared.thumb && kind === "photo") {
    push(0, 1, "thumbnail")
    const thumb = await api.uploadFile(prepared.thumb, "thumb", undefined, false, signal)
    push(1, 1, "thumbnail")
    try {
      return await api.linkThumbnail(photo.id, thumb.id)
    } catch {
      // A missing preview must never block the photo itself.
      return photo
    }
  }
  return photo
}

/**
 * Uploads a recorded voice clip (WebM/Opus) under the audio kind. The server
 * widens to MEDIA_KIND_AUDIO from the MIME signal; a plain progress push keeps
 * the composer's existing overlay honest.
 */
export async function uploadVoice(
  file: File,
  onProgress: (p: UploadProgress) => void,
  signal?: AbortSignal,
): Promise<FileShape> {
  const push = (sent: number, total: number, stage: UploadStage) =>
    onProgress({ sent, total, percent: total ? Math.round((sent / total) * 100) : 0, stage })
  return uploadAny(file, "audio", push, signal, "upload")
}

/**
 * Uploads a sticker artwork through the photo pipeline (recompress + preview
 * link) so the server stores it as a photo kind image the bubble can render
 * full-size via fileBlobUrl.
 */
export async function uploadStickerImage(
  file: File,
  onProgress: (p: UploadProgress) => void,
  signal?: AbortSignal,
): Promise<FileShape> {
  const push = (sent: number, total: number, stage: UploadStage) =>
    onProgress({ sent, total, percent: total ? Math.round((sent / total) * 100) : 0, stage })
  const prepared = await preparePhoto(file)
  const full = prepared.processed ? prepared.full : file
  const photo = await uploadAny(full, "photo", push, signal, "upload")
  if (prepared.thumb && prepared.processed) {
    push(0, 1, "thumbnail")
    const thumb = await api.uploadFile(prepared.thumb, "thumb", undefined, false, signal)
    push(1, 1, "thumbnail")
    try {
      return await api.linkThumbnail(photo.id, thumb.id)
    } catch {
      // A missing preview must never block the photo itself.
      return photo
    }
  }
  return photo
}

export async function downloadAttachment(file: FileShape): Promise<void> {
  const url = await api.fileBlobUrl(file.id)
  const anchor = document.createElement("a")
  anchor.href = url
  anchor.download = file.name || "download"
  anchor.hidden = true
  document.body.appendChild(anchor)
  try {
    anchor.click()
  } finally {
    anchor.remove()
  }
}

/** Poster frames are 256px on the long edge: they render inside a small circle. */
const POSTER_MAX = 256

/**
 * Uploads a round-video clip as kind=video and links a client-side poster frame
 * to it, so a collapsed bubble has something to show before the clip's bytes
 * are fetched.
 *
 * The poster is captured from the same <video> element the user just recorded,
 * which is why it needs no server-side transcoding: one seek plus one
 * canvas.drawImage. A frame that cannot be taken is not fatal — the clip is
 * still sent and the bubble falls back to a play glyph — because losing the
 * whole message over a missing preview would be a worse trade than losing the
 * preview.
 */
export async function uploadRoundVideo(
  clip: File,
  poster: File | undefined,
  onProgress: (p: UploadProgress) => void,
  signal?: AbortSignal,
): Promise<FileShape> {
  const push = (sent: number, total: number, stage: UploadStage) =>
    onProgress({ sent, total, percent: total ? Math.round((sent / total) * 100) : 0, stage })
  const file = await uploadAny(clip, "video", push, signal, "upload")
  if (!poster) return file
  push(0, 1, "thumbnail")
  const thumb = await api.uploadFile(poster, "thumb", undefined, false, signal)
  push(1, 1, "thumbnail")
  try {
    return await api.linkThumbnail(file.id, thumb.id)
  } catch {
    // The clip is already stored; a failed preview link must not fail the send.
    return file
  }
}

/**
 * Grabs a poster frame from a recorded clip's object URL.
 *
 * Returns undefined rather than throwing: a browser that refuses to decode the
 * blob, a zero-dimension video, or a tainted canvas all end up here, and in
 * every case the caller should still send the clip.
 */
export async function capturePosterFrame(
  url: string,
  maxEdge: number = POSTER_MAX,
): Promise<File | undefined> {
  const video = document.createElement("video")
  try {
    video.muted = true
    video.playsInline = true
    video.preload = "auto"
    video.src = url
    await waitFor(video, "loadedmetadata")
    // A zero-length seek is not seekable in some engines and lands on frame 0
    // anyway, so only seek when there is somewhere to seek to.
    if (video.duration && Number.isFinite(video.duration) && video.duration > 0) {
      video.currentTime = Math.min(0.1, video.duration / 2)
      await waitFor(video, "seeked")
    }
    const w = video.videoWidth
    const h = video.videoHeight
    if (!w || !h) return undefined
    const scale = Math.min(1, maxEdge / Math.max(w, h))
    const canvas = document.createElement("canvas")
    canvas.width = Math.max(1, Math.round(w * scale))
    canvas.height = Math.max(1, Math.round(h * scale))
    const ctx = canvas.getContext("2d")
    if (!ctx) return undefined
    ctx.drawImage(video, 0, 0, canvas.width, canvas.height)
    const blob = await canvasToBlob(canvas)
    if (!blob) return undefined
    return new File([blob], "poster.jpg", { type: "image/jpeg" })
  } catch {
    return undefined
  } finally {
    video.removeAttribute("src")
    video.load()
  }
}

function waitFor(video: HTMLVideoElement, event: "loadedmetadata" | "seeked"): Promise<void> {
  return new Promise((resolve, reject) => {
    // A recorder can hand back a blob the engine reports as unseekable, in which
    // case neither event ever fires and the promise would hang. A short timeout
    // turns that into the "no poster" path instead of a stuck send.
    const timer = window.setTimeout(() => {
      cleanup()
      reject(new Error(`video ${event} timed out`))
    }, 3000)
    const ok = () => {
      cleanup()
      resolve()
    }
    const cleanup = () => {
      window.clearTimeout(timer)
      video.removeEventListener(event, ok)
      video.removeEventListener("error", fail)
    }
    const fail = () => {
      cleanup()
      reject(new Error("video decode failed"))
    }
    video.addEventListener(event, ok, { once: true })
    video.addEventListener("error", fail, { once: true })
  })
}

function canvasToBlob(canvas: HTMLCanvasElement): Promise<Blob | undefined> {
  return new Promise((resolve) => {
    try {
      canvas.toBlob((b) => resolve(b ?? undefined), "image/jpeg", 0.82)
    } catch {
      resolve(undefined)
    }
  })
}

function uploadAny(
  file: File,
  kind: "photo" | "file" | "audio" | "video",
  push: (sent: number, total: number, stage: UploadStage) => void,
  signal: AbortSignal | undefined,
  stage: UploadStage,
): Promise<FileShape> {
  if (file.size >= SMALL_UPLOAD) {
    return api.uploadFileResumable(file, kind, (p) => push(p.sent, p.total, stage), signal)
  }
  return api.uploadFile(
    file,
    kind,
    (pct) => push(Math.round((file.size * pct) / 100), file.size, stage),
    false,
    signal,
  )
}