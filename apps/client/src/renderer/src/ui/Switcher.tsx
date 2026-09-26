import { useEffect, useMemo, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { chatsStore, useStore, type ChatItem } from "../stores"
import i18n from "../i18n"
import { displayName, msgExcerpt } from "./helpers"
import { Avatar } from "./Avatar"

// Saved Messages is peerless, so its localized label is the only name it has.
function chatName(chat: Pick<ChatItem, "kind" | "title" | "peer">): string {
  if (chat.kind === "saved") return i18n.t("chats.savedMessages")
  return chat.title ?? displayName(chat.peer)
}

/**
 * Command-palette style chat switcher (Cmd/Ctrl+K). Lists non-archived chats,
 * filters live as you type, and opens on Enter. Arrow keys move the highlight.
 * Everything here is UI-only; selection is delegated to the Shell.
 */
export function Switcher({ onPick, onClose }: { onPick: (id: string) => void; onClose: () => void }) {
  const { t } = useTranslation()
  const { items } = useStore(chatsStore)
  const [query, setQuery] = useState("")
  const [highlight, setHighlight] = useState(0)
  const inputRef = useRef<HTMLInputElement>(null)

  const matches = useMemo(() => {
    const q = query.trim().toLowerCase()
    const all = items.filter((c) => !c.isArchived)
    if (!q) return all
    return all.filter((c) => `${chatName(c)} ${c.peer?.username ?? ""}`.toLowerCase().includes(q))
  }, [items, query])

  useEffect(() => {
    inputRef.current?.focus()
  }, [])

  useEffect(() => setHighlight(0), [query])

  function pick(id?: string): void {
    if (id) onPick(id)
    onClose()
  }

  function onKeyDown(e: React.KeyboardEvent): void {
    if (e.key === "Escape") {
      e.preventDefault()
      onClose()
    } else if (e.key === "ArrowDown") {
      e.preventDefault()
      setHighlight((h) => Math.min(h + 1, matches.length - 1))
    } else if (e.key === "ArrowUp") {
      e.preventDefault()
      setHighlight((h) => Math.max(h - 1, 0))
    } else if (e.key === "Enter") {
      e.preventDefault()
      pick(matches[highlight]?.id ?? matches[0]?.id)
    }
  }

  return (
    <div
      className="absolute inset-0 z-40 flex items-start justify-center bg-black/40 pt-24 backdrop-blur-sm"
      onClick={() => onClose()}
    >
      <div
        className="w-96 overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl"
        onClick={(e) => e.stopPropagation()}
        onKeyDown={onKeyDown}
        role="dialog"
        aria-label={t("switcher.placeholder")}
      >
        <div className="border-b border-border px-4 py-3">
          <input
            ref={inputRef}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={t("switcher.placeholder")}
            aria-label={t("switcher.placeholder")}
            className="w-full bg-transparent text-sm text-text outline-none placeholder:text-muted/60"
          />
        </div>
        <div className="max-h-80 overflow-y-auto py-1">
          {matches.length === 0 ? (
            <p className="px-4 py-3 text-sm text-muted">{t("switcher.empty")}</p>
          ) : (
            matches.map((chat, i) => {
              const name = chatName(chat)
              const active = i === highlight
              return (
                <button
                  key={chat.id}
                  onMouseEnter={() => setHighlight(i)}
                  onClick={() => pick(chat.id)}
                  className={`flex w-full items-center gap-3 px-4 py-2.5 text-left ${
                    active ? "bg-elevated" : ""
                  }`}
                  aria-selected={active}
                  role="option"
                >
                  <Avatar name={name} size="sm" />
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm text-text">{name}</div>
                    {chat.lastMessage && (
                      <div className="truncate text-xs text-muted">{msgExcerpt(chat.lastMessage)}</div>
                    )}
                  </div>
                  {Number(chat.unreadCount) > 0 && (
                    <span className="flex h-5 min-w-5 items-center justify-center rounded-full bg-accent px-1.5 text-[11px] font-semibold text-accent-ink">
                      {Number(chat.unreadCount) > 99 ? "99+" : Number(chat.unreadCount)}
                    </span>
                  )}
                </button>
              )
            })
          )}
        </div>
      </div>
    </div>
  )
}