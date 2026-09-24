import "fake-indexeddb/auto"
import { describe, expect, it, beforeEach } from "vitest"
import { create } from "@bufbuild/protobuf"
import { Message, MessageSchema } from "@morse/shared"
import * as cache from "../offline"

function makeMessage(seq: number, id: string, chatId = "chat-a", cmid = ""): Message {
  return create(MessageSchema, {
    id,
    conversationId: chatId,
    clientMessageId: cmid,
    senderId: "user-1",
    seq: BigInt(seq),
    createdAt: BigInt(seq * 1000),
  })
}

beforeEach(async () => {
  await cache.clearCache()
})

describe("offline cache: messages", () => {
  it("stores and reads back the most recent page with the correct watermark", async () => {
    await cache.cacheMessages("chat-a", [makeMessage(1, "m1"), makeMessage(2, "m2"), makeMessage(5, "m5")])
    await cache.flush()
    const recent = await cache.getCachedRecent("chat-a", 50)
    expect(recent.watermark).toBe(5n)
    expect(recent.rows.map((m) => m.id)).toEqual(["m1", "m2", "m5"])
  })

  it("limits the recent page and returns newest-first-then-reversed order", async () => {
    for (let s = 1; s <= 10; s++) await cache.cacheMessages("chat-a", [makeMessage(s, `m${s}`)])
    await cache.flush()
    const recent = await cache.getCachedRecent("chat-a", 3)
    expect(recent.rows.map((m) => m.id)).toEqual(["m8", "m9", "m10"])
  })

  it("deduplicates by [chatId+seq]: a re-put updates the row in place", async () => {
    await cache.cacheMessages("chat-a", [makeMessage(3, "m3-old")])
    const updated = { ...makeMessage(3, "m3-new"), deletedAt: 9n }
    await cache.cacheMessages("chat-a", [updated])
    await cache.flush()
    const rows = (await cache.getCachedRecent("chat-a", 50)).rows
    expect(rows).toHaveLength(1)
    expect(rows[0]!.id).toBe("m3-new")
  })

  it("getCachedBefore fetches the page strictly older than a seq", async () => {
    for (let s = 1; s <= 10; s++) await cache.cacheMessages("chat-a", [makeMessage(s, `m${s}`)])
    await cache.flush()
    const page = await cache.getCachedBefore("chat-a", 8n, 4)
    expect(page.rows.map((m) => m.id)).toEqual(["m4", "m5", "m6", "m7"])
    expect(page.watermark).toBe(7n)
  })

  it("removeMessage drops a single message by id", async () => {
    await cache.cacheMessages("chat-a", [makeMessage(1, "m1"), makeMessage(2, "m2")])
    await cache.flush()
    await cache.removeMessage("chat-a", "m1")
    const rows = (await cache.getCachedRecent("chat-a", 50)).rows
    expect(rows.map((m) => m.id)).toEqual(["m2"])
  })

  it("never stores optimistic (seq=0) messages in the cache", async () => {
    await cache.cacheMessages("chat-a", [makeMessage(0, "", "chat-a", "cmid-1")])
    expect((await cache.getCachedRecent("chat-a", 50)).rows).toEqual([])
  })
})

describe("offline outbox", () => {
  it("enqueues, lists and removes rows keyed by clientMessageId", async () => {
    expect(await cache.listOutbox()).toEqual([])
    await cache.enqueueOutbox({
      clientMessageId: "cmid-1",
      chatId: "chat-a",
      kind: "text",
      text: "hello",
      createdAt: 123n,
    })
    const rows = await cache.listOutbox()
    expect(rows).toHaveLength(1)
    expect(rows[0]).toMatchObject({ clientMessageId: "cmid-1", kind: "text", text: "hello" })

    await cache.removeOutbox("cmid-1")
    expect(await cache.listOutbox()).toEqual([])
  })

  it("keeps a media row with its file shape for later replay", async () => {
    const file = { id: "f1", name: "pic.png", size: 5n } as any
    await cache.enqueueOutbox({
      clientMessageId: "cmid-2",
      chatId: "chat-a",
      kind: "media",
      file,
      caption: "pic",
      createdAt: 9n,
    })
    const [row] = await cache.listOutbox()
    expect(row!.kind).toBe("media")
    expect(row!.caption).toBe("pic")
    expect((row!.file as any).id).toBe("f1")
    expect((row!.file as any).size).toBe(5n)
  })
})

describe("offline chats/users/drafts", () => {
  it("round-trips chat items", async () => {
    const item: any = {
      id: "chat-a",
      kind: "direct",
      lastSeq: 7n,
      unreadCount: 2n,
      isPinned: false,
      isArchived: false,
      draft: "hi",
    }
    await cache.cacheChats([item])
    await cache.flush()
    const rows = await cache.getCachedChats()
    expect(rows).toEqual([item])
  })

  it("round-trips users", async () => {
    const u: any = { id: "user-2", username: "bob", displayName: "Bob" }
    await cache.cacheUsers([u])
    const users = await cache.getCachedUsers(["user-2"])
    expect(users).toEqual([u])
  })

  it("round-trips drafts", async () => {
    await cache.setCachedDraft("chat-b", "wip")
    expect(await cache.getCachedDrafts()).toEqual([{ chatId: "chat-b", draft: "wip" }])
    await cache.setCachedDraft("chat-b", "")
    expect(await cache.getCachedDrafts()).toEqual([{ chatId: "chat-b", draft: "" }])
  })
})