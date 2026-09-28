import { describe, expect, it, vi, beforeEach } from "vitest"
import { folders, foldersStore, emptyFolderFilter } from "../stores"
import { applyQuickFilter, chatsForFolder, folderMatches, type QuickFilter } from "../ui/helpers"
import * as api from "../api"

vi.mock("../api", () => ({
  listFolders: vi.fn(),
  createFolder: vi.fn(),
  updateFolder: vi.fn(),
  deleteFolder: vi.fn(),
  reorderFolders: vi.fn(),
}))

function folder(
  id: string,
  name: string,
  filter: api.FolderFilterDTO,
  position = 0,
  chatIds: string[] = [],
): api.FolderDTO {
  return {
    id,
    name,
    position,
    filter,
    chat_ids: chatIds,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  }
}

describe("folders filter semantics (mirrors the server resolver)", () => {
  const chat = (id: string, unread: bigint, archived = false) => ({
    id,
    isArchived: archived,
    unreadCount: unread,
  })

  it("drops archived chats even when included", () => {
    expect(
      folderMatches(chat("c1", 0n, true), { include_chat_ids: ["c1"], exclude_chat_ids: [], unread_only: false }),
    ).toBe(false)
  })

  it("keeps non-archived chats when include list is empty", () => {
    expect(
      folderMatches(chat("c1", 0n), { include_chat_ids: [], exclude_chat_ids: [], unread_only: false }),
    ).toBe(true)
  })

  it("restricts to the include list when it is non-empty", () => {
    const f = { include_chat_ids: ["c1"], exclude_chat_ids: [], unread_only: false }
    expect(folderMatches(chat("c1", 0n), f)).toBe(true)
    expect(folderMatches(chat("c2", 0n), f)).toBe(false)
  })

  it("lets exclusion beat inclusion", () => {
    const f = { include_chat_ids: ["c1", "c2"], exclude_chat_ids: ["c1"], unread_only: false }
    expect(folderMatches(chat("c1", 0n), f)).toBe(false)
    expect(folderMatches(chat("c2", 0n), f)).toBe(true)
  })

  it("unread-only keeps only chats with unread", () => {
    const f = { include_chat_ids: [], exclude_chat_ids: [], unread_only: true }
    expect(folderMatches(chat("u", 1n), f)).toBe(true)
    expect(folderMatches(chat("r", 0n), f)).toBe(false)
  })

  it("chatsForFolder preserves input order and applies every rule", () => {
    const list = [chat("a", 1n), chat("b", 0n), chat("c", 3n, true), chat("d", 2n)]
    expect(
      chatsForFolder(list, { include_chat_ids: [], exclude_chat_ids: ["d"], unread_only: true }),
    ).toEqual(["a"])
  })
})

describe("applyQuickFilter (transient sidebar toggles)", () => {
  const chat = (overrides: Partial<Parameters<typeof applyQuickFilter>[0]> = {}) => ({
    kind: "direct",
    isPinned: false,
    unreadCount: 0n,
    ...overrides,
  })

  it("keeps every chat on 'all'", () => {
    for (const kind of ["direct", "group", "channel", "saved"] as const) {
      expect(applyQuickFilter(chat({ kind, isPinned: true, unreadCount: 4n }), "all")).toBe(true)
    }
  })

  it("unread keeps only chats with a non-zero unread count", () => {
    expect(applyQuickFilter(chat({ unreadCount: 1n }), "unread")).toBe(true)
    expect(applyQuickFilter(chat({ unreadCount: 0n }), "unread")).toBe(false)
  })

  it("pinned keeps only pinned chats", () => {
    expect(applyQuickFilter(chat({ isPinned: true }), "pinned")).toBe(true)
    expect(applyQuickFilter(chat({ isPinned: false }), "pinned")).toBe(false)
  })

  it("groups and channels match on kind only", () => {
    expect(applyQuickFilter(chat({ kind: "group" }), "groups")).toBe(true)
    expect(applyQuickFilter(chat({ kind: "channel" }), "groups")).toBe(false)
    expect(applyQuickFilter(chat({ kind: "channel" }), "channels")).toBe(true)
    // Saved Messages is neither, so it only ever shows under "all".
    expect(applyQuickFilter(chat({ kind: "saved" }), "groups")).toBe(false)
    expect(applyQuickFilter(chat({ kind: "saved" }), "channels")).toBe(false)
  })

  it("private keeps direct chats only", () => {
    expect(applyQuickFilter(chat({ kind: "direct" }), "private")).toBe(true)
    expect(applyQuickFilter(chat({ kind: "group" }), "private")).toBe(false)
    expect(applyQuickFilter(chat({ kind: "channel" }), "private")).toBe(false)
    expect(applyQuickFilter(chat({ kind: "saved" }), "private")).toBe(false)
  })

  it("treats an unknown filter as 'all' instead of hiding everything", () => {
    expect(applyQuickFilter(chat(), "nonsense" as QuickFilter)).toBe(true)
  })
})

describe("foldersStore", () => {
  beforeEach(() => {
    foldersStore.set({
      items: [],
      activeId: undefined,
      loaded: false,
      loading: false,
      error: undefined,
      saving: false,
    })
    vi.mocked(api.listFolders).mockReset()
    vi.mocked(api.createFolder).mockReset()
    vi.mocked(api.updateFolder).mockReset()
    vi.mocked(api.deleteFolder).mockReset()
    vi.mocked(api.reorderFolders).mockReset()
  })

  it("load sorts by position", async () => {
    vi.mocked(api.listFolders).mockResolvedValue([
      folder("b", "B", emptyFolderFilter(), 1),
      folder("a", "A", emptyFolderFilter(), 0),
    ])
    await folders.load()
    expect(foldersStore.get().items.map((f) => f.id)).toEqual(["a", "b"])
    expect(foldersStore.get().loaded).toBe(true)
  })

  it("create applies the returned folder", async () => {
    vi.mocked(api.createFolder).mockResolvedValue(folder("a", "Work", emptyFolderFilter(), 0))
    const made = await folders.create("Work", emptyFolderFilter())
    expect(made?.id).toBe("a")
    expect(foldersStore.get().items).toHaveLength(1)
  })

  it("update replaces the matching folder", async () => {
    foldersStore.set({
      ...foldersStore.get(),
      items: [folder("a", "Work", emptyFolderFilter(), 0)],
    })
    vi.mocked(api.updateFolder).mockResolvedValue(folder("a", "Renamed", emptyFolderFilter(), 0))
    const ok = await folders.update("a", { name: "Renamed" })
    expect(ok).toBe(true)
    expect(foldersStore.get().items[0]?.name).toBe("Renamed")
  })

  it("removeRemote drops the folder and clears activeId", async () => {
    foldersStore.set({
      ...foldersStore.get(),
      items: [folder("a", "Work", emptyFolderFilter(), 0)],
      activeId: "a",
    })
    vi.mocked(api.deleteFolder).mockResolvedValue(undefined)
    const ok = await folders.removeRemote("a")
    expect(ok).toBe(true)
    expect(foldersStore.get().items).toHaveLength(0)
    expect(foldersStore.get().activeId).toBeUndefined()
  })

  it("reorder optimistically reorders and keeps positions in sync", async () => {
    foldersStore.set({
      ...foldersStore.get(),
      items: [
        folder("a", "A", emptyFolderFilter(), 0),
        folder("b", "B", emptyFolderFilter(), 1),
      ],
    })
    vi.mocked(api.reorderFolders).mockResolvedValue(undefined)
    const ok = await folders.reorder(["b", "a"])
    expect(ok).toBe(true)
    expect(foldersStore.get().items.map((f) => f.id)).toEqual(["b", "a"])
    expect(foldersStore.get().items.map((f) => f.position)).toEqual([0, 1])
  })

  it("reorder rolls back on failure", async () => {
    foldersStore.set({
      ...foldersStore.get(),
      items: [
        folder("a", "A", emptyFolderFilter(), 0),
        folder("b", "B", emptyFolderFilter(), 1),
      ],
    })
    vi.mocked(api.reorderFolders).mockRejectedValue(new Error("nope"))
    const ok = await folders.reorder(["b", "a"])
    expect(ok).toBe(false)
    expect(foldersStore.get().items.map((f) => f.id)).toEqual(["a", "b"])
  })
})
