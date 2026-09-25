import { describe, expect, it, vi, beforeEach, afterEach } from "vitest"
import { me, meFull } from "../api"

// GET /v1/me merges the account's privacy jsonb into the same object as the
// wire User (the User proto has no privacy field). A strict protojson decode
// rejects that extra key, which used to throw during session restore and force
// a logout on every app launch. These cases pin that the /v1/me decoders
// tolerate the extra field and still surface privacy through meFull().
describe("GET /v1/me wire-json decode", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify(ME_WITH_PRIVACY), { status: 200 })),
    )
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("me() decodes a /v1/me body that carries privacy", async () => {
    const user = await me()
    expect(user.id).toBe("11111111-1111-4111-8111-111111111111")
    expect(user.displayName).toBe("Ada")
    expect(user.username).toBe("ada")
  })

  it("meFull() decodes the user and surfaces privacy", async () => {
    const full = await meFull()
    expect(full.user.username).toBe("ada")
    expect(full.privacy.last_seen).toBe("contacts")
  })
})

const ME_WITH_PRIVACY = {
  id: "11111111-1111-4111-8111-111111111111",
  username: "ada",
  display_name: "Ada",
  bio: "",
  is_self: true,
  avatar_file_id: "",
  privacy: { last_seen: "contacts" },
}
