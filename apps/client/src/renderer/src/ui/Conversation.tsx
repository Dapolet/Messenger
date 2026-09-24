import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react"
import { createPortal } from "react-dom"
import { useVirtualizer } from "@tanstack/react-virtual"
import { useTranslation } from "react-i18next"
import type { User, File as FileShape } from "@morse/shared"
import { MediaKind } from "@morse/shared"
import * as realtime from "../realtime"
import {
  chats,
  chatsStore,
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
import * as cache from "../offline"
import { parseMarkdown, segmentize, TextSegment } from "./markdown"
import type { TextEntityInput } from "../morse"
import { uploadAttachment } from "./media"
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
  const { items, loading, loadingOlder, hasMore, error, pinned } = useStore(messagesStore)
  const { map: presenceMap } = useStore(presenceStore)
  const { map: typingMap } = useStore(typingStore)
  const { t } = useTranslation()
  const peer = chat.peer
  const peerName = displayName(peer)
  const presence = peer ? presenceMap[peer.id] : undefined
  const peerTyping = peer ? typingMap[peer.id] === true : false

  const scrollRef = useRef<HTMLDivElement>(null)
  const stickRef = useRef(true)
  const itemEls = useRef(new Map<string, HTMLDivElement>())
  const fileRef = useRef<HTMLInputElement>(null)
  const [draft, setDraft] = useState(() => chat.draft ?? "")
  const [uploading, setUploading] = useState<{
    name: string
    percent: number
    stage: "upload" | "thumbnail"
    cancel: () => void
  }>()
  const [uploadError, setUploadError] = useState<string>()
  const [galleryIndex, setGalleryIndex] = useState<number>()
  const [dragOver, setDragOver] = useState(false)
  const typingTimerRef = useRef<number | undefined>(undefined)
  const draftTimerRef = useRef<number | undefined>(undefined)
  const draftRef = useRef(draft)
  draftRef.current = draft
  const [replyingTo, setReplyingTo] = useState<ViewMessage>()
  const [editing, setEditing] = useState<ViewMessage>()
  const [draftBeforeEdit, setDraftBeforeEdit] = useState("")
  const [fwdSource, setFwdSource] = useState<ViewMessage>()
  const [highlightId, setHighlightId] = useState<string>()
  // How far into the history the user had read when this conversation opened.
  // Frozen per-open so the unread divider marks the pre-open boundary, not the
  // live read cursor.
  const [unreadBoundary] = useState(() => chat.readSeq)

  function persistDraft(text: string): void {
    chats.patchDraft(chat.id, text)
    void api.saveChatDraft(chat.id, text).catch(() => {
      /* draft is best-effort; the server value stays authoritative */
    })
  }

  function scheduleDraftSave(text: string): void {
    if (draftTimerRef.current) window.clearTimeout(draftTimerRef.current)
    draftTimerRef.current = window.setTimeout(() => {
      draftTimerRef.current = undefined
      persistDraft(text)
    }, 600)
  }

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
      // Flush any un-sent draft so the chat list keeps the last keystrokes.
      if (draftTimerRef.current) {
        window.clearTimeout(draftTimerRef.current)
        if (draftRef.current !== (chat.draft ?? "")) {
          void api.saveChatDraft(chat.id, draftRef.current).catch(() => {})
        }
      }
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
      const first = rowsRef.current.find((r) => r.type === "msg")
      const anchorId = first?.type === "msg" ? first.view.msg.id : undefined
      void conversation.loadOlder().then(() => {
        // Virtual prepend anchoring: keep the row that used to be first pinned
        // to the top of the viewport instead of adjusting scrollTop deltas.
        const index = rowsRef.current.findIndex(
          (r) => r.type === "msg" && r.view.msg.id === anchorId,
        )
        if (index >= 0) virtualizer.scrollToIndex(index, { align: "start" })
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
    const entities = parseMarkdown(text, (username) => resolveMention(username))
    conversation.enqueueLocal(text, clientMessageId, user.id, replyToSeq, entities)
    if (!realtime.sendText(chat.id, text, clientMessageId, replyToSeq, entities)) {
      conversation.markFailed(clientMessageId)
    }
    setDraft("")
    persistDraft("")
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
      realtime.editText(chat.id, editing.msg.id, text, parseMarkdown(text, resolveMention))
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

  /** Maps an @username to a known user id (self or a chat peer). */
  function resolveMention(username: string): string | undefined {
    if (user.username === username) return user.id
    return chatsStore
      .get()
      .items.map((i) => i.peer)
      .find((p) => p?.username === username)?.id
  }

  function startForward(view: ViewMessage): void {
    if (!optimistic(view)) setFwdSource(view)
  }

  function optimistic(view: ViewMessage): boolean {
    return Boolean(view.optimistic)
  }

  function doForward(target: ChatItem): void {
    const source = fwdSource
    setFwdSource(undefined)
    if (!source || source.optimistic) return
    const src = source.msg
    const cmid = uuid()
    if (target.id === chat.id) {
      conversation.enqueueForward(src, cmid, user.id, src.conversationId)
    } else {
      void cache.enqueueOutbox({
        clientMessageId: cmid,
        chatId: target.id,
        kind: "forward",
        text: msgText(src),
        sourceChatId: src.conversationId,
        sourceMessageId: src.id,
        createdAt: BigInt(Date.now()),
      })
    }
    if (!realtime.sendForward(target.id, cmid, src.conversationId, src.id)) {
      if (target.id === chat.id) conversation.markFailed(cmid)
    }
  }

  function onTogglePin(view: ViewMessage): void {
    const pinIt = pinned?.id !== view.msg.id
    void api
      .setMessagePin(chat.id, view.msg.id, pinIt)
      .then((message) => conversation.setPinned(message))
      .catch(() => {
        /* the socket broadcast reconciles real state */
      })
  }

  function flashHighlight(id: string): void {
    setHighlightId(undefined)
    window.requestAnimationFrame(() => setHighlightId(id))
    window.setTimeout(() => {
      setHighlightId((cur) => (cur === id ? undefined : cur))
    }, 2000)
  }

  /** Scrolls a message into view by its virtual row index (mounts it if
   * outside the rendered window) and flashes a highlight ring on it. */
  function scrollToMessage(id: string, align: "start" | "center" = "center"): void {
    const index = rowsRef.current.findIndex((r) => r.type === "msg" && r.view.msg.id === id)
    if (index >= 0) {
      virtualizer.scrollToIndex(index, { align })
      flashHighlight(id)
    }
  }

  function jumpToPinned(): void {
    const target = pinned
    if (!target) return
    const loaded = rowsRef.current.some((r) => r.type === "msg" && r.view.msg.id === target.id)
    if (loaded) {
      scrollToMessage(target.id, "center")
      return
    }
    if (target.seq > 0n) {
      // The pinned message predates the loaded window — reopen around it.
      void conversation.openAt(chat.id, user.id, target.seq).then(() => {
        window.requestAnimationFrame(() => scrollToMessage(target.id, "center"))
      })
    }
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
    scrollToMessage(view.msg.id, "center")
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

  async function uploadAndSend(file: File): Promise<void> {
    if (!file) return
    const controller = new AbortController()
    setUploading({ name: file.name, percent: 0, stage: "upload", cancel: () => controller.abort() })
    setUploadError(undefined)
    try {
      const f = await uploadAttachment(file, (p) =>
        setUploading({ name: file.name, percent: p.percent, stage: p.stage, cancel: () => controller.abort() }),
        controller.signal,
      )
      const clientMessageId = uuid()
      conversation.enqueueMedia(f, "", clientMessageId, user.id)
      if (!realtime.sendMedia(chat.id, clientMessageId, f)) {
        conversation.markFailed(clientMessageId)
      }
      stickRef.current = true
    } catch (err) {
      if (err instanceof Error && err.message === "cancelled") return
      setUploadError(err instanceof Error ? err.message : "upload failed")
    } finally {
      setUploading(undefined)
    }
  }

  async function onFilePicked(e: React.ChangeEvent<HTMLInputElement>): Promise<void> {
    const file = e.target.files?.[0]
    e.target.value = ""
    if (!file) return
    await uploadAndSend(file)
  }

  const headerPresence = peerTyping
    ? t("chats.typing")
    : presence
      ? presence.online
        ? t("common.online")
        : fmtLastSeen(presence.lastSeenAt)
      : peerName

  // First message newer than the pre-open read boundary — the unread divider
  // sits directly above it.
  const unreadIndex = items.findIndex((i) => i.msg.seq > 0n && i.msg.seq > unreadBoundary)
  const rows = buildRows(items, unreadIndex)
  const rowsRef = useRef(rows)
  rowsRef.current = rows

  // Virtualized message list: each row is either the unread divider or a
  // message. Dynamic measurement keeps scrollHeight exact so jumping/scrolling
  // behave like the pre-virtualization flow.
  const virtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => 64,
    overscan: 8,
    getItemKey: (index) => {
      const row = rows[index]
      if (!row) return index
      return row.type === "divider" ? "divider" : row.view.msg.id
    },
  })
  const virtualItems = virtualizer.getVirtualItems()
  const pinnedDeleted = pinned && pinned.deletedAt !== undefined && pinned.deletedAt > 0n
  const forwardTargets = chatsStore.get().items.filter((c) => !c.isArchived)
  const fwdName = fwdSource ? (fwdSource.msg.senderId === user.id ? t("common.you") : peerName) : ""

  // Every visible photo in thread order — the lightbox walks this list.
  const photos = useMemo(() => {
    const list: { msg: ViewMessage["msg"]; file: FileShape }[] = []
    for (const view of items) {
      const media = msgMedia(view.msg)
      if (
        media?.file &&
        media.file.kind === MediaKind.PHOTO &&
        view.sendStatus !== "failed" &&
        !(view.msg.deletedAt !== undefined && view.msg.deletedAt > 0n)
      ) {
        list.push({ msg: view.msg, file: media.file })
      }
    }
    return list
  }, [items])

  function openGalleryFor(fileId: string): void {
    const i = photos.findIndex((p) => p.file.id === fileId)
    if (i >= 0) setGalleryIndex(i)
  }

  return (
    <section
      className="relative flex h-full min-w-0 flex-1 flex-col bg-bg"
      onDragOver={(e) => {
        if (e.dataTransfer?.types.includes("Files")) e.preventDefault()
      }}
      onDragEnter={(e) => {
        if (e.dataTransfer?.types.includes("Files")) setDragOver(true)
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node)) setDragOver(false)
      }}
      onDrop={(e) => {
        e.preventDefault()
        setDragOver(false)
        const file = e.dataTransfer?.files?.[0]
        if (file) void uploadAndSend(file)
      }}
    >
      {dragOver && (
        <div className="pointer-events-none absolute inset-2 z-30 flex items-center justify-center rounded-2xl border-2 border-dashed border-accent bg-bg/70 backdrop-blur-sm">
          <p className="text-sm font-medium text-accent">{t("conv.dropToSend")}</p>
        </div>
      )}
      <header className="flex items-center gap-3 border-b border-border px-4 py-3">
        <button
          onClick={onBack}
          className="-ml-1 rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
          aria-label={t("common.backToChats")}
        >
          <I.BackIcon />
        </button>
        <button
          onClick={() => peer && onOpenProfile(peer)}
          className="flex min-w-0 items-center gap-3 rounded-lg p-1 text-left transition hover:bg-elevated/60"
          disabled={!peer}
          aria-label={t("conv.viewProfile", { name: peerName })}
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
          <p className="py-8 text-center text-sm text-muted">{t("conv.loading")}</p>
        )}
        {error && items.length === 0 && <p className="py-8 text-center text-sm text-danger">{error}</p>}
        {!loading && items.length === 0 && !error && (
          <p className="py-8 text-center text-sm text-muted">{t("conv.empty")}</p>
        )}
        {loadingOlder && <p className="py-2 text-center text-xs text-muted">{t("conv.loadingOlder")}</p>}

        {pinned && !pinnedDeleted && (
          <button
            type="button"
            onClick={jumpToPinned}
            className="mb-3 flex w-full items-center gap-2 rounded-xl border border-border bg-panel px-3 py-2 text-left transition hover:bg-elevated"
            data-pinned-banner
            aria-label={t("conv.jumpToMessage")}
          >
            <I.PinIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
            <div className="min-w-0 flex-1">
              <div className="text-[10px] font-semibold uppercase tracking-wider text-accent">
                {t("conv.pinned")}
              </div>
              <div className="truncate text-xs text-muted">
                {pinned.senderId === user.id ? t("common.you") : peerName}: {msgExcerpt(pinned)}
              </div>
            </div>
            <I.ChevronRightIcon className="h-3.5 w-3.5 shrink-0 text-muted" />
          </button>
        )}

        <ul className="relative w-full" style={{ height: `${virtualizer.getTotalSize()}px` }}>
          {virtualItems.map((vi) => {
            const row = rows[vi.index]
            if (!row) return null
            if (row.type === "divider") {
              return (
                <li
                  key="divider"
                  data-index={vi.index}
                  ref={virtualizer.measureElement}
                  className="absolute left-0 top-0 w-full"
                  style={{ transform: `translateY(${vi.start}px)` }}
                >
                  <div data-unread-divider>
                    <div className="my-2 flex items-center gap-3 text-[11px] font-semibold uppercase tracking-wider text-accent">
                      <span className="h-px flex-1 bg-border" />
                      {t("conv.newMessages")}
                      <span className="h-px flex-1 bg-border" />
                    </div>
                  </div>
                </li>
              )
            }
            return (
              <li
                key={row.view.msg.id}
                data-index={vi.index}
                ref={virtualizer.measureElement}
                className="absolute left-0 top-0 w-full"
                style={{ transform: `translateY(${vi.start}px)` }}
              >
                <Bubble
                  view={row.view}
                  user={user}
                  peerName={peerName}
                  items={items}
                  itemEls={itemEls}
                  pinned={pinned && !pinnedDeleted ? pinned : undefined}
                  highlighted={row.view.msg.id === highlightId}
                  onRetry={onRetry}
                  onReply={startReply}
                  onEdit={startEdit}
                  onDelete={doDelete}
                  onCopy={copyText}
                  onJumpTo={jumpTo}
                  onReact={onReact}
                  onForward={startForward}
                  onTogglePin={onTogglePin}
                  onOpenPhoto={openGalleryFor}
                />
              </li>
            )
          })}
        </ul>
      </div>

      <footer className="border-t border-border px-4 py-3">
        {(uploading || uploadError) && (
          <div className="mb-2 flex items-center gap-2 rounded-xl bg-panel px-3 py-1.5 text-xs">
            {uploading ? (
              <>
                <span className="shrink-0 animate-pulse">
                  {uploading.stage === "thumbnail"
                    ? t("conv.uploadingThumb")
                    : t("conv.uploading", { name: uploading.name })}
                </span>
                <div className="h-1 flex-1 overflow-hidden rounded-full bg-elevated">
                  <div
                    className="h-full bg-accent transition-[width]"
                    style={{ width: `${uploading.percent}%` }}
                  />
                </div>
                {uploading.cancel && (
                  <button
                    onClick={uploading.cancel}
                    className="shrink-0 rounded p-0.5 text-muted transition hover:bg-elevated hover:text-text"
                    aria-label={t("conv.cancelUpload")}
                  >
                    <I.CloseIcon className="h-3.5 w-3.5" />
                  </button>
                )}
              </>
            ) : (
              <span className="shrink-0 text-danger">
                {t("conv.uploadFailed", { error: uploadError })}
              </span>
            )}
          </div>
        )}
        {(replyingTo || editing) && (
          <div className="mb-2 flex items-center gap-2 rounded-xl bg-panel px-3 py-2 text-xs">
            {editing ? (
              <>
                <I.EditIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
                <span className="shrink-0 font-medium">{t("conv.editing")}</span>
                <span className="truncate text-muted">{msgExcerpt(editing.msg)}</span>
                <button
                  onClick={cancelEdit}
                  className="ml-auto shrink-0 rounded p-0.5 text-muted transition hover:bg-elevated hover:text-text"
                  aria-label={t("conv.cancelEdit")}
                >
                  <I.CloseIcon className="h-3.5 w-3.5" />
                </button>
              </>
            ) : replyingTo ? (
              <>
                <I.ReplyIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
                <span className="shrink-0 font-medium">
                  {t("conv.replyingToPeer", {
                    name: replyingTo.msg.senderId === user.id ? t("common.you") : peerName,
                  })}
                </span>
                <span className="truncate text-muted">· {msgExcerpt(replyingTo.msg)}</span>
                <button
                  onClick={() => setReplyingTo(undefined)}
                  className="ml-auto shrink-0 rounded p-0.5 text-muted transition hover:bg-elevated hover:text-text"
                  aria-label={t("conv.cancelReply")}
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
            aria-label={t("conv.attach")}
          >
            <I.PaperclipIcon className="h-4.5 w-4.5" />
          </button>
          <textarea
            rows={1}
            value={draft}
            onChange={(e) => {
              const next = e.target.value
              setDraft(next)
              if (!editing) scheduleDraftSave(next)
              handleTyping()
            }}
            onPaste={(e) => {
              const file = e.clipboardData?.files?.[0]
              if (file) {
                e.preventDefault()
                void uploadAndSend(file)
              }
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
            placeholder={editing ? t("conv.editPlaceholder") : t("conv.messagePlaceholder", { name: peerName })}
            className="max-h-40 flex-1 resize-none bg-transparent py-1.5 text-sm text-text outline-none placeholder:text-muted/70"
          />
          <button
            onClick={send}
            disabled={!draft.trim()}
            className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-accent text-accent-ink transition hover:brightness-110 disabled:opacity-40"
            aria-label={t("common.send")}
          >
            <I.SendIcon className="h-4 w-4" />
          </button>
        </div>
      </footer>

      {galleryIndex !== undefined && (
        <PhotoGallery
          photos={photos}
          startIndex={galleryIndex}
          peerName={peerName}
          isMine={(msg) => isSelf(msg, user.id)}
          onNavigate={setGalleryIndex}
          onClose={() => setGalleryIndex(undefined)}
        />
      )}

      {fwdSource && (
        <div
          className="fixed inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
          onClick={() => setFwdSource(undefined)}
          data-forward-picker
        >
          <div
            className="w-full max-w-sm overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl"
            onClick={(e) => e.stopPropagation()}
          >
            <header className="flex items-center justify-between gap-3 border-b border-border px-4 py-3">
              <div className="min-w-0">
                <h3 className="text-sm font-semibold text-text">{t("conv.forwardTo")}</h3>
                {fwdName && <div className="truncate text-xs text-muted">{`${fwdName}: ${msgExcerpt(fwdSource.msg)}`}</div>}
              </div>
              <button
                onClick={() => setFwdSource(undefined)}
                className="shrink-0 rounded-md p-1 text-muted transition hover:bg-elevated hover:text-text"
                aria-label={t("common.close")}
              >
                <I.CloseIcon className="h-4 w-4" />
              </button>
            </header>
            <ul className="max-h-80 overflow-y-auto py-1">
              {forwardTargets.map((c) => (
                <li key={c.id}>
                  <button
                    onClick={() => doForward(c)}
                    className="flex w-full items-center gap-3 px-4 py-2 text-left transition hover:bg-elevated"
                  >
                    <Avatar name={displayName(c.peer)} size="sm" />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-sm text-text">{displayName(c.peer)}</div>
                      {c.lastMessage && (
                        <div className="truncate text-xs text-muted">{msgExcerpt(c.lastMessage)}</div>
                      )}
                    </div>
                  </button>
                </li>
              ))}
              {forwardTargets.length === 0 && (
                <li className="px-4 py-6 text-center text-sm text-muted">{t("chats.empty")}</li>
              )}
            </ul>
          </div>
        </div>
      )}
    </section>
  )
}

function Bubble({
  view,
  user,
  peerName,
  items,
  itemEls,
  pinned,
  highlighted,
  onRetry,
  onReply,
  onEdit,
  onDelete,
  onCopy,
  onJumpTo,
  onReact,
  onForward,
  onTogglePin,
  onOpenPhoto,
}: {
  view: ViewMessage
  user: User
  peerName: string
  items: ViewMessage[]
  itemEls: React.MutableRefObject<Map<string, HTMLDivElement>>
  pinned?: ViewMessage["msg"]
  highlighted: boolean
  onRetry: (clientMessageId: string) => void
  onReply: (view: ViewMessage) => void
  onEdit: (view: ViewMessage) => void
  onDelete: (view: ViewMessage, forEveryone: boolean) => void
  onCopy: (view: ViewMessage) => void
  onJumpTo: (view: ViewMessage) => void
  onReact: (view: ViewMessage, emoji: string) => void
  onForward: (view: ViewMessage) => void
  onTogglePin: (view: ViewMessage) => void
  onOpenPhoto: (fileId: string) => void
}) {
  const { msg, optimistic, sendStatus } = view
  const { t } = useTranslation()
  const mine = isSelf(msg, user.id)
  const deleted = msg.deletedAt !== undefined && msg.deletedAt > 0n
  const text = msgText(msg)
  const media = msgMedia(msg)
  const edited = msg.editedAt !== undefined && msg.editedAt > 0n
  const forwardedFrom = msg.forwardedFrom
  const isPinned = pinned?.id === msg.id
  const createdAt = msg.createdAt !== undefined ? new Date(Number(msg.createdAt)) : undefined
  const [ctx, setCtx] = useState<{ x: number; y: number } | null>(null)
  const longPress = useRef<{ t: number; x: number; y: number } | null>(null)
  const reactions = msg.reactions ?? []
  const target =
    msg.replyToSeq && msg.replyToSeq > 0n
      ? items.find((i) => i.msg.seq === msg.replyToSeq)
      : undefined

  const openCtx = useCallback((x: number, y: number) => setCtx({ x, y }), [])
  const clearLongPress = useCallback(() => {
    if (longPress.current) {
      window.clearTimeout(longPress.current.t)
      longPress.current = null
    }
  }, [])

  // Right-click opens the menu at the cursor.
  const handleCtx = useCallback(
    (e: React.MouseEvent) => {
      e.preventDefault()
      clearLongPress()
      setCtx({ x: e.clientX, y: e.clientY })
    },
    [clearLongPress],
  )

  // Touch long-press (hold) opens the menu at the finger; scrolling or moving
  // the finger before the delay cancels it so the list keeps working.
  const lpStart = useRef<{ x: number; y: number } | null>(null)
  const handlePointerDown = useCallback(
    (e: React.PointerEvent) => {
      if (e.pointerType !== "touch") return
      const x = e.clientX
      const y = e.clientY
      lpStart.current = { x, y }
      longPress.current = {
        t: window.setTimeout(() => {
          longPress.current = null
          lpStart.current = null
          navigator.vibrate?.(12)
          setCtx({ x, y })
        }, 500),
        x,
        y,
      }
    },
    [],
  )
  const cancelLongPress = useCallback(() => {
    lpStart.current = null
    clearLongPress()
  }, [clearLongPress])
  const handlePointerMove = useCallback(
    (e: React.PointerEvent) => {
      const s = lpStart.current
      if (s && Math.hypot(e.clientX - s.x, e.clientY - s.y) > 12) cancelLongPress()
    },
    [cancelLongPress],
  )

  useEffect(() => cancelLongPress, [cancelLongPress])

  // Dismiss the menu on Escape, an outside press, or any list scroll.
  useEffect(() => {
    if (!ctx) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setCtx(null)
    }
    const onDown = (e: PointerEvent) => {
      if (!(e.target as Element | null)?.closest?.("[data-ctxmenu]")) setCtx(null)
    }
    const onScroll = () => setCtx(null)
    window.addEventListener("keydown", onKey, true)
    window.addEventListener("pointerdown", onDown, true)
    window.addEventListener("scroll", onScroll, true)
    return () => {
      window.removeEventListener("keydown", onKey, true)
      window.removeEventListener("pointerdown", onDown, true)
      window.removeEventListener("scroll", onScroll, true)
    }
  }, [ctx])

  const rows: (MessageMenuRow | { separator: true })[] = []
  if (!optimistic && !deleted) {
    rows.push(
      { label: t("conv.replyBtn"), icon: <I.ReplyIcon className="h-4 w-4" />, onClick: () => onReply(view) },
      { label: t("conv.forwardBtn"), icon: <I.ForwardIcon className="h-4 w-4" />, onClick: () => onForward(view) },
    )
    if (mine) rows.push({ label: t("conv.editBtn"), icon: <I.EditIcon className="h-4 w-4" />, onClick: () => onEdit(view) })
    rows.push({
      label: isPinned ? t("conv.unpinBtn") : t("conv.pinBtn"),
      icon: <I.PinIcon className="h-4 w-4" />,
      onClick: () => onTogglePin(view),
      accent: isPinned,
    })
  }
  if (text && !optimistic && !deleted) {
    rows.push({ label: t("conv.copyBtn"), icon: <I.CopyIcon className="h-4 w-4" />, onClick: () => void onCopy(view) })
  }
  if (sendStatus === "failed") {
    rows.push({ label: t("conv.retry"), icon: <I.RetryIcon className="h-4 w-4" />, onClick: () => onRetry(msg.clientMessageId) })
  }
  if (!optimistic) {
    rows.push({ separator: true } as const)
    rows.push({ label: t("conv.forMe"), icon: <I.TrashIcon className="h-4 w-4" />, onClick: () => onDelete(view, false), danger: true })
    if (mine && !deleted) {
      rows.push({ label: t("conv.forEveryone"), icon: <I.TrashIcon className="h-4 w-4" />, onClick: () => onDelete(view, true), danger: true })
    }
  }

  return (
    <div
      ref={(el) => {
        if (el) itemEls.current.set(msg.id, el)
        else itemEls.current.delete(msg.id)
      }}
      className={`flex rounded-xl transition-shadow ${mine ? "justify-end" : "justify-start"} ${
        highlighted ? "shadow-[0_0_0_2px_var(--color-accent)]" : ""
      }`}
      onContextMenu={handleCtx}
      onPointerDown={handlePointerDown}
      onPointerMove={handlePointerMove}
      onPointerUp={cancelLongPress}
      onPointerCancel={cancelLongPress}
    >
      <div className={`flex max-w-[75%] flex-col gap-1 ${mine ? "items-end" : "items-start"}`}>
        {ctx &&
          createPortal(
            <MessageMenu
              x={ctx.x}
              y={ctx.y}
              label={t("conv.messageActions")}
              onClose={() => setCtx(null)}
              react={
                !optimistic && !deleted
                  ? QUICK_REACTIONS.map((em) => ({
                      emoji: em,
                      label: t("conv.reactLabel", { emoji: em }),
                      active: reactions.some((r) => r.emoji === em && r.mine),
                    }))
                  : undefined
              }
              onReact={(em) => onReact(view, em)}
              rows={rows}
            />,
            document.body,
          )}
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
              aria-label={t("conv.jumpToReply")}
            >
              <div className="text-[11px] font-semibold">
                {target.msg.senderId === user.id ? t("common.you") : peerName}
              </div>
              <div className="truncate text-xs opacity-80">{msgExcerpt(target.msg)}</div>
            </button>
          )}
          {forwardedFrom && !deleted && (
            <div
              className={`mb-1 flex items-center gap-1 text-[10px] font-semibold uppercase tracking-wide ${
                mine ? "text-accent-ink/70" : "text-muted"
              }`}
            >
              <I.ForwardIcon className="h-3 w-3 shrink-0" />
              {t("conv.forwarded")}
            </div>
          )}
          <BubbleContent msg={msg} text={text} media={media} mine={mine} onOpenPhoto={onOpenPhoto} />
          <div
            className={`mt-1 flex items-center justify-end gap-1 text-[11px] ${
              mine ? "text-accent-ink/70" : "text-muted"
            }`}
          >
            {isPinned && <I.PinIcon className={`h-3 w-3 ${mine ? "text-accent-ink/90" : "text-accent"}`} />}
            {edited && <span>{t("conv.edited")}</span>}
            {createdAt && <span>{fmtClock(createdAt)}</span>}
            {mine && <StatusTicks view={view} />}
          </div>
          {sendStatus === "failed" && (
            <button
              onClick={() => onRetry(msg.clientMessageId)}
              className="absolute -bottom-6 right-0 flex items-center gap-1 rounded-md bg-danger/15 px-2 py-1 text-xs text-danger"
            >
              <I.RetryIcon className="h-3 w-3" /> {t("conv.retry")}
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
                aria-label={t("conv.reactionLabel", { emoji: r.emoji })}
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

type MessageMenuRow = {
  label: string
  icon?: ReactNode
  danger?: boolean
  accent?: boolean
  onClick: () => void
}

function MessageMenu({
  x,
  y,
  label,
  onClose,
  react,
  onReact,
  rows,
}: {
  x: number
  y: number
  label: string
  onClose: () => void
  react: { emoji: string; label: string; active: boolean }[] | undefined
  onReact: (emoji: string) => void
  rows: (MessageMenuRow | { separator: true })[]
}) {
  const ref = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState({ x, y })

  useEffect(() => {
    const el = ref.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    if (rect.width === 0 && rect.height === 0) return
    setPos({
      x: Math.max(4, Math.min(x, window.innerWidth - rect.width - 8)),
      y: Math.max(4, Math.min(y, window.innerHeight - rect.height - 8)),
    })
  }, [x, y])

  return createPortal(
    <div
      ref={ref}
      role="menu"
      aria-label={label}
      data-ctxmenu
      className="fixed z-50 min-w-[13rem] rounded-xl border border-border bg-panel p-1 shadow-2xl"
      style={{ left: pos.x, top: pos.y }}
      onContextMenu={(e) => e.preventDefault()}
    >
      {react && (
        <div className="mb-1 flex items-center gap-0.5 border-b border-border px-1 pb-1">
          {react.map((em) => (
            <button
              key={em.emoji}
              role="menuitem"
              onClick={() => {
                onReact(em.emoji)
                onClose()
              }}
              className={`rounded-full p-1 text-xl transition hover:bg-elevated ${
                em.active ? "bg-accent/15" : ""
              }`}
              aria-label={em.label}
              title={em.label}
            >
              {em.emoji}
            </button>
          ))}
        </div>
      )}
      {rows.map((row, i) =>
        "separator" in row ? (
          <div key={i} className="my-1 h-px bg-border" />
        ) : (
          <button
            key={i}
            role="menuitem"
            onClick={() => {
              row.onClick()
              onClose()
            }}
            className={`flex w-full items-center gap-2 rounded-lg px-2.5 py-1.5 text-sm transition hover:bg-elevated ${
              row.danger ? "text-danger hover:bg-danger/10" : ""
            } ${row.accent ? "text-accent" : ""}`}
          >
            {row.icon}
            {row.label}
          </button>
        ),
      )}
    </div>,
    document.body,
  )
}

function contentEntities(msg: ViewMessage["msg"]): TextEntityInput[] {
  const type = msg.content?.type
  if (type?.case === "text") return type.value.entities
  return []
}

function BubbleContent({
  msg,
  text,
  media,
  mine,
  onOpenPhoto,
}: {
  msg: ViewMessage["msg"]
  text: string
  media: ReturnType<typeof msgMedia>
  mine: boolean
  onOpenPhoto: (fileId: string) => void
}) {
  const { t } = useTranslation()
  const deleted = msg.deletedAt !== undefined && msg.deletedAt > 0n
  const entities = contentEntities(msg)
  if (media && !deleted) {
    const photo = media.file?.kind === MediaKind.PHOTO
    return (
      <div className="flex flex-col gap-1">
        {photo && media.file ? (
          <MediaImage
            file={media.file}
            alt={media.file.name || t("conv.photo")}
            onClick={() => onOpenPhoto(media.file!.id)}
          />
        ) : (
          <div className="flex items-center gap-2 pr-2 text-sm">
            <I.PaperclipIcon className="h-4 w-4 shrink-0" />
            <div className="min-w-0">
              <div className="truncate font-medium">{media.file?.name ?? t("conv.file")}</div>
              <div className="text-xs opacity-70">
                {fmtBytes(media.file?.size ?? 0n)}
              </div>
            </div>
          </div>
        )}
        {media.caption && (
          <RichText text={media.caption} entities={entities} mine={mine} deleted={deleted} />
        )}
      </div>
    )
  }
  return <RichText text={text} entities={entities} mine={mine} deleted={deleted} />
}

function RichText({
  text,
  entities,
  mine,
  deleted,
}: {
  text: string
  entities: TextEntityInput[]
  mine: boolean
  deleted: boolean
}) {
  const { t } = useTranslation()
  const segments =
    !deleted && text && entities && entities.length > 0 ? segmentize(text, entities) : undefined
  return (
    <p className="whitespace-pre-wrap break-words text-sm leading-snug">
      {segments && segments.length > 0 ? (
        segments.map((seg, i) =>
          seg.kind !== "plain" ? (
            <EntitySpan key={i} segment={seg} mine={mine} />
          ) : (
            <span key={i}>{seg.text}</span>
          ),
        )
      ) : (
        text || (
          <span className={mine ? "text-accent-ink/70" : "text-muted italic"}>
            {deleted ? t("conv.messageDeleted") : t("conv.unsupported")}
          </span>
        )
      )}
    </p>
  )
}

function EntitySpan({ segment, mine }: { segment: TextSegment; mine: boolean }) {
  const { t } = useTranslation()
  const kind = segment.kind
  const interactive = kind === "url"
  const Wrapper = interactive ? "a" : "span"
  const href = interactive ? segment.text : undefined
  return (
    <Wrapper
      href={href}
      target={interactive ? "_blank" : undefined}
      rel={interactive ? "noreferrer" : undefined}
      className={
        kind === "bold"
          ? "font-semibold"
          : kind === "italic"
            ? "italic"
            : kind === "pre"
              ? `rounded px-1 text-[0.92em] ${mine ? "bg-white/15" : "bg-elevated"}`
              : kind === "url"
                ? "underline underline-offset-2 hover:opacity-80"
                : `font-medium ${mine ? "text-accent-ink/90" : "text-accent"}`
      }
      title={kind === "mention" ? t("conv.mention") : undefined}
    >
      {segment.text}
    </Wrapper>
  )
}

function MediaImage({
  file,
  alt,
  onClick,
}: {
  file: FileShape
  alt: string
  onClick: () => void
}) {
  const thumbId = file.thumbnailFileId
  const [url, setUrl] = useState<string>()

  // Thumb-nail first: render the tiny preview immediately, then swap in the
  // full-resolution object URL (lazy full-res for Slice F).
  const targetId = thumbId || file.id
  useEffect(() => {
    let alive = true
    api
      .fileBlobUrl(thumbId || file.id)
      .then((u) => {
        if (!alive) return
        setUrl(u)
        if (!thumbId) return
        // Kick off the full-res fetch in the background so a gallery open is
        // instant; the message <img> still serves the preview.
        void api.fileBlobUrl(file.id).catch(() => {})
      })
      .catch(() => {
        if (alive && !thumbId) return
        void api.fileBlobUrl(file.id).then((u) => alive && setUrl(u)).catch(() => {})
      })
    return () => {
      alive = false
    }
  }, [targetId, file.id, thumbId])

  if (!url) {
    return <div className="h-44 w-60 animate-pulse rounded-xl bg-elevated" />
  }
  return (
    <button
      type="button"
      onClick={onClick}
      className="overflow-hidden rounded-xl p-0 text-left"
      aria-label={alt}
    >
      <img
        src={url}
        alt={alt}
        className="max-h-64 w-full min-w-40 cursor-zoom-in rounded-xl object-cover"
        draggable={false}
        loading="lazy"
      />
    </button>
  )
}

/** Full-screen photo lightbox over opened photos, ordered like the thread. */
function PhotoGallery({
  photos,
  startIndex,
  peerName,
  isMine,
  onNavigate,
  onClose,
}: {
  photos: { msg: ViewMessage["msg"]; file: FileShape }[]
  startIndex: number
  peerName: string
  isMine: (msg: ViewMessage["msg"]) => boolean
  onNavigate: (index: number) => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const photo = photos[startIndex]
  const [url, setUrl] = useState<string>()

  useEffect(() => {
    const target = photos[startIndex]
    if (!target) return
    let alive = true
    setUrl(undefined)
    api
      .fileBlobUrl(target.file.id)
      .then((u) => alive && setUrl(u))
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [photo?.file.id, startIndex, photos])

  useEffect(() => {
    const onKey = (e: KeyboardEvent): void => {
      if (e.key === "Escape") onClose()
      else if (e.key === "ArrowLeft") onNavigate((startIndex - 1 + photos.length) % photos.length)
      else if (e.key === "ArrowRight") onNavigate((startIndex + 1) % photos.length)
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [startIndex, photos.length, onNavigate, onClose])

  if (!photo) return null
  const caption = photo.msg.content?.type.case === "media" ? photo.msg.content.type.value.caption : ""
  return (
    <div
      className="fixed inset-0 z-50 flex flex-col bg-black/90"
      onClick={onClose}
      data-gallery
      role="dialog"
      aria-modal="true"
    >
      <header className="flex items-center justify-between gap-3 px-4 py-3 text-sm text-white/80">
        <span className="truncate">
          {isMine(photo.msg) ? t("common.you") : peerName}
          <span className="mx-2 text-white/40">·</span>
          {startIndex + 1}/{photos.length}
        </span>
        <button
          onClick={onClose}
          className="rounded-lg p-1.5 transition hover:bg-white/10"
          aria-label={t("common.close")}
        >
          <I.CloseIcon className="h-5 w-5" />
        </button>
      </header>
      <div className="flex min-h-0 flex-1 items-center justify-center px-2" onClick={(e) => e.stopPropagation()}>
        {photos.length > 1 && (
          <button
            onClick={() => onNavigate((startIndex - 1 + photos.length) % photos.length)}
            className="absolute left-2 rounded-full bg-white/10 p-2 text-white/90 transition hover:bg-white/25"
            aria-label={t("conv.galleryPrev")}
          >
            <I.ChevronLeftIcon className="h-5 w-5" />
          </button>
        )}
        {url ? (
          <img
            src={url}
            alt={caption || photo.file.name}
            className="max-h-full max-w-full object-contain"
            draggable={false}
          />
        ) : (
          <div className="h-40 w-56 animate-pulse rounded-xl bg-white/10" />
        )}
        {photos.length > 1 && (
          <button
            onClick={() => onNavigate((startIndex + 1) % photos.length)}
            className="absolute right-2 rounded-full bg-white/10 p-2 text-white/90 transition hover:bg-white/25"
            aria-label={t("conv.galleryNext")}
          >
            <I.ChevronRightIcon className="h-5 w-5" />
          </button>
        )}
      </div>
      {caption && (
        <footer onClick={(e) => e.stopPropagation()} className="px-6 pb-5 pt-2 text-center text-sm text-white/90">
          {caption}
        </footer>
      )}
    </div>
  )
}

// The virtualized list alternates message rows with an optional unread
// divider; keys stay stable (message ids) so prepend keeps scroll state sane.
type ViewRow =
  | { type: "divider" }
  | { type: "msg"; view: ViewMessage }

function buildRows(items: ViewMessage[], unreadIndex: number): ViewRow[] {
  const rows: ViewRow[] = []
  items.forEach((view, idx) => {
    if (unreadIndex === idx) rows.push({ type: "divider" })
    rows.push({ type: "msg", view })
  })
  return rows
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