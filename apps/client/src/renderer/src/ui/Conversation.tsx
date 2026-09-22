import { useEffect, useRef, useState } from "react"
import type { User } from "@morse/shared"
import { MediaKind } from "@morse/shared"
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
import {
  displayName,
  fmtBytes,
  fmtClock,
  fmtLastSeen,
  isSelf,
  msgExcerpt,
  msgMedia,
  msgText,
  QUICK_REACTIONS,
  recomputeReactions,
  uuid,
} from "./helpers"
import * as api from "../api"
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
  const fileRef = useRef<HTMLInputElement>(null)
  const [draft, setDraft] = useState("")
  const [uploading, setUploading] = useState<{ name: string; percent: number }>()
  const [uploadError, setUploadError] = useState<string>()
  const typingTimerRef = useRef<number | undefined>(undefined)
  const [replyingTo, setReplyingTo] = useState<ViewMessage>()
  const [editing, setEditing] = useState<ViewMessage>()
  const [draftBeforeEdit, setDraftBeforeEdit] = useState("")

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
    if (editing) {
      commitEdit(draft)
      return
    }
    const text = draft.trim()
    if (!text) return
    const clientMessageId = uuid()
    const replyToSeq =
      replyingTo && replyingTo.msg.seq > 0n ? replyingTo.msg.seq : undefined
    conversation.enqueueLocal(text, clientMessageId, user.id, replyToSeq)
    if (!realtime.sendText(chat.id, text, clientMessageId, replyToSeq)) {
      conversation.markFailed(clientMessageId)
    }
    setDraft("")
    setReplyingTo(undefined)
    stickRef.current = true
    realtime.sendTyping(chat.id, false)
    if (typingTimerRef.current) window.clearTimeout(typingTimerRef.current)
  }

  function startReply(view: ViewMessage): void {
    setReplyingTo(view)
  }

  function startEdit(view: ViewMessage): void {
    setDraftBeforeEdit(draft)
    setDraft(msgText(view.msg))
    setEditing(view)
    setReplyingTo(undefined)
  }

  function cancelEdit(): void {
    setDraft(draftBeforeEdit)
    setEditing(undefined)
  }

  function commitEdit(raw: string): void {
    if (!editing) return
    const text = raw.trim()
    if (!text) {
      cancelEdit()
      return
    }
    const media = msgMedia(editing.msg)
    if (media?.file) {
      realtime.editMediaCaption(chat.id, editing.msg.id, media.file.id, text)
    } else {
      realtime.editText(chat.id, editing.msg.id, text)
    }
    cancelEdit()
  }

  function doDelete(view: ViewMessage, forEveryone: boolean): void {
    realtime.deleteMessage(chat.id, view.msg.id, forEveryone)
  }

  function onReact(view: ViewMessage, emoji: string): void {
    const current = (view.msg.reactions ?? []).map((r) => ({
      emoji: r.emoji,
      count: Number(r.count),
      mine: Boolean(r.mine),
    }))
    const held = current.find((r) => r.mine)?.emoji
    const target = held === emoji ? undefined : emoji
    const next = recomputeReactions(current, held, target)
    conversation.rememberReaction(view.msg.id, target)
    conversation.reacted(view.msg.conversationId, view.msg.id, next)
    realtime.sendReact(view.msg.conversationId, view.msg.id, emoji, target === undefined)
  }

  async function copyText(view: ViewMessage): Promise<void> {
    const text = msgText(view.msg)
    if (!text) return
    try {
      await navigator.clipboard?.writeText(text)
    } catch {
      /* clipboard unavailable */
    }
  }

  function jumpTo(view: ViewMessage): void {
    itemEls.current.get(view.msg.id)?.scrollIntoView({ block: "center" })
  }

  function onRetry(clientMessageId: string): void {
    const st = messagesStore.get()
    const view = st.items.find(
      (i) => i.optimistic && i.msg.clientMessageId === clientMessageId,
    )
    if (!view) return
    conversation.removeLocal(clientMessageId)
    const fresh = uuid()
    const replyToSeq =
      view.msg.replyToSeq && view.msg.replyToSeq > 0n ? view.msg.replyToSeq : undefined
    if (view.sendStatus === "failed") {
      const media = msgMedia(view.msg)
      if (media?.file) {
        conversation.enqueueMedia(media.file, media.caption, fresh, user.id, replyToSeq)
        if (!realtime.sendMedia(chat.id, fresh, media.file, media.caption, replyToSeq)) {
          conversation.markFailed(fresh)
        }
        return
      }
    }
    const text = msgText(view.msg)
    conversation.enqueueLocal(text, fresh, user.id, replyToSeq)
    if (!realtime.sendText(chat.id, text, fresh, replyToSeq)) conversation.markFailed(fresh)
  }

  async function onFilePicked(e: React.ChangeEvent<HTMLInputElement>): Promise<void> {
    const file = e.target.files?.[0]
    e.target.value = ""
    if (!file) return
    const kind: api.UploadKind = file.type.startsWith("image/") ? "photo" : "file"
    setUploading({ name: file.name, percent: 0 })
    setUploadError(undefined)
    try {
      const f = await api.uploadFile(file, kind, (percent) =>
        setUploading({ name: file.name, percent }),
      )
      const clientMessageId = uuid()
      conversation.enqueueMedia(f, "", clientMessageId, user.id)
      if (!realtime.sendMedia(chat.id, clientMessageId, f)) {
        conversation.markFailed(clientMessageId)
      }
      stickRef.current = true
    } catch (err) {
      setUploadError(err instanceof Error ? err.message : "upload failed")
    } finally {
      setUploading(undefined)
    }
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
                peerName={peerName}
                items={items}
                itemEls={itemEls}
                onRetry={onRetry}
                onReply={startReply}
                onEdit={startEdit}
                onDelete={doDelete}
                onCopy={copyText}
                onJumpTo={jumpTo}
                onReact={onReact}
              />
            </li>
          ))}
        </ul>
      </div>

      <footer className="border-t border-border px-4 py-3">
        {(uploading || uploadError) && (
          <div className="mb-2 flex items-center gap-2 rounded-xl bg-panel px-3 py-1.5 text-xs">
            {uploading ? (
              <>
                <span className="shrink-0 animate-pulse">
                  Uploading {uploading.name}…
                </span>
                <div className="h-1 flex-1 overflow-hidden rounded-full bg-elevated">
                  <div
                    className="h-full bg-accent transition-[width]"
                    style={{ width: `${uploading.percent}%` }}
                  />
                </div>
              </>
            ) : (
              <span className="shrink-0 text-danger">Upload failed: {uploadError}</span>
            )}
          </div>
        )}
        {(replyingTo || editing) && (
          <div className="mb-2 flex items-center gap-2 rounded-xl bg-panel px-3 py-2 text-xs">
            {editing ? (
              <>
                <I.EditIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
                <span className="shrink-0 font-medium">Editing</span>
                <span className="truncate text-muted">{msgExcerpt(editing.msg)}</span>
                <button
                  onClick={cancelEdit}
                  className="ml-auto shrink-0 rounded p-0.5 text-muted transition hover:bg-elevated hover:text-text"
                  aria-label="Cancel edit"
                >
                  <I.CloseIcon className="h-3.5 w-3.5" />
                </button>
              </>
            ) : replyingTo ? (
              <>
                <I.ReplyIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
                <span className="shrink-0 font-medium">
                  Replying to {replyingTo.msg.senderId === user.id ? "yourself" : peerName}
                </span>
                <span className="truncate text-muted">· {msgExcerpt(replyingTo.msg)}</span>
                <button
                  onClick={() => setReplyingTo(undefined)}
                  className="ml-auto shrink-0 rounded p-0.5 text-muted transition hover:bg-elevated hover:text-text"
                  aria-label="Cancel reply"
                >
                  <I.CloseIcon className="h-3.5 w-3.5" />
                </button>
              </>
            ) : null}
          </div>
        )}
        <div className="flex items-end gap-2 rounded-2xl border border-border bg-panel px-3 py-2">
          <input
            ref={fileRef}
            type="file"
            className="hidden"
            onChange={(e) => void onFilePicked(e)}
          />
          <button
            onClick={() => fileRef.current?.click()}
            disabled={!!uploading}
            className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text disabled:opacity-40"
            aria-label="Attach photo or file"
          >
            <I.PaperclipIcon className="h-4.5 w-4.5" />
          </button>
          <textarea
            rows={1}
            value={draft}
            onChange={(e) => {
              setDraft(e.target.value)
              handleTyping()
            }}
            onKeyDown={(e) => {
              if (e.key === "Escape") {
                if (editing) {
                  e.preventDefault()
                  cancelEdit()
                } else if (replyingTo) {
                  e.preventDefault()
                  setReplyingTo(undefined)
                }
                return
              }
              if (e.key === "Enter" && !e.shiftKey) {
                e.preventDefault()
                send()
              }
            }}
            placeholder={editing ? "Edit message" : `Message ${peerName}`}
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
  peerName,
  items,
  itemEls,
  onRetry,
  onReply,
  onEdit,
  onDelete,
  onCopy,
  onJumpTo,
  onReact,
}: {
  view: ViewMessage
  user: User
  peerName: string
  items: ViewMessage[]
  itemEls: React.MutableRefObject<Map<string, HTMLDivElement>>
  onRetry: (clientMessageId: string) => void
  onReply: (view: ViewMessage) => void
  onEdit: (view: ViewMessage) => void
  onDelete: (view: ViewMessage, forEveryone: boolean) => void
  onCopy: (view: ViewMessage) => void
  onJumpTo: (view: ViewMessage) => void
  onReact: (view: ViewMessage, emoji: string) => void
}) {
  const { msg, optimistic, sendStatus } = view
  const mine = isSelf(msg, user.id)
  const deleted = msg.deletedAt !== undefined && msg.deletedAt > 0n
  const text = msgText(msg)
  const media = msgMedia(msg)
  const edited = msg.editedAt !== undefined && msg.editedAt > 0n
  const createdAt = msg.createdAt !== undefined ? new Date(Number(msg.createdAt)) : undefined
  const [hovered, setHovered] = useState(false)
  const [deleteArmed, setDeleteArmed] = useState(false)
  const [reactOpen, setReactOpen] = useState(false)
  const reactions = msg.reactions ?? []
  const target =
    msg.replyToSeq && msg.replyToSeq > 0n
      ? items.find((i) => i.msg.seq === msg.replyToSeq)
      : undefined

  return (
    <div
      ref={(el) => {
        if (el) itemEls.current.set(msg.id, el)
        else itemEls.current.delete(msg.id)
      }}
      className={`flex ${mine ? "justify-end" : "justify-start"}`}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => {
        setHovered(false)
        setDeleteArmed(false)
        setReactOpen(false)
      }}
    >
      <div className={`flex max-w-[75%] flex-col gap-1 ${mine ? "items-end" : "items-start"}`}>
        {deleteArmed ? (
          <div
            className="flex items-center gap-1 rounded-lg border border-border bg-panel px-2 py-1 text-xs"
            onClick={(e) => e.stopPropagation()}
          >
            <button
              onClick={() => {
                onDelete(view, false)
                setDeleteArmed(false)
              }}
              className="rounded px-2 py-0.5 transition hover:bg-elevated"
            >
              For me
            </button>
            {mine && (
              <button
                onClick={() => {
                  onDelete(view, true)
                  setDeleteArmed(false)
                }}
                className="rounded px-2 py-0.5 text-danger transition hover:bg-danger/15"
              >
                For everyone
              </button>
            )}
            <button
              onClick={() => setDeleteArmed(false)}
              className="rounded p-0.5 text-muted transition hover:bg-elevated hover:text-text"
              aria-label="Cancel delete"
            >
              <I.CloseIcon className="h-3.5 w-3.5" />
            </button>
          </div>
        ) : reactOpen ? (
          <div
            className="flex items-center gap-1 rounded-full border border-border bg-panel px-1.5 py-1 shadow-lg"
            onClick={(e) => e.stopPropagation()}
          >
            {QUICK_REACTIONS.map((em) => (
              <button
                key={em}
                onClick={() => {
                  onReact(view, em)
                  setReactOpen(false)
                }}
                className="rounded-full p-0.5 text-lg transition hover:scale-110 hover:bg-elevated"
                aria-label={`React ${em}`}
              >
                {em}
              </button>
            ))}
          </div>
        ) : hovered ? (
          <div className="flex items-center gap-0.5 text-muted">
            {!optimistic && !deleted && (
              <>
                <button
                  onClick={() => setReactOpen(true)}
                  className="rounded-md p-1.5 transition hover:bg-elevated hover:text-text"
                  aria-label="React"
                  title="React"
                >
                  <I.SmileIcon className="h-3.5 w-3.5" />
                </button>
                <button
                  onClick={() => onReply(view)}
                  className="rounded-md p-1.5 transition hover:bg-elevated hover:text-text"
                  aria-label="Reply"
                  title="Reply"
                >
                  <I.ReplyIcon className="h-3.5 w-3.5" />
                </button>
              </>
            )}
            {text && (
              <button
                onClick={() => void onCopy(view)}
                className="rounded-md p-1.5 transition hover:bg-elevated hover:text-text"
                aria-label="Copy text"
                title="Copy"
              >
                <I.CopyIcon className="h-3.5 w-3.5" />
              </button>
            )}
            {mine && !optimistic && !deleted && (
              <button
                onClick={() => onEdit(view)}
                className="rounded-md p-1.5 transition hover:bg-elevated hover:text-text"
                aria-label="Edit"
                title="Edit"
              >
                <I.EditIcon className="h-3.5 w-3.5" />
              </button>
            )}
            {!optimistic && (
              <button
                onClick={() => setDeleteArmed(true)}
                className="rounded-md p-1.5 transition hover:bg-danger/15 hover:text-danger"
                aria-label="Delete"
                title="Delete"
              >
                <I.TrashIcon className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
        ) : null}
        <div
          className={`relative max-w-full rounded-2xl px-3.5 py-2 ${
            mine
              ? "bg-accent text-accent-ink rounded-br-md"
              : "border border-border bg-panel text-text rounded-bl-md"
          } ${optimistic ? "opacity-70" : ""}`}
        >
          {target && !deleted && (
            <button
              onClick={() => onJumpTo(target)}
              className="mb-1 block max-w-full border-l-2 border-current/40 pl-2 text-left transition hover:opacity-80"
              aria-label="Jump to replied message"
            >
              <div className="text-[11px] font-semibold">
                {target.msg.senderId === user.id ? "You" : peerName}
              </div>
              <div className="truncate text-xs opacity-80">{msgExcerpt(target.msg)}</div>
            </button>
          )}
          <BubbleContent msg={msg} text={text} media={media} mine={mine} />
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
        {reactions.length > 0 && (
          <div className={`flex max-w-full flex-wrap gap-1 ${mine ? "justify-end" : "justify-start"}`}>
            {reactions.map((r) => (
              <button
                key={r.emoji}
                onClick={() => onReact(view, r.emoji)}
                className={`flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs transition ${
                  r.mine
                    ? "border-accent bg-accent/10 text-accent"
                    : "border-border bg-panel text-text hover:bg-elevated"
                }`}
                aria-label={`Reaction ${r.emoji}`}
                title={`${r.emoji} × ${r.count}`}
              >
                <span>{r.emoji}</span>
                {Number(r.count) > 1 && <span>{Number(r.count)}</span>}
              </button>
            ))}
          </div>
        )}
      </div>
    </div>
  )
}

function BubbleContent({
  msg,
  text,
  media,
  mine,
}: {
  msg: ViewMessage["msg"]
  text: string
  media: ReturnType<typeof msgMedia>
  mine: boolean
}) {
  if (media && !(msg.deletedAt !== undefined && msg.deletedAt > 0n)) {
    const photo = media.file?.kind === MediaKind.PHOTO
    return (
      <div className="flex flex-col gap-1">
        {photo && media.file ? (
          <MediaImage fileId={media.file.id} alt={media.file.name || "photo"} />
        ) : (
          <div className="flex items-center gap-2 pr-2 text-sm">
            <I.PaperclipIcon className="h-4 w-4 shrink-0" />
            <div className="min-w-0">
              <div className="truncate font-medium">{media.file?.name ?? "file"}</div>
              <div className="text-xs opacity-70">
                {fmtBytes(media.file?.size ?? 0n)}
              </div>
            </div>
          </div>
        )}
        {media.caption && (
          <p className="whitespace-pre-wrap break-words text-sm leading-snug">{media.caption}</p>
        )}
      </div>
    )
  }
  return (
    <p className="whitespace-pre-wrap break-words text-sm leading-snug">
      {text || (
        <span className={mine ? "text-accent-ink/70" : "text-muted italic"}>
          {msg.deletedAt !== undefined && msg.deletedAt > 0n
            ? "Message deleted"
            : "(unsupported content)"}
        </span>
      )}
    </p>
  )
}

function MediaImage({ fileId, alt }: { fileId: string; alt: string }) {
  const [url, setUrl] = useState<string>()

  useEffect(() => {
    let alive = true
    api
      .fileBlobUrl(fileId)
      .then((u) => {
        if (alive) setUrl(u)
      })
      .catch(() => {
        /* thumbnail unavailable */
      })
    return () => {
      alive = false
    }
  }, [fileId])

  if (!url) {
    return <div className="h-44 w-60 animate-pulse rounded-xl bg-elevated" />
  }
  return (
    <img
      src={url}
      alt={alt}
      className="max-h-64 w-full min-w-40 rounded-xl object-cover"
      draggable={false}
    />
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