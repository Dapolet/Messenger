import { describe, expect, it, vi, beforeEach } from "vitest"
import { create } from "@bufbuild/protobuf"
import { MessageSchema, type Message as MessageShape } from "@morse/shared"
import { messagesStore, conversation } from "../stores"
import * as api from "../api"

vi.mock("../api", () => ({
  chatMessages: vi.fn(),
  pinnedMessage: vi.fn(),
}))

function textMessage(id: string, seq: bigint): MessageShape {
  return create(MessageSchema, {
    id,
    conversationId: "c1",
    senderId: "self1",
    seq,
    clientMessageId: id,
    content: { type: { case: "text", value: { text: `m${seq}` } } },
  })
}

/** A page as `api.chatMessages` returns it; the peer watermarks seed the ticks. */
function page(
  messages: MessageShape[],
  watermark: bigint,
  peer: { read?: bigint; delivered?: bigint } = {},
): Awaited<ReturnType<typeof api.chatMessages>> {
  return {
    messages,
    watermark,
    peerReadSeq: peer.read ?? 0n,
    peerDeliveredSeq: peer.delivered ?? 0n,
  }
}

describe("conversation.open ordering (regression: chat must not render flipped)", () => {
  beforeEach(() => {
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
    vi.mocked(api.chatMessages).mockReset()
    vi.mocked(api.pinnedMessage).mockReset()
    vi.mocked(api.pinnedMessage).mockResolvedValue(undefined)
  })

  it("renders ascending even though the API returns newest-first", async () => {
    const newest = textMessage("m2", 2n)
    const oldest = textMessage("m1", 1n)
    vi.mocked(api.chatMessages).mockResolvedValue(page([newest, oldest], 2n))

    await conversation.open("c1", "self1")

    expect(messagesStore.get().items.map((i) => i.msg.seq)).toEqual([1n, 2n])
  })

  it("keeps ordering stable after enqueueLocal (typing must not flip the chat)", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(
      page([textMessage("m3", 3n), textMessage("m2", 2n), textMessage("m1", 1n)], 3n),
    )

    await conversation.open("c1", "self1")
    conversation.enqueueLocal("hello", "tmp-1", "self1")

    const seqs = messagesStore.get().items.map((i) => i.msg.seq)
    expect(seqs).toEqual([1n, 2n, 3n, 0n])
  })

  it("carries the reply target seq onto the optimistic message", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([textMessage("m1", 1n)], 1n))

    await conversation.open("c1", "self1")
    conversation.enqueueLocal("replying", "tmp-2", "self1", 1n)

    const optimistic = messagesStore.get().items.at(-1)!
    expect(optimistic.optimistic).toBe(true)
    expect(optimistic.msg.replyToSeq).toBe(1n)
  })

  it("fetches the pinned message alongside the thread", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([], 0n))
    const pinned = textMessage("pm1", 5n)
    vi.mocked(api.pinnedMessage).mockResolvedValue(pinned)

    await conversation.open("c1", "self1")

    expect(messagesStore.get().pinned?.id).toBe("pm1")
  })
})

/**
 * Regression: the per-message ticks (sent / delivered / read) used to reset to
 * "sent" on every open. `peerReadSeq` was cleared to 0 and only ever raised by
 * a *live* receipt, so a conversation reopened later showed grey single-checks
 * for the whole history. The page fetch now carries the peer's watermarks.
 */
describe("conversation.open seeds receipt ticks from the peer watermarks", () => {
  beforeEach(() => {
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
    vi.mocked(api.chatMessages).mockReset()
    vi.mocked(api.pinnedMessage).mockReset()
    vi.mocked(api.pinnedMessage).mockResolvedValue(undefined)
  })

  it("marks everything the peer has read as read, and nothing beyond it", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(
      page([textMessage("m3", 3n), textMessage("m2", 2n), textMessage("m1", 1n)], 3n, {
        read: 2n,
        delivered: 2n,
      }),
    )

    await conversation.open("c1", "self1")

    const bySeq = (seq: bigint) => messagesStore.get().items.find((i) => i.msg.seq === seq)
    expect(bySeq(1n)?.read).toBe(true)
    expect(bySeq(1n)?.delivered).toBe(true)
    expect(bySeq(2n)?.read).toBe(true)
    expect(bySeq(2n)?.delivered).toBe(true)
    // Beyond the peer's watermark: acked but neither delivered nor read.
    expect(bySeq(3n)?.read).toBeFalsy()
    expect(bySeq(3n)?.delivered).toBeFalsy()
    expect(messagesStore.get().peerReadSeq).toBe(2n)
    expect(messagesStore.get().peerDeliveredSeq).toBe(2n)
  })

  it("distinguishes delivered-but-not-read from merely sent", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(
      page([textMessage("m2", 2n), textMessage("m1", 1n)], 2n, { read: 1n, delivered: 2n }),
    )

    await conversation.open("c1", "self1")

    const bySeq = (seq: bigint) => messagesStore.get().items.find((i) => i.msg.seq === seq)
    expect(bySeq(1n)?.read).toBe(true)
    expect(bySeq(1n)?.delivered).toBe(true)
    expect(bySeq(2n)?.delivered).toBe(true)
    expect(bySeq(2n)?.read).toBeFalsy()
  })

  it("opensAt seeds the same watermarks as open", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(
      page([textMessage("m2", 2n), textMessage("m1", 1n)], 2n, { read: 2n, delivered: 2n }),
    )

    await conversation.openAt("c1", "self1", 1n)

    expect(messagesStore.get().items.every((i) => i.read === true)).toBe(true)
  })

  it("leaves messages un-ticked when the peer has read nothing", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue(page([textMessage("m1", 1n)], 1n))

    await conversation.open("c1", "self1")

    expect(messagesStore.get().items[0]?.read).toBeFalsy()
    expect(messagesStore.get().items[0]?.delivered).toBeFalsy()
  })
})