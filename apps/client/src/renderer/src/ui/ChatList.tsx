import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
import { chats, chatsStore, connStore, folders, foldersStore, presenceStore, quickFiltersStore, typingStore, useStore } from "../stores"
import * as realtime from "../realtime"
import {
  applyQuickFilter,
  displayName,
  fmtChatTime,
  folderMatches,
  isMutedUntil,
  msgExcerpt,
  muteUntilFromDuration,
  QUICK_FILTERS,
  type QuickFilter,
} from "./helpers"
import { useAvatarUrl } from "../hooks"
import { Avatar } from "./Avatar"
import { CreateGroupDialog } from "./CreateGroup"
import { Button, IconButton, Menu, Segmented } from "./primitives"
import i18n from "../i18n"
import * as I from "./icons"
import type { ChatItem } from "../stores"

function chatLastTime(chat: ChatItem): Date | undefined {
  if (chat.lastMessageAt) return chat.lastMessageAt
  if (chat.lastMessage && chat.lastMessage.createdAt !== undefined)
    return new Date(Number(chat.lastMessage.createdAt))
  return undefined
}

function chatName(chat: ChatItem): string {
  if (chat.kind === "saved") return i18n.t("chats.savedMessages")
  return chat.title ?? displayName(chat.peer)
}

function matchChat(chat: ChatItem, q: string): boolean {
  if (!q) return true
  const hay = `${chatName(chat)} ${chat.peer?.username ?? ""} ${chat.title ?? ""}`.toLowerCase()
  return hay.includes(q)
}

// Every entry is a real *duration* in ms; "forever" saturates inside
// muteUntilFromDuration so the deadline stays within RFC3339's 4-digit year.
const MUTE_DURATIONS: { key: "hour" | "eightHours" | "day" | "week" | "forever"; ms: number }[] = [
  { key: "hour", ms: 3_600_000 },
  { key: "eightHours", ms: 8 * 3_600_000 },
  { key: "day", ms: 24 * 3_600_000 },
  { key: "week", ms: 7 * 24 * 3_600_000 },
  { key: "forever", ms: Number.MAX_SAFE_INTEGER },
]

function ChatRow({
  chat,
  active,
  muted,
  onSelect,
}: {
  chat: ChatItem
  active: boolean
  muted: boolean
  onSelect: (id: string) => void
}) {
  const { t } = useTranslation()
  const { map: presenceMap } = useStore(presenceStore)
  const { map: typingMap } = useStore(typingStore)
  const peer = chat.peer
  const name = chatName(chat)
  const typingNow = peer ? typingMap[peer.id] === true : false
  const online = peer ? presenceMap[peer.id]?.online : undefined
  const unread = Number(chat.unreadCount)
  const [hovered, setHovered] = useState(false)
  const [muteOpen, setMuteOpen] = useState(false)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const draftPreview = chat.draft?.trim()
  // Saved Messages is a system chat: it is always pinned to the top, has no
  // peer to mute and must never be archived or deleted by accident, so its
  // per-chat actions are hidden entirely.
  const isSaved = chat.kind === "saved"

  async function confirmDelete(): Promise<void> {
    if (deleting) return
    setDeleting(true)
    try {
      await chats.remove(chat.id)
    } catch {
      setDeleteOpen(true)
    } finally {
      setDeleting(false)
    }
  }

  return (
    <div
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => {
        setHovered(false)
        setMuteOpen(false)
        setDeleteOpen(false)
      }}
      onClick={() => onSelect(chat.id)}
      role="button"
      tabIndex={0}
      onKeyDown={(e) => {
        if (e.key === "Enter") onSelect(chat.id)
      }}
      className={`relative flex w-full cursor-pointer items-center gap-3 border-b border-border/60 px-4 py-3 text-left transition ${
        active ? "bg-elevated" : "hover:bg-elevated/60 active:bg-elevated/60"
      }`}
    >
      <Avatar name={name} online={online} />

      <div className="min-w-0 flex-1">
        <div className="flex items-baseline justify-between gap-2">
          <span className="flex min-w-0 items-center gap-1.5">
            {isSaved ? (
              <I.BookmarkIcon className="h-3 w-3 shrink-0 text-accent" />
            ) : (
              chat.isPinned && <I.PinIcon className="h-3 w-3 shrink-0 text-muted" />
            )}
            {muted && !chat.isArchived && <I.BellOffIcon className="h-3 w-3 shrink-0 text-muted" />}
            <span className="truncate text-body font-medium text-text">{name}</span>
          </span>
          <span className="shrink-0 text-meta text-muted">{fmtChatTime(chatLastTime(chat))}</span>
        </div>
        <div className="mt-0.5 flex items-center justify-between gap-2">
          {typingNow ? (
            <span className="truncate text-meta text-teal">{t("chats.typing")}</span>
          ) : draftPreview ? (
            <span className="truncate text-meta italic text-accent/80">
              {t("chats.draftPreview", { preview: draftPreview })}
            </span>
          ) : chat.lastMessage ? (
            <span className="truncate text-meta text-muted">{msgExcerpt(chat.lastMessage)}</span>
          ) : (
            <span className="truncate text-meta text-muted">{t("chats.noMessages")}</span>
          )}
          {!chat.isArchived && unread > 0 && (
            <span className="flex h-5 min-w-5 shrink-0 items-center justify-center rounded-full bg-accent px-1.5 text-micro font-semibold text-accent-ink">
              {unread > 99 ? "99+" : unread}
            </span>
          )}
        </div>
      </div>

      {hovered && !isSaved && (
        <div
          className="absolute right-2 top-1/2 z-20 flex -translate-y-1/2 items-center gap-0.5 rounded-lg border border-border bg-elevated p-0.5 shadow-sm"
          onClick={(e) => e.stopPropagation()}
        >
          <IconButton
            onClick={() => chats.pin(chat.id, !chat.isPinned)}
            label={chat.isPinned ? t("chats.unpinChat") : t("chats.pinChat")}
            size="sm"
            title={chat.isPinned ? t("chats.unpin") : t("chats.pin")}
            className={chat.isPinned ? "text-accent" : ""}
          >
            <I.PinIcon className="h-3.5 w-3.5" />
          </IconButton>
          <IconButton
            onClick={() => {
              setDeleteOpen(false)
              if (muted) {
                chats.mute(chat.id, undefined)
              } else {
                setMuteOpen((v) => !v)
              }
            }}
            label={muted ? t("chats.unmuteChat") : t("chats.muteChat")}
            size="sm"
            title={muted ? t("chats.unmute") : t("chats.mute")}
            className={muted ? "text-accent" : ""}
          >
            {muted ? <I.BellOffIcon className="h-3.5 w-3.5" /> : <I.BellIcon className="h-3.5 w-3.5" />}
          </IconButton>
          <IconButton
            onClick={() => {
              setMuteOpen(false)
              setDeleteOpen((v) => !v)
            }}
            label={t("chats.deleteChat")}
            size="sm"
            variant="danger"
            title={t("chats.deleteChat")}
          >
            <I.TrashIcon className="h-3.5 w-3.5" />
          </IconButton>
          <IconButton
            onClick={() => chats.archive(chat.id, !chat.isArchived)}
            label={chat.isArchived ? t("chats.unarchiveChat") : t("chats.archiveChat")}
            size="sm"
            title={chat.isArchived ? t("chats.unarchiveChat") : t("chats.archiveChat")}
            className={chat.isArchived ? "text-accent" : ""}
          >
            <I.ArchiveIcon className="h-3.5 w-3.5" />
          </IconButton>
        </div>
      )}

      {deleteOpen && (
        <div
          className="absolute right-2 top-full z-30 w-56 rounded-card border border-border bg-elevated p-2.5 shadow-md"
          onClick={(e) => e.stopPropagation()}
        >
          <p className="text-meta font-semibold text-text">{t("chats.deleteChatConfirm")}</p>
          <p className="mt-1 text-micro leading-snug text-muted">{t("chats.deleteChatWarning")}</p>
          <div className="mt-2.5 flex justify-end gap-1.5">
            <Button size="sm" variant="ghost" onClick={() => setDeleteOpen(false)}>
              {t("chats.cancel")}
            </Button>
            <Button size="sm" variant="dangerSolid" onClick={() => void confirmDelete()} disabled={deleting}>
              {t("chats.delete")}
            </Button>
          </div>
        </div>
      )}

      {muteOpen && (
        <div
          className="absolute right-2 top-full z-30 w-36 rounded-xl border border-border bg-elevated p-1 shadow-md"
          onClick={(e) => e.stopPropagation()}
        >
          {MUTE_DURATIONS.map((d) => (
            <button
              key={d.key}
              onClick={() => {
                chats.mute(chat.id, muteUntilFromDuration(d.ms))
                setMuteOpen(false)
              }}
              className="block w-full rounded-lg px-3 py-1.5 text-left text-meta text-text transition hover:bg-bg active:bg-bg"
            >
              {t(`chats.muteDurations.${d.key}`)}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

export function ChatList({
  activeId,
  user,
  view,
  onSelect,
  onNav,
  onLogout,
  focusToken,
}: {
  activeId?: string
  user: User
  view: "chat" | "contacts" | "settings"
  onSelect: (id: string) => void
  onNav: (view: "chat" | "contacts" | "settings") => void
  onLogout: () => void
  focusToken?: number
}) {
  const { items, loading, error, search, searchQuery } = useStore(chatsStore)
  const foldersState = useStore(foldersStore)
  const { hidden } = useStore(quickFiltersStore)
  const conn = useStore(connStore)
  const selfAvatar = useAvatarUrl(user.avatarFileId)
  const [createOpen, setCreateOpen] = useState(false)
  const [searchDebounced, setSearchDebounced] = useState("")
  const [now, setNow] = useState(() => Date.now())
  const [quickFilter, setQuickFilter] = useState<QuickFilter>("all")
  const debounceRef = useRef<number | undefined>(undefined)
  const searchRef = useRef<HTMLInputElement>(null)
  const { t } = useTranslation()

  const searching = searchQuery !== ""

  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 30_000)
    return () => window.clearInterval(id)
  }, [])

  useEffect(() => {
    if (debounceRef.current) window.clearTimeout(debounceRef.current)
    debounceRef.current = window.setTimeout(() => {
      setSearchDebounced(searchQuery)
      if (searchQuery.trim()) void chats.search(searchQuery.trim())
      else chats.clearSearch()
    }, 250)
    return () => window.clearTimeout(debounceRef.current)
  }, [searchQuery])

  // Desktop shortcut (Cmd/Ctrl+F) steers focus into the search field. Each
  // new token re-focuses and selects prior text so typing replaces it.
  useEffect(() => {
    if (!focusToken) return
    searchRef.current?.focus()
    searchRef.current?.select()
  }, [focusToken])

  const q = searchQuery.trim().toLowerCase()
  // Folder membership is recomputed against the live chat list so a folder stays
  // correct as unread counts change between refetches.
  const activeFolder = foldersState.items.find((f) => f.id === foldersState.activeId)
  const filtered = items.filter((c) => matchChat(c, q))
  const folderFiltered = activeFolder
    ? filtered.filter((c) => folderMatches(c, activeFolder.filter))
    : filtered
  // Quick filters are transient client-side toggles layered on top of the open
  // folder: they never round-trip to the server and reset on remount. The
  // folder manager can hide chips; if the active chip was hidden, fall back to
  // "all" (or the first chip still visible) so a hidden filter never keeps
  // silently narrowing the list.
  const visibleFilters = QUICK_FILTERS.filter((f) => !hidden.includes(f.key))
  const activeFilter: QuickFilter = visibleFilters.some((f) => f.key === quickFilter)
    ? quickFilter
    : visibleFilters.some((f) => f.key === "all")
      ? "all"
      : (visibleFilters[0]?.key ?? "all")
  const quickFilterOptions = [
    ...visibleFilters.map((f) => ({ value: f.key, label: t(f.labelKey) })),
    ...foldersState.items.map((f) => ({ value: f.id, label: f.name })),
  ]
  const quickFiltered =
    activeFilter === "all"
      ? folderFiltered
      : folderFiltered.filter((c) => applyQuickFilter(c, activeFilter))
  const activeChats = quickFiltered.filter((c) => !c.isArchived)
  const archivedChats = quickFiltered.filter((c) => c.isArchived)

  function pickUser(u: User): void {
    setSearchDebounced("")
    void chats.startDirect(u.id).then((dto) => {
      if (dto) {
        realtime.subscribePresence([dto.peer?.id ?? u.id])
        onSelect(dto.id)
      }
    })
  }

  function renderRows(list: ChatItem[]): React.ReactNode {
    return list.map((chat) => {
      const isMuted = isMutedUntil(chat.mutedUntil, now)
      return (
        <ChatRow
          key={chat.id}
          chat={chat}
          active={chat.id === activeId}
          muted={isMuted}
          onSelect={onSelect}
        />
      )
    })
  }

  return (
    <>
    {createOpen && (
      <CreateGroupDialog
        onClose={() => setCreateOpen(false)}
        onCreated={(id: string) => {
          setCreateOpen(false)
          onSelect(id)
        }}
      />
    )}
    <aside className="animate-fade-in flex h-full w-full flex-col border-r border-border bg-panel">
      <header className="flex items-center gap-2 border-b border-border px-4 py-3">
        <Avatar name={displayName(user)} src={selfAvatar} online={false} size="sm" />
        <div className="min-w-0 flex-1">
          <div className="truncate text-body font-semibold text-text">{displayName(user)}</div>
          <div className="flex items-center gap-1.5 text-meta text-muted">
            <span
              className={`inline-block h-1.5 w-1.5 rounded-full ${
                conn.phase === "online"
                  ? "bg-success"
                  : conn.phase === "connecting"
                    ? "bg-warning animate-pulse"
                    : "bg-danger"
              }`}
            />
            {conn.phase === "online"
              ? t("common.online")
              : conn.phase === "connecting"
                ? t("common.connecting")
                : t("common.offline")}
          </div>
        </div>
        <div className="relative shrink-0">
          <Menu
            trigger={({ ref, onClick, "aria-expanded": expanded, "aria-haspopup": haspopup }) => (
              <IconButton
                ref={ref}
                onClick={onClick}
                aria-expanded={expanded}
                aria-haspopup={haspopup}
                label={t("chats.menu")}
              >
                <I.DotsIcon />
              </IconButton>
            )}
          >
            <Menu.Item onClick={() => setCreateOpen(true)}>
              <I.PlusIcon className="h-4 w-4" /> {t("group.createGroup")}
            </Menu.Item>
            <Menu.Item danger onClick={onLogout}>
              <I.LogoutIcon className="h-4 w-4" /> {t("common.signOut")}
            </Menu.Item>
          </Menu>
        </div>
      </header>

      <div className="relative border-b border-border p-3">
        <div className="relative">
          <span className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-muted">
            <I.SearchIcon className="h-4 w-4" />
          </span>
          <input
            ref={searchRef}
            value={searchQuery}
            onChange={(e) => chatsStore.set({ ...chatsStore.get(), searchQuery: e.target.value })}
            placeholder={t("chats.searchPlaceholder")}
            // The magnifier is a sibling span, not part of the input, so nothing
            // named this control before. Placeholder is not an accessible name.
            aria-label={t("chats.searchPlaceholder")}
            className="w-full rounded-full border border-border bg-bg py-2 pl-9 pr-3 text-body text-text outline-none placeholder:text-placeholder focus:border-accent"
          />
        </div>
        {searching && (
          <div className="absolute left-3 right-3 top-16 z-20 max-h-64 overflow-auto rounded-xl border border-border bg-elevated p-1 shadow-md">
            {search.length === 0 && !loading ? (
              <p className="px-3 py-2.5 text-body text-muted">{t("chats.noUsers")}</p>
            ) : (
              search.map((u) => (
                <button
                  key={u.id}
                  onClick={() => pickUser(u)}
                  className="flex w-full items-center gap-3 rounded-lg px-2 py-2 text-left hover:bg-bg active:bg-bg"
                >
                  <Avatar name={displayName(u)} online={u.presence?.online} size="sm" />
                  <div className="min-w-0">
                    <div className="truncate text-body text-text">{displayName(u)}</div>
                    <div className="truncate text-meta text-muted">@{u.username}</div>
                  </div>
                </button>
              ))
            )}
          </div>
        )}
      </div>

      {(items.length > 0 || foldersState.items.length > 0) && quickFilterOptions.length > 0 && (
        <div className="overflow-x-auto border-b border-border px-3 py-2">
          <Segmented
            label={t("chats.filterAll")}
            value={activeFolder?.id ?? activeFilter}
            onChange={(v) => {
              if (QUICK_FILTERS.some((f) => f.key === v)) {
                folders.setActive(undefined)
                setQuickFilter(v as QuickFilter)
              } else {
                // A custom folder is just another chip in the same row: it owns
                // the selection alone, so the transient quick filter resets.
                setQuickFilter("all")
                folders.setActive(v)
              }
            }}
            className="w-max"
            options={quickFilterOptions}
          />
        </div>
      )}

      <nav className="flex-1 overflow-y-auto">
        {loading && items.length === 0 && (
          <p className="px-4 py-6 text-body text-muted">{t("chats.loading")}</p>
        )}
        {error && items.length === 0 && (
          <p className="px-4 py-6 text-body text-danger">{error}</p>
        )}
        {!loading && !error && items.length === 0 && (
          <div className="px-4 py-6 text-body text-muted">{t("chats.empty")}</div>
        )}
        {searching && filtered.length === 0 && items.length > 0 && (
          <p className="px-4 py-6 text-body text-muted">{t("chats.noMatch", { q })}</p>
        )}
        {!searching && activeFolder !== undefined && folderFiltered.length === 0 && items.length > 0 && (
          <div className="px-4 py-6 text-body text-muted">{t("folders.empty")}</div>
        )}
        {!searching && quickFiltered.length === 0 && items.length > 0 && (
          <div className="px-4 py-6 text-body text-muted">{t("chats.filterEmpty")}</div>
        )}
        {renderRows(activeChats)}
        {!searching && archivedChats.length > 0 && (
          <div className="sticky top-0 z-10 bg-panel/95 px-4 pb-1 pt-3 text-meta font-semibold uppercase tracking-wide text-muted backdrop-blur">
            {t("chats.archived")}
          </div>
        )}
        {!searching && archivedChats.length > 0 && renderRows(archivedChats)}
      </nav>

      <footer className="flex border-t border-border">
        <button
          onClick={() => onNav("chat")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-body font-medium transition ${
            view === "chat" ? "text-accent" : "text-muted hover:text-text active:text-text"
          }`}
        >
          <I.ChatIcon className="h-5 w-5" />
          Chats
        </button>
        <button
          onClick={() => onNav("contacts")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-body font-medium transition ${
            view === "contacts" ? "text-accent" : "text-muted hover:text-text active:text-text"
          }`}
        >
          <I.ContactsIcon className="h-5 w-5" />
          Contacts
        </button>
        <button
          onClick={() => onNav("settings")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-body font-medium transition ${
            view === "settings" ? "text-accent" : "text-muted hover:text-text active:text-text"
          }`}
        >
          <I.GearIcon className="h-5 w-5" />
          Settings
        </button>
      </footer>
    </aside>
    </>
  )
}