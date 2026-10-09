import { useCallback, useEffect, useRef, useState } from "react"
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
import { Button, IconButton, Menu, Segmented, useDismissOnOutside } from "./primitives"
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
  const [rowMenuOpen, setRowMenuOpen] = useState(false)
  const [muteOpen, setMuteOpen] = useState(false)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const draftPreview = chat.draft?.trim()
  // Saved Messages is a system chat: it is always pinned to the top, has no
  // peer to mute and must never be archived or deleted by accident, so its
  // per-chat actions are hidden entirely.
  const isSaved = chat.kind === "saved"
  const rootRef = useRef<HTMLDivElement>(null)

  // Long-press opens the same action bar on touch. Without it, and without the
  // per-row ⋯ button below, `hover` never fires on a phone and mute, pin,
  // archive and delete are simply unreachable there.
  const holdTimerRef = useRef<number | undefined>(undefined)
  const holdStartRef = useRef<{ x: number; y: number } | undefined>(undefined)
  const suppressClickRef = useRef(false)

  const cancelHold = useCallback(() => {
    if (holdTimerRef.current !== undefined) {
      window.clearTimeout(holdTimerRef.current)
      holdTimerRef.current = undefined
    }
    holdStartRef.current = undefined
  }, [])

  const closeBar = useCallback(() => {
    setRowMenuOpen(false)
    setMuteOpen(false)
    setDeleteOpen(false)
  }, [])

  // The bar opens by hover on a pointer device and by tap or long-press on a
  // touch one, and only the touch path needs 44px targets. `rowMenuOpen` is
  // precisely that signal: long-press is mouse-gated above and the ⋯ trigger is
  // `md:hidden`, so it cannot be set from a mouse.
  const barSize = rowMenuOpen ? "lg" : "sm"

  useEffect(() => cancelHold, [cancelHold])
  // Scoped to the row, so a press anywhere else — another chat, the composer —
  // dismisses the open bar. The ⋯ press itself is inside the row and does not.
  useDismissOnOutside(rootRef, rowMenuOpen, closeBar)

  function onPointerDown(e: React.PointerEvent<HTMLDivElement>): void {
    cancelHold()
    // Mouse and pen already have hover; long-press would only fire alongside a
    // click and fight it.
    if (isSaved || e.pointerType === "mouse") return
    holdStartRef.current = { x: e.clientX, y: e.clientY }
    holdTimerRef.current = window.setTimeout(() => {
      holdTimerRef.current = undefined
      holdStartRef.current = undefined
      navigator.vibrate?.(12)
      setRowMenuOpen(true)
      // The finger stays down and its release still produces a click, which
      // would otherwise select the chat underneath the bar that just opened.
      suppressClickRef.current = true
    }, 500)
  }

  function onPointerMove(e: React.PointerEvent<HTMLDivElement>): void {
    const start = holdStartRef.current
    if (!start) return
    // Past the slop radius this is a scroll, not a long press.
    if (Math.hypot(e.clientX - start.x, e.clientY - start.y) > 12) cancelHold()
  }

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
      ref={rootRef}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => {
        setHovered(false)
        // A bar opened by tap outlives the pointer leaving the row, so only the
        // hover-only popovers are torn down here.
        setMuteOpen(false)
        setDeleteOpen(false)
      }}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={cancelHold}
      onPointerCancel={cancelHold}
      onClick={() => {
        if (suppressClickRef.current) {
          suppressClickRef.current = false
          return
        }
        onSelect(chat.id)
      }}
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

      {/* Touch entry point. Hover never fires on a phone, so without this the
          bar below is unreachable there. Hidden at md and up, where the hover
          bar already covers it and a third affordance would be noise. */}
      {!isSaved && (
        <IconButton
          onClick={() => {
            if (rowMenuOpen) closeBar()
            else setRowMenuOpen(true)
          }}
          // The row's own onClick selects the chat. Stopping the click in the
          // capture phase is the only place that works from inside a nested
          // button without also having to suppress the following row click.
          onClickCapture={(e) => e.stopPropagation()}
          label={t("chats.rowActions")}
          // `lg` is the 44px target. This button only exists on narrow, where
          // there is no hover bar to lean on, so it has to be thumb-sized.
          size="lg"
          className="shrink-0 md:hidden"
        >
          <I.DotsIcon />
        </IconButton>
      )}

      {(hovered || rowMenuOpen) && !isSaved && (
        // `right-20` on narrow clears the 44px ⋯ trigger, which ends 16px in
        // from the row's `px-4` edge and so occupies 16–60px. At `right-2` the
        // bar sat on top of its own trigger at a higher z-index and the only
        // way out was an outside press. From `md` up the trigger is `md:hidden`
        // and nothing has to be avoided, so the bar returns to the edge.
        <div
          className="absolute right-20 top-1/2 z-20 flex -translate-y-1/2 items-center gap-0.5 rounded-lg border border-border bg-elevated p-0.5 shadow-sm md:right-2"
          onClick={(e) => e.stopPropagation()}
        >
          <IconButton
            onClick={() => {
              chats.pin(chat.id, !chat.isPinned)
              // Applied immediately, so there is nothing left for the bar to
              // offer. Left open on a touch device it would sit on top of the
              // row's own controls until the user happened to tap elsewhere.
              closeBar()
            }}
            label={chat.isPinned ? t("chats.unpinChat") : t("chats.pinChat")}
            size={barSize}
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
                closeBar()
              } else {
                setMuteOpen((v) => !v)
              }
            }}
            label={muted ? t("chats.unmuteChat") : t("chats.muteChat")}
            size={barSize}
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
            size={barSize}
            variant="danger"
            title={t("chats.deleteChat")}
          >
            <I.TrashIcon className="h-3.5 w-3.5" />
          </IconButton>
          <IconButton
            onClick={() => {
              chats.archive(chat.id, !chat.isArchived)
              closeBar()
            }}
            label={chat.isArchived ? t("chats.unarchiveChat") : t("chats.archiveChat")}
            size={barSize}
            title={chat.isArchived ? t("chats.unarchiveChat") : t("chats.archiveChat")}
            className={chat.isArchived ? "text-accent" : ""}
          >
            <I.ArchiveIcon className="h-3.5 w-3.5" />
          </IconButton>
        </div>
      )}

      {deleteOpen && (
        <div
          className="absolute right-2 top-full z-30 w-56 max-w-[calc(100vw-1rem)] rounded-card border border-border bg-elevated p-2.5 shadow-md"
          onClick={(e) => e.stopPropagation()}
        >
          <p className="text-meta font-semibold text-text">{t("chats.deleteChatConfirm")}</p>
          <p className="mt-1 text-micro leading-snug text-muted">{t("chats.deleteChatWarning")}</p>
          <div className="mt-2.5 flex justify-end gap-1.5">
            <Button size={barSize} variant="ghost" onClick={closeBar}>
              {t("chats.cancel")}
            </Button>
            <Button size={barSize} variant="dangerSolid" onClick={() => void confirmDelete()} disabled={deleting}>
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
                closeBar()
              }}
              className={`flex w-full items-center rounded-lg px-3 text-left text-meta text-text transition hover:bg-bg active:bg-bg ${
                rowMenuOpen ? "min-h-11" : "py-1.5"
              }`}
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
  onOpenSearch,
  focusToken,
}: {
  activeId?: string
  user: User
  view: "chat" | "contacts" | "settings"
  onSelect: (id: string) => void
  onNav: (view: "chat" | "contacts" | "settings") => void
  onLogout: () => void
  onOpenSearch: () => void
  focusToken?: number
}) {
  const { items, loading, error, search, searchQuery, searching } = useStore(chatsStore)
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

  // Whether the dropdown should exist at all. Deliberately not named
  // `searching`: that is the store's in-flight flag, and a local of the same
  // name shadowing it is what let the dropdown show "No users found" while a
  // request was still running.
  const hasQuery = searchQuery !== ""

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
      {/* calc for the same reason as the conversation header: this is a
          top-of-viewport pane on a phone, so it has to clear the notch, and
          `py-3` would compete with a `pt-safe` class for padding-top. */}
      <header className="flex items-center gap-2 border-b border-border px-4 pb-3 pt-[calc(0.75rem+env(safe-area-inset-top,0px))]">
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
        {/* The only entry point to the ⌘K palette and global message search on
            the web build: on desktop the main process owns that shortcut, and
            without window.bloom there is no listener at all. Additive, so the
            desktop path is unchanged and both converge on the same state. */}
        <IconButton onClick={onOpenSearch} label={t("chats.searchMessages")} className="shrink-0">
          <I.SearchIcon />
        </IconButton>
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
        {hasQuery && (
          <div className="absolute left-3 right-3 top-16 z-20 max-h-64 overflow-auto rounded-xl border border-border bg-elevated p-1 shadow-md">
            {/* The pending row is keyed on the search's own in-flight flag, not
                the chat list's `loading`, which is normally false here — the old
                gate therefore flashed "No users found" mid-request. It renders
                above the results rather than replacing them, because a
                superseded query's hits are still worth seeing while the newer
                one lands. */}
            {searching && (
              <p className="px-3 py-2.5 text-body text-muted">{t("chats.searchingUsers")}</p>
            )}
            {!searching && search.length === 0 && (
              <p className="px-3 py-2.5 text-body text-muted">{t("chats.noUsers")}</p>
            )}
            {search.map((u) => (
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
            ))}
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
        {hasQuery && filtered.length === 0 && items.length > 0 && (
          <p className="px-4 py-6 text-body text-muted">{t("chats.noMatch", { q })}</p>
        )}
        {!hasQuery && activeFolder !== undefined && folderFiltered.length === 0 && items.length > 0 && (
          <div className="px-4 py-6 text-body text-muted">{t("folders.empty")}</div>
        )}
        {!hasQuery && quickFiltered.length === 0 && items.length > 0 && (
          <div className="px-4 py-6 text-body text-muted">{t("chats.filterEmpty")}</div>
        )}
        {renderRows(activeChats)}
        {!hasQuery && archivedChats.length > 0 && (
          <div className="sticky top-0 z-10 bg-panel/95 px-4 pb-1 pt-3 text-meta font-semibold uppercase tracking-wide text-muted backdrop-blur">
            {t("chats.archived")}
          </div>
        )}
        {!hasQuery && archivedChats.length > 0 && renderRows(archivedChats)}
      </nav>

      <footer className="flex border-t border-border pb-safe">
        <button
          onClick={() => onNav("chat")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-body font-medium transition ${
            view === "chat" ? "text-accent" : "text-muted hover:text-text active:text-text"
          }`}
        >
          <I.ChatIcon className="h-5 w-5" />
          {t("chats.navChats")}
        </button>
        <button
          onClick={() => onNav("contacts")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-body font-medium transition ${
            view === "contacts" ? "text-accent" : "text-muted hover:text-text active:text-text"
          }`}
        >
          <I.ContactsIcon className="h-5 w-5" />
          {t("chats.navContacts")}
        </button>
        <button
          onClick={() => onNav("settings")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-body font-medium transition ${
            view === "settings" ? "text-accent" : "text-muted hover:text-text active:text-text"
          }`}
        >
          <I.GearIcon className="h-5 w-5" />
          {t("chats.navSettings")}
        </button>
      </footer>
    </aside>
    </>
  )
}