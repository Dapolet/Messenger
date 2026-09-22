import { describe, expect, it } from "vitest"
import { fromJson } from "@bufbuild/protobuf"
import { FileSchema, MediaContentSchema, MediaKind } from "@morse/shared"

// The REST layer returns attachment metadata as protojson (enum names,
// uint64-as-string). These cases pin that the client's decode honours the
// server's wire shape — the photo preview path depends on file.kind coming
// through as MediaKind.PHOTO.
describe("file wire-json round trip", () => {
  it("decodes the upload response into a File with photo kind", () => {
    const f = fromJson(FileSchema, {
      id: "4fe4f2b4-4a71-4c4a-9b5e-4e4f5a11a001",
      name: "tiny.png",
      mime: "image/png",
      size: "75",
      width: 1,
      height: 1,
      sha256: "abc",
      kind: "MEDIA_KIND_PHOTO",
    } as never)
    expect(f.kind).toBe(MediaKind.PHOTO)
    expect(f.width).toBe(1)
    expect(f.size).toBe(75n)
  })

  it("decodes file-kind uploads to MediaKind.FILE", () => {
    const f = fromJson(FileSchema, { id: "x", size: "0", kind: "MEDIA_KIND_FILE" } as never)
    expect(f.kind).toBe(MediaKind.FILE)
  })

  it("wraps the file in media content for the optimistic bubble", () => {
    const media = fromJson(MediaContentSchema, {
      file: { id: "x", kind: "MEDIA_KIND_PHOTO", size: "0" },
      caption: "hi",
    } as never)
    expect(media.file?.kind).toBe(MediaKind.PHOTO)
    expect(media.caption).toBe("hi")
  })
})