import { useEffect, useRef, useState } from "react"
import type { User } from "@morse/shared"
import * as realtime from "../realtime"
import {
  chats,
  conversation,
  messagesStore,
  presenceStore,
  typingStore,
  useStore,
  ViewMessage,
} from "../stores"
import type { ChatItem } from "../stores"
import { Avatar } from "./Avatar"
import { displayName, fmtClock, fmtLastSeen, isSelf, msgText, uuid } from "./helpers"
import * as I from "./icons"

export function Conversation({
  chat,
  user,
  onBack,
  onOpenProfile,
}: {
  chat: ChatItem
  user: User
  onBack: () => void
  onOpenProfile: (peer: User) => void
}) {
  const { items, loading, loadingOlder, hasMore, error } = useStore(messagesStore)
  const { map: presenceMap } = useStore(presenceStore)
  const { map: typingMap } = useStore(typingStore)
  const peer = chat.peer
  const peerName = displayName(peer)
  const presence = peer ? presenceMap[peer.id] : undefined
  const peerTyping = peer ? typingMap[peer.id] === true : false

  const scrollRef = useRef<HTMLDivElement>(null)
  const stickRef = useRef(true)
  const itemEls = useRef(new Map<string, HTMLDivElement>())
  const [draft, setDraft] = useState("")
  const typingTimerRef = useRef<number | undefined>(undefined)

  // Load history whenever the active chat changes.
  useEffect(() => {
    stickRef.current = true
    conversation.open(chat.id, user.id).then(() => {
      const st = messagesStore.get()
      if (st.chatId === chat.id && st.watermark > 0n) {
        realtime.sendRead(chat.id, st.watermark)
        chats.reduceUnread(chat.id, st.watermark)
      }
    })
    return () => {
      if (typingTimerRef.current) window.clearTimeout(typingTimerRef.current)
      realtime.sendTyping(chat.id, false)
    }
  }, [chat.id, user.id])

  // Scroll to the newest message on open and whenever new content arrives
  // while the user is pinned to the bottom.
  useEffect(() => {
    const el = scrollRef.current
    if (!el || !stickRef.current) return
    el.scrollTop = el.scrollHeight
  }, [items.length, loading])

  function onScroll(): void {
    const el = scrollRef.current
    if (!el) return
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 120
    stickRef.current = nearBottom
    if (nearBottom) {
      const newest = items.reduce(
        (acc, i) => (i.msg.seq > acc ? i.msg.seq : acc),
        0n,
      )
      if (newest > 0n) {
        realtime.sendRead(chat.id, newest)
        chats.reduceUnread(chat.id, newest)
      }
    }
    if (el.scrollTop < 60 && hasMore && !loadingOlder && !loading) {
      const before = el.scrollHeight
      void conversation.loadOlder().then(() => {
        const next = scrollRef.current
        if (next) next.scrollTop += next.scrollHeight - before
      })
    }
  }

  function handleTyping(): void {
    realtime.sendTyping(chat.id, true)
    if (typingTimerRef.current) window.clearTimeout(typingTimerRef.current)
    typingTimerRef.current = window.setTimeout(() => {
      realtime.sendTyping(chat.id, false)
    }, 1800)
  }

  function send(): void {
    const text = draft.trim()
    if (!text) return
    const clientMessageId = uuid()
    conversation.enqueueLocal(text, clientMessageId, user.id)
    if (!realtime.sendText(chat.id, text, clientMessageId)) {
      conversation.markFailed(clientMessageId)
    }
    setDraft("")
    stickRef.current = true
    realtime.sendTyping(chat.id, false)
    if (typingTimerRef.current) window.clearTimeout(typingTimerRef.current)
  }

  function onRetry(clientMessageId: string): void {
    const st = messagesStore.get()
    const view = st.items.find(
      (i) => i.optimistic && i.msg.clientMessageId === clientMessageId,
    )
    if (!view) return
    conversation.removeLocal(clientMessageId)
    const text = msgText(view.msg)
    const fresh = uuid()
    conversation.enqueueLocal(text, fresh, user.id)
    if (!realtime.sendText(chat.id, text, fresh)) conversation.markFailed(fresh)
  }

  const headerPresence = peerTyping
    ? "typing…"
    : presence
      ? presence.online
        ? "online"
        : fmtLastSeen(presence.lastSeenAt)
      : peerName

  return (
    <section className="flex h-full min-w-0 flex-1 flex-col bg-bg">
      <header className="flex items-center gap-3 border-b border-border px-4 py-3">
        <button
          onClick={onBack}
          className="-ml-1 rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
          aria-label="Back to chats"
        >
          <I.BackIcon />
        </button>
        <button
          onClick={() => peer && onOpenProfile(peer)}
          className="flex min-w-0 items-center gap-3 rounded-lg p-1 text-left transition hover:bg-elevated/60"
          disabled={!peer}
          aria-label={`View ${peerName}'s profile`}
        >
          <Avatar name={peerName} online={presence?.online} size="sm" />
          <div className="min-w-0">
            <div className="truncate text-sm font-semibold text-text">{peerName}</div>
            <div className={`truncate text-xs ${peerTyping ? "text-teal" : "text-muted"}`}>
              {headerPresence}
            </div>
          </div>
        </button>
      </header>

      <div
        ref={scrollRef}
        onScroll={onScroll}
        className="flex-1 overflow-y-auto px-4 py-4"
        data-conversation-scroll
      >
        {loading && items.length === 0 && (
          <p className="py-8 text-center text-sm text-muted">Loading messages…</p>
        )}
        {error && items.length === 0 && <p className="py-8 text-center text-sm text-danger">{error}</p>}
        {!loading && items.length === 0 && !error && (
          <p className="py-8 text-center text-sm text-muted">No messages yet. Say hi!</p>
        )}
        {loadingOlder && <p className="py-2 text-center text-xs text-muted">Loading earlier…</p>}

        <ul className="flex flex-col gap-1.5">
          {items.map((view) => (
            <li key={view.msg.id}>
              <Bubble
                view={view}
                user={user}
                itemEls={itemEls}
                onRetry={onRetry}
              />
            </li>
          ))}
        </ul>
      </div>

      <footer className="border-t border-border px-4 py-3">
        <div className="flex items-end gap-2 rounded-2xl border border-border bg-panel px-3 py-2">
          <textarea
            rows={1}
            value={draft}
            onChange={(e) => {
              setDraft(e.target.value)
              handleTyping()
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.shiftKey) {
                e.preventDefault()
                send()
              }
            }}
            placeholder={`Message ${peerName}`}
            className="max-h-40 flex-1 resize-none bg-transparent py-1.5 text-sm text-text outline-none placeholder:text-muted/70"
          />
          <button
            onClick={send}
            disabled={!draft.trim()}
            className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-accent text-accent-ink transition hover:brightness-110 disabled:opacity-40"
            aria-label="Send"
          >
            <I.SendIcon className="h-4 w-4" />
          </button>
        </div>
      </footer>
    </section>
  )
}

function Bubble({
  view,
  user,
  itemEls,
  onRetry,
}: {
  view: ViewMessage
  user: User
  itemEls: React.MutableRefObject<Map<string, HTMLDivElement>>
  onRetry: (clientMessageId: string) => void
}) {
  const { msg, optimistic, sendStatus } = view
  const mine = isSelf(msg, user.id)
  const text = msgText(msg)
  const edited = msg.editedAt !== undefined && msg.editedAt > 0n
  const createdAt = msg.createdAt !== undefined ? new Date(Number(msg.createdAt)) : undefined

  return (
    <div
      ref={(el) => {
        if (el) itemEls.current.set(msg.id, el)
        else itemEls.current.delete(msg.id)
      }}
      className={`flex ${mine ? "justify-end" : "justify-start"}`}
    >
      <div
        className={`relative max-w-[75%] rounded-2xl px-3.5 py-2 ${
          mine
            ? "bg-accent text-accent-ink rounded-br-md"
            : "border border-border bg-panel text-text rounded-bl-md"
        } ${optimistic ? "opacity-70" : ""}`}
      >
        <p className="whitespace-pre-wrap break-words text-sm leading-snug">
          {text || (
            <span className={mine ? "text-accent-ink/70" : "text-muted italic"}>
              {msg.deletedAt !== undefined && msg.deletedAt > 0n
                ? "Message deleted"
                : "(unsupported content)"}
            </span>
          )}
        </p>
        <div
          className={`mt-1 flex items-center justify-end gap-1 text-[11px] ${
            mine ? "text-accent-ink/70" : "text-muted"
          }`}
        >
          {edited && <span>edited</span>}
          {createdAt && <span>{fmtClock(createdAt)}</span>}
          {mine && <StatusTicks view={view} />}
        </div>
        {sendStatus === "failed" && (
          <button
            onClick={() => onRetry(msg.clientMessageId)}
            className="absolute -bottom-6 right-0 flex items-center gap-1 rounded-md bg-danger/15 px-2 py-1 text-xs text-danger"
          >
            <I.RetryIcon className="h-3 w-3" /> Retry
          </button>
        )}
      </div>
    </div>
  )
}

function StatusTicks({ view }: { view: ViewMessage }) {
  if (view.optimistic && view.sendStatus === "sending") {
    return <span className="text-[13px] leading-none">◌</span>
  }
  if (view.optimistic && view.sendStatus === "failed") {
    return <span className="text-danger">!</span>
  }
  if (view.msg.seq === 0n) return null
  if (view.read) {
    return <I.DoubleCheckIcon className="h-3.5 w-3.5 text-teal" />
  }
  if (view.delivered) {
    return <I.DoubleCheckIcon className="h-3.5 w-3.5" />
  }
  return <I.CheckIcon className="h-3.5 w-3.5" />
}