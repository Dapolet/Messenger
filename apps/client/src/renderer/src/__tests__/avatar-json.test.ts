import { describe, expect, it } from "vitest"
import { fromJson } from "@bufbuild/protobuf"
import { UserSchema } from "@bloom/shared"

// The contacts/profile surface returns users as protojson; the avatar file id
// is a peer-visible reference the client resolves via fileBlobUrl. These cases
// pin that the wire shape decodes into the .avatarFileId accessor.
describe("user wire-json round trip (avatar)", () => {
  it("decodes a contact with an avatar reference", () => {
    const u = fromJson(UserSchema, {
      id: "a1b2c3d4-0000-4000-8000-000000000001",
      username: "alice",
      displayName: "Alice",
      avatarFileId: "0f8fad5b-d9cb-469f-a165-70867728950e",
    } as never)
    expect(u.avatarFileId).toBe("0f8fad5b-d9cb-469f-a165-70867728950e")
    expect(u.isSelf).toBe(false)
  })

  it("maps the snake_case avatar_file_id JSON key too", () => {
    const u = fromJson(UserSchema, {
      id: "a1b2c3d4-0000-4000-8000-000000000001",
      username: "bob",
      avatar_file_id: "0f8fad5b-d9cb-469f-a165-70867728950e",
    } as never)
    expect(u.avatarFileId).toBe("0f8fad5b-d9cb-469f-a165-70867728950e")
  })

  it("leaves the reference empty for users without an avatar", () => {
    const u = fromJson(UserSchema, {
      id: "a1b2c3d4-0000-4000-8000-000000000001",
      username: "carol",
    } as never)
    expect(u.avatarFileId).toBe("")
  })
})