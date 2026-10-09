import { readFileSync } from "node:fs"
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest"
import { downloadAttachment, uploadAttachment, preparePhoto, uploadRoundVideo } from "../ui/media"
import * as api from "../api"

vi.mock("../api", () => ({
  uploadFile: vi.fn(),
  uploadFileResumable: vi.fn(),
  linkThumbnail: vi.fn(),
  fileBlobUrl: vi.fn(),
}))

const smallFile = (bytes: number, name = "a.txt", type = "text/plain"): File =>
  new File([new Uint8Array(bytes)], name, { type })

const FILE = { id: "file-1", kind: 1 } as never

describe("uploadAttachment pipeline (Slice F)", () => {
  beforeEach(() => {
    vi.mocked(api.uploadFile).mockReset()
    vi.mocked(api.uploadFileResumable).mockReset()
    vi.mocked(api.linkThumbnail).mockReset()
    vi.mocked(api.fileBlobUrl).mockReset()
    vi.mocked(api.uploadFile).mockResolvedValue(FILE)
    vi.mocked(api.uploadFileResumable).mockResolvedValue(FILE)
    vi.mocked(api.fileBlobUrl).mockResolvedValue("blob:file-1")
    vi.mocked(api.linkThumbnail).mockImplementation(
      async (photoId: string, thumbId: string) =>
        ({ id: photoId, kind: 1, thumbnail_file_id: thumbId } as never),
    )
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("sends small non-image files through the single-part XHR path", async () => {
    const file = smallFile(128)
    const out = await uploadAttachment(file, vi.fn())

    expect(out).toBe(FILE)
    expect(api.uploadFile).toHaveBeenCalledTimes(1)
    expect(api.uploadFile).toHaveBeenCalledWith(file, "file", expect.any(Function), false, undefined)
    expect(api.uploadFileResumable).not.toHaveBeenCalled()
    expect(api.linkThumbnail).not.toHaveBeenCalled()
  })

  it("uploads a gif's original bytes, uncompressed and unpreviewed", async () => {
    // The GIF picker sends through this function, and this is the only thing
    // standing between a GIF and a JPEG of its first frame: preparePhoto
    // recompresses jpeg/png/webp, and anything outside that set must pass
    // through untouched. A re-encoded "gif" uploads cleanly and then plays as a
    // still image, which is exactly the bug this guards.
    const gif = new File([new Uint8Array([0x47, 0x49, 0x46, 0x38, 0x39, 0x61])], "g.gif", {
      type: "image/gif",
    })
    const prepared = await preparePhoto(gif)
    expect(prepared.processed).toBe(false)
    expect(prepared.thumb).toBeUndefined()
    expect(prepared.full).toBe(gif)

    const out = await uploadAttachment(gif, vi.fn())

    expect(out).toBe(FILE)
    // The very same File object, not a derived one.
    expect(api.uploadFile).toHaveBeenCalledWith(gif, "photo", expect.any(Function), false, undefined)
    // No preview is generated or linked: there is no still frame to link.
    expect(api.uploadFileResumable).not.toHaveBeenCalled()
    expect(api.linkThumbnail).not.toHaveBeenCalled()
  })

  it("routes big files to the resumable chunked uploader", async () => {
    // 2 MiB puts us at/above SMALL_UPLOAD.
    const file = smallFile(2 << 20, "big.bin")
    const out = await uploadAttachment(file, vi.fn())

    expect(out).toBe(FILE)
    expect(api.uploadFileResumable).toHaveBeenCalledTimes(1)
    expect(api.uploadFileResumable).toHaveBeenCalledWith(
      file,
      "file",
      expect.any(Function),
      undefined,
    )
    expect(api.uploadFile).not.toHaveBeenCalled()
  })

  it("uploads undecodable images as raw photos (no preview, no link)", async () => {
    // Node has no createImageBitmap: the decode path throws and falls back to
    // an untouched single-part photo upload.
    const file = smallFile(64, "x.jpeg", "image/jpeg")
    const prepared = await preparePhoto(file)
    expect(prepared.processed).toBe(false)

    const out = await uploadAttachment(file, vi.fn())
    expect(out).toBe(FILE)
    expect(api.uploadFile).toHaveBeenCalledWith(file, "photo", expect.any(Function), false, undefined)
    expect(api.linkThumbnail).not.toHaveBeenCalled()
  })

  it("compresses photos and links the preview before sending", async () => {
    vi.stubGlobal(
      "createImageBitmap",
      vi.fn(async () => ({ width: 640, height: 480, close: () => {} })),
    )
    const fakeCanvas = {
      width: 0,
      height: 0,
      getContext: () => ({ imageSmoothingQuality: "", drawImage: () => {} }),
      toBlob: (cb: (b: Blob) => void) => cb(new Blob([new Uint8Array([1, 2, 3])], { type: "image/jpeg" })),
    }
    vi.stubGlobal("document", { createElement: () => fakeCanvas })
    vi.mocked(api.uploadFile).mockImplementation(
      async (f: File, kind: string) =>
        ({ id: `${kind}-${f.name}`, kind: kind === "thumb" ? 5 : 1 } as never),
    )
    vi.mocked(api.linkThumbnail).mockImplementation(
      async (photoId: string) => ({ id: photoId, kind: 1, thumbnail_file_id: "linked" } as never),
    )

    const file = smallFile(64, "photo.png", "image/png")
    const prepared = await preparePhoto(file)
    expect(prepared.processed).toBe(true)
    expect(prepared.full.type).toBe("image/jpeg")
    expect(prepared.full.name).toBe("photo.jpg")
    expect(prepared.thumb?.name).toBe("photo.thumb.jpg")
    expect(prepared.width).toBe(640)

    const out = await uploadAttachment(file, vi.fn())

    // Full photo, preview and a link round-trip in order.
    expect(api.uploadFile).toHaveBeenCalledTimes(2)
    const fullCall = vi.mocked(api.uploadFile).mock.calls[0]!
    const thumbCall = vi.mocked(api.uploadFile).mock.calls[1]!
    expect(fullCall[1]).toBe("photo")
    expect(thumbCall[0].name).toBe("photo.thumb.jpg")
    expect(thumbCall[1]).toBe("thumb")
    expect(api.linkThumbnail).toHaveBeenCalledWith("photo-photo.jpg", "thumb-photo.thumb.jpg")
    expect((out as { thumbnail_file_id?: string }).thumbnail_file_id).toBe("linked")
  })

  it("downloads the authenticated blob with the original filename", async () => {
    const click = vi.fn()
    const remove = vi.fn()
    const appendChild = vi.fn()
    const anchor = { click, remove, href: "", download: "" }
    vi.stubGlobal("document", {
      createElement: vi.fn(() => anchor),
      body: { appendChild },
    })

    await downloadAttachment({ id: "file-1", name: "quarterly report.pdf" } as never)

    expect(api.fileBlobUrl).toHaveBeenCalledWith("file-1")
    expect(anchor.href).toBe("blob:file-1")
    expect(anchor.download).toBe("quarterly report.pdf")
    expect(appendChild).toHaveBeenCalledWith(anchor)
    expect(click).toHaveBeenCalledTimes(1)
    expect(remove).toHaveBeenCalledTimes(1)
  })

  it("uploads a round video with its poster frame linked", async () => {
    const clip = smallFile(4096, "round-video-1.webm", "video/webm")
    const poster = smallFile(512, "poster.jpg", "image/jpeg")
    vi.mocked(api.uploadFile)
      .mockResolvedValueOnce({ id: "file-1" } as never) // the clip
      .mockResolvedValueOnce({ id: "thumb-1" } as never) // the poster
    vi.mocked(api.linkThumbnail).mockResolvedValue({ id: "file-1", thumbnailFileId: "thumb-1" } as never)

    const out = await uploadRoundVideo(clip, poster, () => {})

    // The clip goes out as kind=video; the poster is a separate thumb linked
    // afterwards, so the server never has to transcode anything.
    expect(api.uploadFile).toHaveBeenCalledWith(clip, "video", expect.any(Function), false, undefined)
    expect(api.uploadFile).toHaveBeenCalledWith(poster, "thumb", undefined, false, undefined)
    expect(api.linkThumbnail).toHaveBeenCalledWith("file-1", "thumb-1")
    expect(out).toEqual({ id: "file-1", thumbnailFileId: "thumb-1" })
  })

  it("still sends the clip when no poster could be captured", async () => {
    const clip = smallFile(4096, "round-video-1.webm", "video/webm")
    vi.mocked(api.uploadFile).mockResolvedValue({ id: "file-1" } as never)

    const out = await uploadRoundVideo(clip, undefined, () => {})

    expect(api.linkThumbnail).not.toHaveBeenCalled()
    expect(out).toEqual({ id: "file-1" })
  })

  it("returns the clip when only the poster link fails", async () => {
    // The clip bytes are already stored by this point, so failing the whole
    // send over a missing preview would throw away a good recording.
    const clip = smallFile(4096, "round-video-1.webm", "video/webm")
    const poster = smallFile(512, "poster.jpg", "image/jpeg")
    vi.mocked(api.uploadFile)
      .mockResolvedValueOnce({ id: "file-1" } as never) // the clip
      .mockResolvedValueOnce({ id: "thumb-1" } as never) // the poster
    vi.mocked(api.linkThumbnail).mockRejectedValue(new Error("nope"))

    const out = await uploadRoundVideo(clip, poster, () => {})

    expect(out).toEqual({ id: "file-1" })
  })

  it("allows blob media in the renderer CSP", () => {
    const html = readFileSync(new URL("../../index.html", import.meta.url), "utf8")

    expect(html).toContain("media-src 'self' blob:;")
  })
})
