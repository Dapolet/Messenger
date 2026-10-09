import { useEffect, useId, useMemo, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { chatsStore, jump, useStore, type ChatItem } from "../stores"
import type { Message } from "@bloom/shared"
import i18n from "../i18n"
import * as api from "../api"
import { displayName, fmtChatTime, msgExcerpt } from "./helpers"
import { Avatar } from "./Avatar"
import { useFocusTrap, Scrim } from "./primitives"

// Saved Messages is peerless, so its localized label is the only name it has.
function chatName(chat: Pick<ChatItem, "kind" | "title" | "peer">): string {
  if (chat.kind === "saved") return i18n.t("chats.savedMessages")
  return chat.title ?? displayName(chat.peer)
}

interface MessageHit {
  msg: Message
  chatId: string
  chatName: string
}

/**
 * Debounce for the message query.
 *
 * The palette queries a membership-gated full-text index on every keystroke
 * otherwise, which is a round trip per character. 220ms is short enough to feel
 * live while typing and long enough that a normal word is one request.
 */
const SEARCH_DEBOUNCE_MS = 220

/** Stable DOM id for a result row, so aria-activedescendant can point at it. */
function optionId(i: number): string {
  return `switcher-opt-${i}`
}

/**
 * Command-palette style chat switcher (Cmd/Ctrl+K). Lists non-archived chats,
 * filters live as you type, and opens on Enter. Arrow keys move the highlight.
 * Everything here is UI-only; selection is delegated to the Shell.
 *
 * Past a short threshold the palette also queries full-text message search, so
 * one box finds both a chat by name and a message by its words — including
 * attachment filenames, which the server indexes. Message hits carry their own
 * conversation id and seq, so picking one opens the chat and scrolls to it.
 */
export function Switcher({
  onPick,
  onPickMessage,
  onClose,
}: {
  onPick: (id: string) => void
  onPickMessage: (chatId: string, seq: bigint) => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const { items } = useStore(chatsStore)
  const [query, setQuery] = useState("")
  const [highlight, setHighlight] = useState(0)
  const [hits, setHits] = useState<MessageHit[]>([])
  const [searching, setSearching] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)
  const cardRef = useRef<HTMLDivElement>(null)
  const inputId = useId()
  const listId = `${inputId}-list`
  // The palette is modal: Tab used to walk straight out of it and into the chat
  // list behind, which is still mounted and still focusable.
  useFocusTrap(cardRef, true)

  const q = query.trim()
  const matches = useMemo(() => {
    const needle = q.toLowerCase()
    const all = items.filter((c) => !c.isArchived)
    if (!needle) return all
    return all.filter((c) => `${chatName(c)} ${c.peer?.username ?? ""}`.toLowerCase().includes(needle))
  }, [items, q])

  // Only message-search once the query is too long to be a chat name, and never
  // while the user is still typing a word: below the threshold the chat list
  // alone is the better answer and the request is pure latency.
  const searchMessages = q.length >= 3

  useEffect(() => {
    if (!searchMessages) {
      setHits([])
      setSearching(false)
      return
    }
    let alive = true
    setSearching(true)
    const timer = window.setTimeout(() => {
      void api
        .globalSearch(q)
        .then((messages) => {
          if (!alive) return
          const byId = new Map(items.map((c) => [c.id, c]))
          setHits(
            messages
              .filter((m) => m.conversationId)
              .map((msg) => {
                const chat = byId.get(msg.conversationId)
                return {
                  msg,
                  chatId: msg.conversationId,
                  // A hit in an archived chat still has to be labelled, so fall
                  // back to the id rather than rendering a blank row.
                  chatName: chat ? chatName(chat) : msg.conversationId.slice(0, 8),
                }
              }),
          )
        })
        .catch(() => {
          if (alive) setHits([])
        })
        .finally(() => {
          if (alive) setSearching(false)
        })
    }, SEARCH_DEBOUNCE_MS)
    return () => {
      alive = false
      window.clearTimeout(timer)
    }
  }, [q, searchMessages, items])

  useEffect(() => {
    inputRef.current?.focus()
  }, [])

  useEffect(() => setHighlight(0), [query, hits.length])

  const total = matches.length + hits.length

  function pickChat(id?: string): void {
    if (id) onPick(id)
    onClose()
  }

  function pickHit(hit?: MessageHit): void {
    if (!hit) return
    // The jump is requested before the chat is switched so the conversation
    // finds the request waiting for it the moment it mounts.
    jump.request(hit.chatId, hit.msg.seq)
    onPickMessage(hit.chatId, hit.msg.seq)
    onClose()
  }

  function onKeyDown(e: React.KeyboardEvent): void {
    if (e.key === "Escape") {
      e.preventDefault()
      onClose()
      return
    }
    if (e.key === "ArrowDown") {
      e.preventDefault()
      setHighlight((h) => Math.min(h + 1, total - 1))
      return
    }
    if (e.key === "ArrowUp") {
      e.preventDefault()
      setHighlight((h) => Math.max(h - 1, 0))
      return
    }
    if (e.key === "Enter") {
      e.preventDefault()
      // Chats come first so the common case — typing a name — needs no arrow
      // keys; message hits are reachable by arrowing past the chat list.
      if (highlight < matches.length) {
        pickChat(matches[highlight]?.id ?? matches[0]?.id)
        return
      }
      pickHit(hits[highlight - matches.length] ?? hits[0])
    }
  }

  return (
    <Scrim onClose={onClose} className="items-start bg-black/40 pt-16 backdrop-blur-sm md:pt-24">
      <div
        ref={cardRef}
        className="w-[min(24rem,calc(100vw-2rem))] overflow-hidden rounded-dialog border border-border bg-panel shadow-lg"
        onMouseDown={(e) => e.stopPropagation()}
        onKeyDown={onKeyDown}
        role="dialog"
        aria-modal="true"
        aria-label={t("switcher.placeholder")}
      >
        <div className="border-b border-border px-4 py-3">
          <input
            ref={inputRef}
            id={inputId}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={t("switcher.placeholder")}
            aria-label={t("switcher.placeholder")}
            // Combobox, not a bare text field: the list below is its popup, and
            // the highlighted row is announced through aria-activedescendant
            // rather than by moving DOM focus -- which is what lets the caret
            // stay in the field while arrowing through results.
            role="combobox"
            aria-expanded="true"
            aria-controls={listId}
            aria-autocomplete="list"
            aria-activedescendant={total > 0 ? optionId(highlight) : undefined}
            className="w-full bg-transparent text-body text-text outline-none placeholder:text-placeholder"
          />
        </div>
        <div id={listId} role="listbox" aria-label={t("switcher.placeholder")} className="max-h-80 overflow-y-auto py-1">
          {matches.length === 0 && hits.length === 0 ? (
            <p className="px-4 py-3 text-body text-muted">
              {searching ? t("switcher.searching") : t("switcher.empty")}
            </p>
          ) : (
            <>
              {matches.map((chat, i) => {
                const name = chatName(chat)
                const active = i === highlight
                return (
                  <button
                    key={chat.id}
                    onMouseEnter={() => setHighlight(i)}
                    onClick={() => pickChat(chat.id)}
                    className={`flex w-full items-center gap-3 px-4 py-2.5 text-left ${
                      active ? "bg-elevated" : ""
                    }`}
                    id={optionId(i)}
                    aria-selected={active}
                    role="option"
                  >
                    <Avatar name={name} size="sm" />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-body text-text">{name}</div>
                      {chat.lastMessage && (
                        <div className="truncate text-meta text-muted">{msgExcerpt(chat.lastMessage)}</div>
                      )}
                    </div>
                    {Number(chat.unreadCount) > 0 && (
                      <span className="flex h-5 min-w-5 items-center justify-center rounded-full bg-accent px-1.5 text-micro font-semibold text-accent-ink">
                        {Number(chat.unreadCount) > 99 ? "99+" : Number(chat.unreadCount)}
                      </span>
                    )}
                  </button>
                )
              })}
              {hits.length > 0 && (
                <>
                  <div className="px-4 pb-1 pt-2 text-micro font-semibold uppercase tracking-wide text-muted">
                    {t("switcher.messages")}
                  </div>
                  {hits.map((hit, i) => {
                    const index = matches.length + i
                    const active = index === highlight
                    return (
                      <button
                        key={hit.msg.id}
                        onMouseEnter={() => setHighlight(index)}
                        onClick={() => pickHit(hit)}
                        className={`flex w-full flex-col gap-0.5 px-4 py-2 text-left ${
                          active ? "bg-elevated" : ""
                        }`}
                        id={optionId(index)}
                        aria-selected={active}
                        role="option"
                      >
                        <span className="truncate text-body text-text">{msgExcerpt(hit.msg)}</span>
                        <span className="truncate text-meta text-muted">
                          {hit.chatName} · {fmtChatTime(new Date(Number(hit.msg.createdAt)))}
                        </span>
                      </button>
                    )
                  })}
                </>
              )}
            </>
          )}
        </div>
      </div>
    </Scrim>
  )
}
