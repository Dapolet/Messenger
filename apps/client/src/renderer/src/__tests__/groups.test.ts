import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import * as api from "../api"
import { chatInfo, chatInfoStore, chatsStore } from "../stores"

// The network functions are stubbed; the pure parsers stay real, because
// parsing a server payload defensively is exactly the behaviour under test and a
// stubbed parser would assert nothing.
vi.mock("../api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api")>()),
  getChatInfo: vi.fn(),
  listPermissions: vi.fn(),
  listInviteLinks: vi.fn(),
  listJoinRequests: vi.fn(),
  createInviteLink: vi.fn(),
  revokeInviteLink: vi.fn(),
  decideJoinRequest: vi.fn(),
  updateChatMeta: vi.fn(),
  setMemberRole: vi.fn(),
  setMemberPerms: vi.fn(),
  addMembers: vi.fn(),
  removeMember: vi.fn(),
  transferOwnership: vi.fn(),
  leaveGroup: vi.fn(),
}))

const mocked = vi.mocked(api)

function info(over: Partial<api.ChatInfoDTO> = {}): api.ChatInfoDTO {
  return {
    id: "c1",
    kind: "group",
    title: "Launch",
    description: "",
    ownerId: "u1",
    memberCount: 2,
    slowModeSeconds: 0,
    myRole: "owner",
    myPermissions: ["can_post"],
    members: [],
    membersOffset: 0,
    hasMoreMembers: false,
    discussionsEnabled: true,
    ...over,
  }
}

function member(userId: string, over: Partial<api.MemberDTO> = {}): api.MemberDTO {
  return {
    userId,
    role: "member",
    username: userId,
    displayName: userId,
    joinedAt: "2026-01-01T00:00:00Z",
    permissions: ["can_post"],
    ...over,
  }
}

beforeEach(() => {
  vi.clearAllMocks()
  chatInfoStore.set({
    chatId: undefined,
    info: undefined,
    members: [],
    links: [],
    requests: [],
    permissions: [],
    loading: false,
    saving: false,
    linksLoading: false,
    requestsLoading: false,
    freshToken: undefined,
    error: undefined,
  })
  chatsStore.set({
    items: [],
    loaded: false,
    loading: false,
    search: [],
    searching: false,
    searchQuery: "",
  })
  mocked.listPermissions.mockResolvedValue(["can_post", "can_edit_chat"])
  mocked.listInviteLinks.mockResolvedValue([])
  mocked.listJoinRequests.mockResolvedValue([])
})

afterEach(() => {
  chatInfo.reset()
})

describe("chatInfo.load", () => {
  it("clears the previous chat's state before the fetch lands", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ id: "c1", members: [member("u1")] }))
    await chatInfo.load("c1")
    expect(chatInfoStore.get().chatId).toBe("c1")

    // A second load must not leave the first chat's members on screen.
    let resolveSecond: (v: api.ChatInfoDTO) => void = () => {}
    mocked.getChatInfo.mockImplementationOnce(
      () => new Promise<api.ChatInfoDTO>((res) => (resolveSecond = res)),
    )
    const pending = chatInfo.load("c2")
    expect(chatInfoStore.get().chatId).toBe("c2")
    expect(chatInfoStore.get().members).toEqual([])
    resolveSecond(info({ id: "c2" }))
    await pending
  })

  it("ignores a response that arrives after the user moved to another chat", async () => {
    let resolveFirst: (v: api.ChatInfoDTO) => void = () => {}
    mocked.getChatInfo.mockImplementationOnce(
      () => new Promise<api.ChatInfoDTO>((res) => (resolveFirst = res)),
    )
    const stale = chatInfo.load("c1")

    mocked.getChatInfo.mockResolvedValue(info({ id: "c2", title: "Second" }))
    await chatInfo.load("c2")
    expect(chatInfoStore.get().info?.title).toBe("Second")

    // The abandoned first chat answers last; it must not win.
    resolveFirst(info({ id: "c1", title: "First" }))
    await stale
    expect(chatInfoStore.get().chatId).toBe("c2")
    expect(chatInfoStore.get().info?.title).toBe("Second")
  })

  it("fetches the invite and request panes only when the caller may see them", async () => {
    mocked.getChatInfo.mockResolvedValue(
      info({
        myPermissions: ["can_post", "can_manage_invite_links", "can_review_join_requests"],
      }),
    )
    await chatInfo.load("c1")
    expect(mocked.listInviteLinks).toHaveBeenCalledWith("c1")
    expect(mocked.listJoinRequests).toHaveBeenCalledWith("c1")
  })

  it("does not probe the admin panes for a member who cannot see them", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ myPermissions: ["can_post"] }))
    await chatInfo.load("c1")
    expect(mocked.listInviteLinks).not.toHaveBeenCalled()
    expect(mocked.listJoinRequests).not.toHaveBeenCalled()
  })

  it("keeps the panel usable and reports the error when the fetch fails", async () => {
    mocked.getChatInfo.mockRejectedValue(new Error("boom"))
    await chatInfo.load("c1")
    const cur = chatInfoStore.get()
    expect(cur.loading).toBe(false)
    expect(cur.error).toBe("boom")
  })
})

describe("chatInfo members", () => {
  it("appends the next page without duplicating a member the offset walk repeated", async () => {
    mocked.getChatInfo.mockResolvedValueOnce(
      info({ members: [member("u1"), member("u2")], hasMoreMembers: true }),
    )
    await chatInfo.load("c1")
    expect(chatInfoStore.get().members).toHaveLength(2)

    mocked.getChatInfo.mockResolvedValueOnce(
      info({
        members: [member("u2", { role: "admin" }), member("u3")],
        hasMoreMembers: false,
        memberCount: 3,
      }),
    )
    await chatInfo.loadMoreMembers()

    const members = chatInfoStore.get().members
    expect(members.map((m) => m.userId)).toEqual(["u1", "u2", "u3"])
    // The repeat is replaced, not appended, so the later role wins.
    expect(members.find((m) => m.userId === "u2")?.role).toBe("admin")
    expect(chatInfoStore.get().info?.hasMoreMembers).toBe(false)
    expect(chatInfoStore.get().info?.memberCount).toBe(3)
  })

  it("does not ask for another page when the roster is complete", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ hasMoreMembers: false }))
    await chatInfo.load("c1")
    mocked.getChatInfo.mockClear()
    await chatInfo.loadMoreMembers()
    expect(mocked.getChatInfo).not.toHaveBeenCalled()
  })

  it("patches a role in place and keeps it when the server accepts", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ members: [member("u2")] }))
    await chatInfo.load("c1")
    mocked.setMemberRole.mockResolvedValue(undefined)

    expect(await chatInfo.setRole("u2", "admin")).toBe(true)
    expect(mocked.setMemberRole).toHaveBeenCalledWith("c1", "u2", "admin")
    expect(chatInfoStore.get().members[0]?.role).toBe("admin")
  })

  it("reverts the role when the server refuses", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ members: [member("u2", { role: "member" })] }))
    await chatInfo.load("c1")
    mocked.setMemberRole.mockRejectedValue(new Error("not permitted"))

    expect(await chatInfo.setRole("u2", "admin")).toBe(false)
    expect(chatInfoStore.get().members[0]?.role).toBe("member")
    expect(chatInfoStore.get().error).toBe("not permitted")
  })

  it("re-reads the roster after a permission change instead of predicting it", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ members: [member("u2")] }))
    await chatInfo.load("c1")
    mocked.setMemberPerms.mockResolvedValue(undefined)
    mocked.getChatInfo.mockResolvedValueOnce(
      info({ members: [member("u2", { permissions: ["can_post", "can_edit_chat"] })] }),
    )

    expect(await chatInfo.setPermissions("u2", ["can_edit_chat"], [])).toBe(true)
    // The effective set is the server's to compute, so it is fetched, not guessed.
    expect(mocked.getChatInfo).toHaveBeenCalledTimes(2)
    expect(chatInfoStore.get().members[0]?.permissions).toEqual(["can_post", "can_edit_chat"])
  })
})

describe("chatInfo metadata", () => {
  it("patches the title optimistically and mirrors it onto the chat list", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ title: "Old" }))
    await chatInfo.load("c1")
    mocked.updateChatMeta.mockResolvedValue(undefined)
    chatsStore.set({
      ...chatsStore.get(),
      items: [
        {
          id: "c1",
          kind: "group",
          lastSeq: 0n,
          unreadCount: 0n,
          deliveredSeq: 0n,
          readSeq: 0n,
          isPinned: false,
          isArchived: false,
          title: "Old",
        },
      ],
    })

    expect(await chatInfo.updateMeta({ title: "New" })).toBe(true)
    expect(chatInfoStore.get().info?.title).toBe("New")
    expect(chatsStore.get().items[0]?.title).toBe("New")
  })

  it("reverts the optimistic title when the write is refused", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ title: "Old" }))
    await chatInfo.load("c1")
    mocked.updateChatMeta.mockRejectedValue(new Error("not permitted"))

    expect(await chatInfo.updateMeta({ title: "New" })).toBe(false)
    expect(chatInfoStore.get().info?.title).toBe("Old")
  })

  it("leaves the description clearable, sending the empty string", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ description: "notes" }))
    await chatInfo.load("c1")
    mocked.updateChatMeta.mockResolvedValue(undefined)

    expect(await chatInfo.updateMeta({ description: "" })).toBe(true)
    expect(mocked.updateChatMeta).toHaveBeenCalledWith("c1", { description: "" })
  })
})

describe("chatInfo invites", () => {
  it("keeps the one-time token until the dialog that shows it is dismissed", async () => {
    mocked.getChatInfo.mockResolvedValue(
      info({ myPermissions: ["can_manage_invite_links"] }),
    )
    await chatInfo.load("c1")
    mocked.createInviteLink.mockResolvedValue({
      link: {
        id: "l1",
        label: "launch",
        requiresApproval: false,
        useCount: 0,
        createdAt: "2026-01-01T00:00:00Z",
        createdBy: "u1",
      },
      token: "secret-token",
    })

    expect(await chatInfo.createLink({ label: "launch" })).toBe(true)
    expect(chatInfoStore.get().freshToken).toBe("secret-token")
    expect(chatInfoStore.get().links[0]?.id).toBe("l1")

    chatInfo.clearFreshToken()
    expect(chatInfoStore.get().freshToken).toBeUndefined()
  })

  it("reports a refused link creation and keeps no token", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ myPermissions: ["can_manage_invite_links"] }))
    await chatInfo.load("c1")
    mocked.createInviteLink.mockRejectedValue(new Error("not permitted"))

    expect(await chatInfo.createLink({})).toBe(false)
    expect(chatInfoStore.get().freshToken).toBeUndefined()
    expect(chatInfoStore.get().error).toBe("not permitted")
  })

  it("drops a revoked link from the list", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ myPermissions: ["can_manage_invite_links"] }))
    mocked.listInviteLinks.mockResolvedValue([
      { id: "l1", label: "a", requiresApproval: false, useCount: 0, createdAt: "", createdBy: "u1" },
      { id: "l2", label: "b", requiresApproval: true, useCount: 2, createdAt: "", createdBy: "u1" },
    ])
    await chatInfo.load("c1")
    mocked.revokeInviteLink.mockResolvedValue(undefined)

    expect(await chatInfo.revokeLink("l1")).toBe(true)
    expect(chatInfoStore.get().links.map((l) => l.id)).toEqual(["l2"])
  })
})

describe("chatInfo join requests", () => {
  it("removes a decided request and re-reads the roster an approval changed", async () => {
    mocked.getChatInfo.mockResolvedValue(
      info({ myRole: "admin", myPermissions: ["can_review_join_requests"] }),
    )
    mocked.listJoinRequests.mockResolvedValue([
      { id: "r1", userId: "u9", username: "u9", displayName: "Nine", note: "let me in", createdAt: "" },
    ])
    await chatInfo.load("c1")
    expect(chatInfoStore.get().requests).toHaveLength(1)

    mocked.decideJoinRequest.mockResolvedValue(undefined)
    mocked.getChatInfo.mockResolvedValueOnce(
      info({ myRole: "admin", myPermissions: ["can_review_join_requests"], members: [member("u9")] }),
    )

    expect(await chatInfo.decideRequest("r1", true)).toBe(true)
    expect(mocked.decideJoinRequest).toHaveBeenCalledWith("c1", "r1", true)
    expect(chatInfoStore.get().requests).toHaveLength(0)
    expect(chatInfoStore.get().members.map((m) => m.userId)).toEqual(["u9"])
  })

  it("keeps the request in the queue when the decision is refused", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ myPermissions: ["can_review_join_requests"] }))
    mocked.listJoinRequests.mockResolvedValue([
      { id: "r1", userId: "u9", username: "u9", displayName: "Nine", note: "", createdAt: "" },
    ])
    await chatInfo.load("c1")
    mocked.decideJoinRequest.mockRejectedValue(new Error("not permitted"))

    expect(await chatInfo.decideRequest("r1", false)).toBe(false)
    expect(chatInfoStore.get().requests).toHaveLength(1)
  })
})

describe("chatInfo.leave", () => {
  it("empties the panel so nothing of the left chat is left on screen", async () => {
    mocked.getChatInfo.mockResolvedValue(info({ members: [member("u1")] }))
    await chatInfo.load("c1")
    mocked.leaveGroup.mockResolvedValue(undefined)

    expect(await chatInfo.leave()).toBe(true)
    expect(chatInfoStore.get().chatId).toBeUndefined()
    expect(chatInfoStore.get().info).toBeUndefined()
    expect(chatInfoStore.get().members).toEqual([])
  })
})

describe("parseChatInfo", () => {
  it("defaults a null permission list to empty rather than leaving it null", () => {
    // Go marshals a nil slice as null; a member with no permissions is real, and
    // a null here would crash the first `.includes` the panel makes.
    const parsed = api.parseChatInfo({
      id: "c1",
      kind: "group",
      title: "",
      description: "",
      owner_id: "u1",
      member_count: 1,
      slow_mode_seconds: 0,
      my_role: "member",
      my_permissions: null,
      members: null,
      members_offset: 0,
      has_more_members: false,
    } as unknown as Record<string, unknown>)
    expect(parsed.myPermissions).toEqual([])
    expect(parsed.members).toEqual([])
  })

  it("carries each member's effective permissions through", () => {
    const parsed = api.parseChatInfo({
      id: "c1",
      kind: "channel",
      title: "News",
      description: "",
      owner_id: "u1",
      member_count: 1,
      slow_mode_seconds: 30,
      my_role: "owner",
      my_permissions: ["can_post"],
      members: [
        {
          user_id: "u2",
          role: "member",
          username: "u2",
          display_name: "Two",
          joined_at: "2026-01-01T00:00:00Z",
          permissions: ["can_post", "can_edit_chat"],
        },
      ],
      members_offset: 0,
      has_more_members: true,
    } as unknown as Record<string, unknown>)

    expect(parsed.kind).toBe("channel")
    expect(parsed.slowModeSeconds).toBe(30)
    expect(parsed.members[0]?.permissions).toEqual(["can_post", "can_edit_chat"])
    expect(parsed.hasMoreMembers).toBe(true)
  })
})
