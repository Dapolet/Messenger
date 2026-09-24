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
    vi.mocked(api.chatMessages).mockResolvedValue({ messages: [newest, oldest], watermark: 2n })

    await conversation.open("c1", "self1")

    expect(messagesStore.get().items.map((i) => i.msg.seq)).toEqual([1n, 2n])
  })

  it("keeps ordering stable after enqueueLocal (typing must not flip the chat)", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue({
      messages: [textMessage("m3", 3n), textMessage("m2", 2n), textMessage("m1", 1n)],
      watermark: 3n,
    })

    await conversation.open("c1", "self1")
    conversation.enqueueLocal("hello", "tmp-1", "self1")

    const seqs = messagesStore.get().items.map((i) => i.msg.seq)
    expect(seqs).toEqual([1n, 2n, 3n, 0n])
  })

  it("carries the reply target seq onto the optimistic message", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue({
      messages: [textMessage("m1", 1n)],
      watermark: 1n,
    })

    await conversation.open("c1", "self1")
    conversation.enqueueLocal("replying", "tmp-2", "self1", 1n)

    const optimistic = messagesStore.get().items.at(-1)!
    expect(optimistic.optimistic).toBe(true)
    expect(optimistic.msg.replyToSeq).toBe(1n)
  })

  it("fetches the pinned message alongside the thread", async () => {
    vi.mocked(api.chatMessages).mockResolvedValue({ messages: [], watermark: 0n })
    const pinned = textMessage("pm1", 5n)
    vi.mocked(api.pinnedMessage).mockResolvedValue(pinned)

    await conversation.open("c1", "self1")

    expect(messagesStore.get().pinned?.id).toBe("pm1")
  })
})