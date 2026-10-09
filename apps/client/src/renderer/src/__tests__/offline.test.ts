import "fake-indexeddb/auto"
import { describe, expect, it, beforeEach } from "vitest"
import { create } from "@bufbuild/protobuf"
import { Message, MessageSchema } from "@bloom/shared"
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

  it("round-trips voice, sticker, location, and contact rows for replay", async () => {
    const file = { id: "f2", name: "clip.webm", mime: "audio/webm" } as any
    await cache.enqueueOutbox({
      clientMessageId: "cmid-voice",
      chatId: "chat-a",
      kind: "voice",
      file,
      durationMs: 3500,
      createdAt: 10n,
    })
    await cache.enqueueOutbox({
      clientMessageId: "cmid-sticker",
      chatId: "chat-a",
      kind: "sticker",
      file: { id: "f3", name: "heart.png" } as any,
      emoji: "❤️",
      createdAt: 11n,
    })
    await cache.enqueueOutbox({
      clientMessageId: "cmid-loc",
      chatId: "chat-a",
      kind: "location",
      latitude: 51.5072,
      longitude: -0.1276,
      locationName: "London",
      createdAt: 12n,
    })
    await cache.enqueueOutbox({
      clientMessageId: "cmid-contact",
      chatId: "chat-a",
      kind: "contact",
      userId: "user-9",
      createdAt: 13n,
    })

    const rows = await cache.listOutbox()
    const byID = Object.fromEntries(rows.map((r) => [r.clientMessageId, r]))

    const voice = byID["cmid-voice"]!
    expect(voice.kind).toBe("voice")
    expect(voice.durationMs).toBe(3500)
    expect((voice.file as any).id).toBe("f2")
    expect(voice.createdAt).toBe(10n)

    const sticker = byID["cmid-sticker"]!
    expect(sticker.kind).toBe("sticker")
    expect(sticker.emoji).toBe("❤️")
    expect((sticker.file as any).id).toBe("f3")

    const loc = byID["cmid-loc"]!
    expect(loc.kind).toBe("location")
    expect(loc.latitude).toBe(51.5072)
    expect(loc.longitude).toBe(-0.1276)
    expect(loc.locationName).toBe("London")
    expect(loc.createdAt).toBe(12n)

    const contact = byID["cmid-contact"]!
    expect(contact.kind).toBe("contact")
    expect(contact.userId).toBe("user-9")
  })

  it("round-trips a poll row with its full shape", async () => {
    const poll = {
      question: "lunch?",
      options: [
        { text: "pizza", id: 1 },
        { text: "sushi", id: 2 },
      ],
      anonymous: true,
    }
    await cache.enqueueOutbox({
      clientMessageId: "cmid-poll",
      chatId: "chat-a",
      kind: "poll",
      poll,
      createdAt: 14n,
    })
    const [row] = await cache.listOutbox()
    expect(row!.kind).toBe("poll")
    expect(row!.poll).toEqual(poll)
    expect(row!.createdAt).toBe(14n)
  })

  it("removes one outbox row without disturbing its siblings", async () => {
    await cache.enqueueOutbox({ clientMessageId: "cmid-a", chatId: "chat-a", kind: "text", text: "x", createdAt: 1n })
    await cache.enqueueOutbox({ clientMessageId: "cmid-b", chatId: "chat-a", kind: "voice", durationMs: 5, createdAt: 2n })
    await cache.removeOutbox("cmid-a")
    const rows = await cache.listOutbox()
    expect(rows).toHaveLength(1)
    expect(rows[0]!.clientMessageId).toBe("cmid-b")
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

  it("normalizes legacy string date fields on chat rows to Date instances", async () => {
    const iso = "2020-05-04T10:00:00.000Z"
    const legacy: any = {
      id: "chat-legacy",
      kind: "direct",
      lastSeq: 1n,
      unreadCount: 0n,
      isPinned: false,
      isArchived: false,
      // Pre-tagging builds persisted Date fields as plain strings.
      lastMessageAt: iso,
      mutedUntil: iso,
    }
    await cache.cacheChats([legacy])
    await cache.flush()
    const [row] = await cache.getCachedChats()
    expect(row!.lastMessageAt).toBeInstanceOf(Date)
    expect(row!.lastMessageAt?.toISOString()).toBe(iso)
    expect(row!.mutedUntil).toBeInstanceOf(Date)
    expect(row!.mutedUntil?.toISOString()).toBe(iso)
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
it("does not restore pending chat/message writes after logout", async () => {
  cache.cacheChats([{ id: "old-account", lastSeq: 2n } as any])
  await cache.cacheMessages("chat-a", [makeMessage(1, "old-message")])
  await cache.clearCache()
  await new Promise((resolve) => setTimeout(resolve, 900))
  expect(await cache.getCachedChats()).toEqual([])
  expect((await cache.getCachedRecent("chat-a")).rows).toEqual([])
})

it("partitions outboxes and messages by account", async () => {
  cache.setAccount("account-a")
  await cache.clearCache()
  await cache.cacheMessages("chat-a", [makeMessage(1, "account-a-message")])
  await cache.enqueueOutbox({ clientMessageId: "private-pending", chatId: "chat-a", kind: "text", text: "private", createdAt: 1n })
  await cache.flush()
  cache.setAccount("account-b")
  await cache.clearCache()
  expect(await cache.listOutbox()).toEqual([])
  expect((await cache.getCachedRecent("chat-a")).rows).toEqual([])
  cache.setAccount("account-a")
  expect((await cache.listOutbox()).map(r => r.clientMessageId)).toEqual(["private-pending"])
  await cache.clearCache()
})

it("clears the departing account even when the account switches immediately", async () => {
  cache.setAccount("departing-account")
  await cache.enqueueOutbox({ clientMessageId: "to-clear", chatId: "chat-a", kind: "text", text: "private", createdAt: 1n })
  const clearing = cache.clearCache()
  cache.setAccount("next-account")
  await clearing
  cache.setAccount("departing-account")
  expect(await cache.listOutbox()).toEqual([])
})
