import { useEffect, useRef, useState } from "react"
import type { User } from "@morse/shared"
import { chats, chatsStore, connStore, presenceStore, typingStore, useStore } from "../stores"
import * as realtime from "../realtime"
import { displayName, fmtChatTime, msgText } from "./helpers"
import { useAvatarUrl } from "../hooks"
import { Avatar } from "./Avatar"
import * as I from "./icons"
import type { ChatItem } from "../stores"

function chatLastTime(chat: ChatItem): Date | undefined {
  if (chat.lastMessageAt) return chat.lastMessageAt
  if (chat.lastMessage && chat.lastMessage.createdAt !== undefined)
    return new Date(Number(chat.lastMessage.createdAt))
  return undefined
}

export function ChatList({
  activeId,
  user,
  view,
  onSelect,
  onNav,
  onLogout,
  onSettings,
}: {
  activeId?: string
  user: User
  view: "chat" | "contacts" | "settings"
  onSelect: (id: string) => void
  onNav: (view: "chat" | "contacts" | "settings") => void
  onLogout: () => void
  onSettings: () => void
}) {
  const { items, loading, error, search, searchQuery } = useStore(chatsStore)
  const { map: presenceMap } = useStore(presenceStore)
  const { map: typingMap } = useStore(typingStore)
  const conn = useStore(connStore)
  const selfAvatar = useAvatarUrl(user.avatarFileId)
  const [menuOpen, setMenuOpen] = useState(false)
  const [searchDebounced, setSearchDebounced] = useState("")
  const debounceRef = useRef<number | undefined>(undefined)

  const searching = searchQuery !== ""

  useEffect(() => {
    if (debounceRef.current) window.clearTimeout(debounceRef.current)
    debounceRef.current = window.setTimeout(() => {
      setSearchDebounced(searchQuery)
      if (searchQuery.trim()) void chats.search(searchQuery.trim())
      else chats.clearSearch()
    }, 250)
    return () => window.clearTimeout(debounceRef.current)
  }, [searchQuery])

  function pickUser(u: User): void {
    setSearchDebounced("")
    void chats.startDirect(u.id).then((dto) => {
      if (dto) {
        realtime.subscribePresence([dto.peer?.id ?? u.id])
        onSelect(dto.id)
      }
    })
  }

  return (
    <aside className="flex h-full w-full flex-col border-r border-border bg-panel">
      <header className="flex items-center gap-2 border-b border-border px-4 py-3">
        <Avatar name={displayName(user)} src={selfAvatar} online={false} size="sm" />
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-semibold text-text">{displayName(user)}</div>
          <div className="flex items-center gap-1.5 text-xs text-muted">
            <span
              className={`inline-block h-1.5 w-1.5 rounded-full ${
                conn.phase === "online"
                  ? "bg-emerald-500"
                  : conn.phase === "connecting"
                    ? "bg-amber-400 animate-pulse"
                    : "bg-danger"
              }`}
            />
            {conn.phase === "online" ? "online" : conn.phase === "connecting" ? "connecting" : "offline"}
          </div>
        </div>
        <button
          onClick={() => setMenuOpen((v) => !v)}
          className="rounded-lg p-2 text-muted transition hover:bg-elevated hover:text-text"
          aria-label="Menu"
        >
          <I.DotsIcon />
        </button>
        {menuOpen && (
          <div className="absolute right-3 top-14 z-30 min-w-44 rounded-xl border border-border bg-elevated p-1 shadow-xl">
            <button
              onClick={() => {
                setMenuOpen(false)
                onSettings()
              }}
              className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-sm text-text hover:bg-bg"
            >
              <I.EditIcon className="h-4 w-4" /> Profile & settings
            </button>
            <button
              onClick={onLogout}
              className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-sm text-danger hover:bg-bg"
            >
              <I.LogoutIcon className="h-4 w-4" /> Sign out
            </button>
          </div>
        )}
      </header>

      <div className="relative border-b border-border p-3">
        <div className="relative">
          <span className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-muted">
            <I.SearchIcon className="h-4 w-4" />
          </span>
          <input
            value={searchQuery}
            onChange={(e) => chatsStore.set({ ...chatsStore.get(), searchQuery: e.target.value })}
            placeholder="Search users"
            className="w-full rounded-full border border-border bg-bg py-2 pl-9 pr-3 text-sm text-text outline-none placeholder:text-muted/60 focus:border-accent"
          />
        </div>
        {searching && (
          <div className="absolute left-3 right-3 top-16 z-20 max-h-64 overflow-auto rounded-xl border border-border bg-elevated p-1 shadow-xl">
            {search.length === 0 && !loading ? (
              <p className="px-3 py-2.5 text-sm text-muted">No users found</p>
            ) : (
              search.map((u) => (
                <button
                  key={u.id}
                  onClick={() => pickUser(u)}
                  className="flex w-full items-center gap-3 rounded-lg px-2 py-2 text-left hover:bg-bg"
                >
                  <Avatar name={displayName(u)} online={u.presence?.online} size="sm" />
                  <div className="min-w-0">
                    <div className="truncate text-sm text-text">{displayName(u)}</div>
                    <div className="truncate text-xs text-muted">@{u.username}</div>
                  </div>
                </button>
              ))
            )}
          </div>
        )}
      </div>

      <nav className="flex-1 overflow-y-auto">
        {loading && items.length === 0 && (
          <p className="px-4 py-6 text-sm text-muted">Loading chats…</p>
        )}
        {error && items.length === 0 && (
          <p className="px-4 py-6 text-sm text-danger">{error}</p>
        )}
        {!loading && !error && items.length === 0 && (
          <div className="px-4 py-6 text-sm text-muted">
            No chats yet. Search for someone to start a conversation.
          </div>
        )}
        {items.map((chat) => {
          const peer = chat.peer
          const name = chat.title ?? displayName(peer)
          const preview = chat.lastMessage ? msgText(chat.lastMessage) : "No messages"
          const typingNow = chat.peer ? typingMap[chat.peer.id] === true : false
          const online = peer ? presenceMap[peer.id]?.online : undefined
          const unread = Number(chat.unreadCount)
          const active = chat.id === activeId
          return (
            <button
              key={chat.id}
              onClick={() => onSelect(chat.id)}
              className={`flex w-full items-center gap-3 border-b border-border/60 px-4 py-3 text-left transition ${
                active ? "bg-elevated" : "hover:bg-elevated/60"
              }`}
            >
              <Avatar name={name} online={online} />
              <div className="min-w-0 flex-1">
                <div className="flex items-baseline justify-between gap-2">
                  <span className="truncate text-sm font-medium text-text">{name}</span>
                  <span className="shrink-0 text-xs text-muted">
                    {fmtChatTime(chatLastTime(chat))}
                  </span>
                </div>
                <div className="mt-0.5 flex items-center justify-between gap-2">
                  {typingNow ? (
                    <span className="truncate text-xs text-teal">typing…</span>
                  ) : (
                    <span className="truncate text-xs text-muted">{preview}</span>
                  )}
                  {unread > 0 && (
                    <span className="flex h-5 min-w-5 shrink-0 items-center justify-center rounded-full bg-accent px-1.5 text-[11px] font-semibold text-accent-ink">
                      {unread > 99 ? "99+" : unread}
                    </span>
                  )}
                </div>
              </div>
            </button>
          )
        })}
      </nav>

      <footer className="flex border-t border-border">
        <button
          onClick={() => onNav("chat")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-sm font-medium transition ${
            view === "chat" ? "text-accent" : "text-muted hover:text-text"
          }`}
        >
          <I.ChatIcon className="h-5 w-5" />
          Chats
        </button>
        <button
          onClick={() => onNav("contacts")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-sm font-medium transition ${
            view === "contacts" ? "text-accent" : "text-muted hover:text-text"
          }`}
        >
          <I.ContactsIcon className="h-5 w-5" />
          Contacts
        </button>
        <button
          onClick={() => onNav("settings")}
          className={`flex flex-1 items-center justify-center gap-2 py-3 text-sm font-medium transition ${
            view === "settings" ? "text-accent" : "text-muted hover:text-text"
          }`}
        >
          <I.GearIcon className="h-5 w-5" />
          Settings
        </button>
      </footer>
    </aside>
  )
}