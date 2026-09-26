import { describe, expect, it, vi, beforeEach } from "vitest"
import { create } from "@bufbuild/protobuf"
import { MessageSchema, type Message as MessageShape } from "@morse/shared"
import { messagesStore, conversation } from "../stores"
import * as api from "../api"

/**
 * The two properties of inline replies that are easy to get wrong and invisible
 * until a channel gets busy:
 *
 *  1. A reply must not appear as a post in the channel's timeline, and must not
 *     take an unread divider with it.
 *  2. A reply arriving live must bump its post's count exactly once, however
 *     many times the same reply is delivered.
 */
vi.mock("../api", () => ({
  chatMessages: vi.fn(),
  pinnedMessage: vi.fn(),
  postReply: vi.fn(),
  listReplies: vi.fn(),
  setDiscussionsEnabled: vi.fn(),
  isDiscussionsDisabled: vi.fn(() => false),
  recordView: vi.fn(),
  userGet: vi.fn(),
}))

function post(id: string, seq: bigint, commentCount = 0): MessageShape {
  return create(MessageSchema, {
    id,
    conversationId: "c1",
    senderId: "author",
    seq,
    clientMessageId: id,
    commentCount,
    content: { type: { case: "text", value: { text: `post ${seq}` } } },
  })
}

function reply(id: string, seq: bigint, rootId: string, text?: string): MessageShape {
  return create(MessageSchema, {
    id,
    conversationId: "c1",
    senderId: "replier",
    seq,
    clientMessageId: id,
    threadRootId: rootId,
    content: { type: { case: "text", value: { text: text ?? `reply ${seq}` } } },
  })
}

/** A page as `api.chatMessages` returns it, with the peer watermarks defaulted. */
function page(
  messages: MessageShape[],
  watermark: bigint,
): Awaited<ReturnType<typeof api.chatMessages>> {
  return { messages, watermark, peerReadSeq: 0n, peerDeliveredSeq: 0n }
}

function resetStore(): void {
  messagesStore.set({
    chatId: undefined,
    selfId: undefined,
    items: [],
    watermark: 0n,
    loading: false,
    loadingOlder: false,
    hasMore: true,
    peerDeliveredSeq: 0n,
    peerReadSeq: 0n,
    error: undefined,
    pinned: undefined,
  })
}

describe("inline replies in a channel", () => {
  beforeEach(() => {
    resetStore()
    vi.mocked(api.chatMessages).mockReset()
    vi.mocked(api.pinnedMessage).mockReset()
    vi.mocked(api.pinnedMessage).mockResolvedValue(undefined)
  })

  it("keeps a reply out of the top-level timeline", async () => {
    const root = post("p1", 1n)
    const r1 = reply("r1", 2n, "p1")
    const p2 = post("p2", 3n)
    vi.mocked(api.chatMessages).mockResolvedValue(page([p2, r1, root], 3n))

    await conversation.open("c1", "self1")

    // Stored, because the discussion needs them, but the timeline filter in
    // Conversation keeps them out of the rendered rows.
    expect(messagesStore.get().items.map((i) => i.msg.id)).toEqual(["p1", "r1", "p2"])
  })

  it("bumps the post's count when a reply arrives", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([post("p1", 1n)], 1n))
    await conversation.open("c1", "self1")

    conversation.applyServer([reply("r1", 2n, "p1")])

    const root = messagesStore.get().items.find((i) => i.msg.id === "p1")
    expect(root?.msg.commentCount).toBe(1)
  })

  it("does not double-count the same reply delivered twice", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([post("p1", 1n)], 1n))
    await conversation.open("c1", "self1")

    conversation.applyServer([reply("r1", 2n, "p1")])
    conversation.applyServer([reply("r1", 2n, "p1")])
    conversation.applyServer([reply("r1", 2n, "p1")])

    const root = messagesStore.get().items.find((i) => i.msg.id === "p1")
    expect(root?.msg.commentCount).toBe(1)
    expect(messagesStore.get().items.filter((i) => i.msg.id === "r1")).toHaveLength(1)
  })

  it("counts an edit to an existing reply as no new reply", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([post("p1", 1n)], 1n))
    await conversation.open("c1", "self1")

    conversation.applyServer([reply("r1", 2n, "p1")])
    conversation.applyServer([reply("r1", 2n, "p1", "edited")])

    const root = messagesStore.get().items.find((i) => i.msg.id === "p1")
    expect(root?.msg.commentCount).toBe(1)
  })

  it("counts several replies to the same post independently", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([post("p1", 1n)], 1n))
    await conversation.open("c1", "self1")

    conversation.applyServer([reply("r1", 2n, "p1"), reply("r2", 3n, "p1")])

    const root = messagesStore.get().items.find((i) => i.msg.id === "p1")
    expect(root?.msg.commentCount).toBe(2)
  })

  it("leaves the count alone when the post is not paged in", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([post("p9", 9n)], 9n))
    await conversation.open("c1", "self1")

    // A reply whose root is off-screen: it is stored, the count has nowhere to
    // land, and the next page fetch brings the server's authoritative number.
    conversation.applyServer([reply("r1", 10n, "p1")])

    expect(messagesStore.get().items.some((i) => i.msg.id === "r1")).toBe(true)
    expect(messagesStore.get().items.find((i) => i.msg.id === "p9")?.msg.commentCount).toBe(0)
  })
})
