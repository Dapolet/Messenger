/**
 * The bubble family: one component per message payload type.
 *
 * These were 1,177 lines at the bottom of a 3,300-line file, which is why the
 * composer and the picker were so hard to find. They are pure presentation --
 * every one takes a decoded message and renders it -- with the single exception
 * of the two media hooks below, which own their own load lifecycle.
 *
 * Ordering is payload-first: the shared shell (`Bubble`) and the text path
 * (`BubbleContent` -> `RichText` -> `EntitySpan`) come first, then one component
 * per kind, then the media hooks they use.
 */
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react"
import { createPortal } from "react-dom"
import { useTranslation } from "react-i18next"
import type { User, File as FileShape, KeyboardRow } from "@bloom/shared"
import { MediaKind } from "@bloom/shared"
import type { ViewMessage, PlaybackTrack } from "../../stores"
import { playback, playbackStore, useStore } from "../../stores"
import type { TextEntityInput } from "../../bloom"
import { isSafeLinkHref, segmentize, type TextSegment } from "../markdown"
import {
  displayName,
  fmtBytes,
  fmtClock,
  isSelf,
  msgExcerpt,
  msgKeyboard,
  msgMedia,
  msgText,
  QUICK_REACTIONS,
  type PollSnapshot,
} from "../helpers"
import * as api from "../../api"
import {
  barCount,
  cachedPeaks,
  collapsePeaks,
  WAVEFORM_TRACK_H,
  waveformPeaks,
  waveformTrackWidth,
} from "../waveform"
import { downloadAttachment } from "../media"
import { Avatar } from "../Avatar"
import { StatusTicks } from "./rows"
import { fmtCoordinate, fmtDuration } from "./format"
import * as I from "../icons"

export function Bubble({
  view,
  user,
  chatId,
  peerName,
  groupStart,
  showPeerAvatar,
  peerAvatar,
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
  onOpenProfile,
  onVotePoll,
  onClosePoll,
  onPressButton,
}: {
  view: ViewMessage
  user: User
  chatId: string
  peerName: string
  items: ViewMessage[]
  itemEls: React.MutableRefObject<Map<string, HTMLDivElement>>
  pinned?: ViewMessage["msg"]
  highlighted: boolean
  /** True when the previous (visible) row is not from the same sender, so this
   * bubble opens a new cluster: it gets the taller gap and, for incoming
   * chats, the peer avatar. Continuation bubbles are stacked tight instead. */
  groupStart: boolean
  /** Incoming bubbles in a 1:1 chat show the peer's avatar on the first row of
   * each cluster. Group and channel chats have no resolvable sender identity,
   * so they keep the plain surface. */
  showPeerAvatar: boolean
  peerAvatar?: string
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
  onOpenProfile: (peer: User) => void
  onVotePoll: (view: ViewMessage, optionId: number) => void
  onClosePoll: (view: ViewMessage) => void
  onPressButton: (view: ViewMessage, callbackData: string) => Promise<void>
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
  // A round video is its own bubble. Rendering the disc inside the usual
  // rounded-2xl chrome put a circle in a padded rectangle, which is what made
  // these messages read as square. So the chrome drops out entirely for them and
  // the colours below have to be re-derived: the shell normally paints outgoing
  // text in accent-ink, which is a shade meant to sit on the accent fill and is
  // unreadable once that fill is gone.
  const roundVideo = !deleted && msg.content?.type?.case === "video"
  const shellClass = roundVideo
    ? "relative max-w-full text-text"
    : `relative max-w-full rounded-2xl px-3.5 py-1.5 ${
        mine ? "bg-accent text-accent-ink rounded-br-md" : "border border-border bg-panel text-text rounded-bl-md"
      }`
  const metaClass = mine && !roundVideo ? "text-accent-ink-muted" : "text-muted"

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
    if (mine && (text || media?.file)) rows.push({ label: t("conv.editBtn"), icon: <I.EditIcon className="h-4 w-4" />, onClick: () => onEdit(view) })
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
      className={`flex items-start rounded-xl transition-shadow focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/70 ${mine ? "justify-end" : "justify-start"} ${
        highlighted ? "shadow-[0_0_0_2px_var(--color-accent)]" : ""
      }`}
      tabIndex={0}
      aria-label={t("conv.messageActions")}
      // Keyboard path into the same context menu the pointer opens: focus a
      // bubble and press Enter/Space to act on it.
      onKeyDown={(e) => {
        if (e.key !== "Enter" && e.key !== " ") return
        e.preventDefault()
        const r = e.currentTarget.getBoundingClientRect()
        setCtx({ x: r.left + r.width / 2, y: r.top + 12 })
      }}
      onContextMenu={handleCtx}
      onPointerDown={handlePointerDown}
      onPointerMove={handlePointerMove}
      onPointerUp={cancelLongPress}
      onPointerCancel={cancelLongPress}
    >
      {/* Incoming clusters are anchored by the peer's avatar on their first
          row. It sits at the run's top edge so a long run reads as one block
          owned by that avatar. */}
      {!mine && groupStart && showPeerAvatar && (
        <div className="mt-2.5 shrink-0">
          <Avatar name={peerName} src={peerAvatar} size="sm" />
        </div>
      )}
      {/* The row's own vertical gap. Continuing a cluster is nearly flush;
          opening one (or switching sender) steps the whole row down. The gap
          lives on the row rather than the shell so clustered bubbles read as
          one stack while distinct senders stay clearly separated. */}
      <div
        className={`flex min-w-0 max-w-[75%] flex-col ${mine ? "items-end" : "items-start"} ${
          groupStart ? "mt-2.5" : "mt-0.5"
        }`}
      >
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
          className={`${shellClass} ${optimistic ? "opacity-70" : ""}`}
        >
          {target && !deleted && (
            <button
              onClick={() => onJumpTo(target)}
              className="mb-1 block max-w-full border-l-2 border-current/40 pl-2 text-left transition hover:opacity-80 active:opacity-70"
              aria-label={t("conv.jumpToReply")}
            >
              <div className="text-micro font-semibold">
                {target.msg.senderId === user.id ? t("common.you") : peerName}
              </div>
              <div className="truncate text-meta opacity-80">{msgExcerpt(target.msg)}</div>
            </button>
          )}
          {forwardedFrom && !deleted && (
            <div className={`mb-1 flex items-center gap-1 text-micro font-semibold uppercase tracking-wide ${metaClass}`}>
              <I.ForwardIcon className="h-3 w-3 shrink-0" />
              {t("conv.forwarded")}
            </div>
          )}
          <BubbleContent
            msg={msg}
            chatId={chatId}
            peerName={peerName}
            text={text}
            media={media}
            mine={mine}
            user={user}
            onOpenPhoto={onOpenPhoto}
            onOpenProfile={onOpenProfile}
            onVotePoll={(optionId) => onVotePoll(view, optionId)}
            onClosePoll={() => onClosePoll(view)}
            onPressButton={(callbackData) => onPressButton(view, callbackData)}
          />
        </div>
        {/* The meta row lives under the shell, not inside it, so a single-line
            message does not grow its bubble to fit a timestamp. It is aligned
            to the edge the bubble hugs: right for outgoing, left for incoming
            (the old justify-end pinned incoming times to the column's far
            right, which read as a right-alignment bug). */}
        <div
          className={`mt-0.5 flex items-center gap-1 text-micro ${
            mine ? "justify-end" : "justify-start"
          } ${metaClass}`}
        >
          {isPinned && <I.PinIcon className={`h-3 w-3 ${mine && !roundVideo ? "text-accent-ink" : "text-accent"}`} />}
          {edited && <span>{t("conv.edited")}</span>}
          {createdAt && <span>{fmtClock(createdAt)}</span>}
          {mine && <StatusTicks view={view} />}
        </div>
        {sendStatus === "failed" && (
          <button
            onClick={() => onRetry(msg.clientMessageId)}
            className={`mt-1 flex items-center gap-1 rounded-md bg-danger-soft px-2 py-1 text-meta text-danger transition hover:ring-2 hover:ring-inset hover:ring-danger/30 active:bg-danger-soft active:brightness-95 ${
              mine ? "self-end" : "self-start"
            }`}
          >
            <I.RetryIcon className="h-3 w-3" /> {t("conv.retry")}
          </button>
        )}
        {reactions.length > 0 && (
          <div className={`flex max-w-full flex-wrap gap-1 ${mine ? "justify-end" : "justify-start"}`}>
            {reactions.map((r) => (
              <button
                key={r.emoji}
                onClick={() => onReact(view, r.emoji)}
                className={`flex items-center gap-1 rounded-full border px-2 py-0.5 text-meta transition ${
                  r.mine
                    ? "border-accent bg-accent/10 text-accent"
                    : "border-border bg-panel text-text hover:bg-elevated active:bg-elevated"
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
              className={`rounded-full p-1 text-title transition hover:bg-elevated active:bg-elevated ${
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
            className={`flex w-full items-center gap-2 rounded-lg px-2.5 py-1.5 text-body transition hover:bg-elevated active:bg-elevated ${
              row.danger ? "text-danger hover:bg-danger/10 active:bg-danger/10" : ""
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
  chatId,
  peerName,
  text,
  media,
  mine,
  user,
  onOpenPhoto,
  onOpenProfile,
  onVotePoll,
  onClosePoll,
  onPressButton,
}: {
  msg: ViewMessage["msg"]
  chatId: string
  peerName: string
  text: string
  media: ReturnType<typeof msgMedia>
  mine: boolean
  user: User
  onOpenPhoto: (fileId: string) => void
  onOpenProfile: (peer: User) => void
  onVotePoll: (optionId: number) => void
  onClosePoll: () => void
  onPressButton: (callbackData: string) => Promise<void>
}) {
  const { t } = useTranslation()
  const deleted = msg.deletedAt !== undefined && msg.deletedAt > 0n
  const entities = contentEntities(msg)
  const content = msg.content?.type
  // A live clip's key/identity must not change when the chat re-renders for an
  // unrelated reason (presence, typing, reads): the round-video bubble
  // registers its <video> as the bar's surface in an effect keyed on this
  // object, and a rebuilt object would churn that effect and cut the clip off.
  const mediaClip = ((): { kind: "voice" | "video"; fileId: string; durationMs: number } | undefined => {
    if (content?.case !== "voice" && content?.case !== "video") return undefined
    return { kind: content.case, fileId: (content.value.file as FileShape).id, durationMs: content.value.durationMs }
  })()
  const track = useMemo<PlaybackTrack | undefined>(
    () =>
      mediaClip
        ? { key: `${chatId}/${msg.id}`, chatId, kind: mediaClip.kind, title: peerName, fileId: mediaClip.fileId, durationMs: mediaClip.durationMs }
        : undefined,
    [chatId, msg.id, peerName, mediaClip?.kind, mediaClip?.fileId, mediaClip?.durationMs],
  )
  if (!deleted) {
    if (content?.case === "voice") {
      const voice = content.value
      const file = voice.file as FileShape
      return (
        <VoiceBubble
          file={file}
          durationMs={voice.durationMs}
          mine={mine}
          track={track!}
        />
      )
    }
    if (content?.case === "video") {
      const video = content.value
      const videoFile = video.file as FileShape
      return (
        <RoundVideoBubble
          file={videoFile}
          durationMs={video.durationMs}
          track={track!}
        />
      )
    }
    if (content?.case === "sticker") {
      const sticker = content.value
      return <StickerBubble file={sticker.file as FileShape} alt={sticker.emoji || t("helper.sticker")} />
    }
    if (content?.case === "gif") {
      // A GIF is an image to the browser, so this is an <img> and not a <video>.
      // The distinction from the media branch above is not how it is drawn but
      // why: a media bubble would show a still frame of an animation, which is
      // the one thing a GIF is not supposed to become.
      const gif = content.value
      return <GifBubble file={gif.file as FileShape} alt={t("helper.gif")} />
    }
    if (content?.case === "location") {
      const loc = content.value
      return (
        <LocationBubble
          lat={loc.latitude}
          lng={loc.longitude}
          name={loc.name ?? ""}
          mine={mine}
        />
      )
    }
    if (content?.case === "contact") {
      const userId = content.value.userId
      if (userId) {
        return (
          <ContactBubble
            userId={userId}
            mine={mine}
            onOpenProfile={onOpenProfile}
          />
        )
      }
    }
    if (content?.case === "poll") {
      const poll = content.value.poll
      if (poll) {
        return (
          <PollBubble
            poll={poll}
            mine={mine}
            ownerIsYou={msg.senderId === user.id}
            onVote={onVotePoll}
            onClose={onClosePoll}
          />
        )
      }
    }
    // A keyboard rides on a text message rather than replacing it, so this arm
    // is the only one that renders two things: the bot's words, then its
    // buttons. Kept last in the not-deleted block, and deliberately before the
    // media branch — the two content shapes are mutually exclusive server-side.
    if (content?.case === "inlineKeyboard") {
      return (
        <>
          {text && <RichText text={text} entities={entities} mine={mine} deleted={deleted} />}
          <KeyboardBubble rows={msgKeyboard(msg)} mine={mine} onPress={onPressButton} />
        </>
      )
    }
  }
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
        ) : media.file ? (
          <FileBubble file={media.file} mine={mine} />
        ) : (
          <div className="flex items-center gap-2 pr-2 text-body">
            <I.PaperclipIcon className="h-4 w-4 shrink-0" />
            <div className="min-w-0">
              <div className="truncate font-medium">{t("conv.file")}</div>
              <div className="text-meta opacity-70">{fmtBytes(0n)}</div>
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
    <p className="whitespace-pre-wrap break-words text-body leading-snug">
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
          <span className={mine ? "text-accent-ink-muted" : "text-muted italic"}>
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
  const interactive = kind === "url" && isSafeLinkHref(segment.text)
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
              ? `rounded px-1 text-meta ${mine ? "bg-white/15" : "bg-elevated"}`
              : kind === "url"
                ? "underline underline-offset-2 hover:opacity-80 active:opacity-70"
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

/** Resolves a file id to an object URL once, handling the blob cache. */
function useFileUrl(fileId: string): {
  url?: string
  blob?: Blob
  failed: boolean
  retry: () => void
} {
  const [url, setUrl] = useState<string>()
  const [blob, setBlob] = useState<Blob>()
  const [failed, setFailed] = useState(false)
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    let alive = true
    setUrl(undefined)
    setBlob(undefined)
    setFailed(false)
    // fileBlobUrl is a thin wrapper over fileBlob, and both are memoized on the
    // same download, so asking for both costs one read of the bytes.
    api
      .fileBlob(fileId)
      .then((b) => alive && setBlob(b))
      .catch(() => alive && setFailed(true))
    api
      .fileBlobUrl(fileId)
      .then((u) => alive && setUrl(u))
      .catch(() => alive && setFailed(true))
    return () => {
      alive = false
    }
  }, [fileId, attempt])
  return { url, blob, failed, retry: () => setAttempt((n) => n + 1) }
}

/**
 * Amplitude peaks for a rendered voice bubble, or undefined while the clip is
 * still being decoded. The virtualizer unmounts bubbles as they scroll away, so
 * the cache is what keeps scrolling from re-decoding and flashing the skeleton.
 */
function useWaveformPeaks(
  fileId: string,
  blob: Blob | undefined,
  durationMs: number,
): number[] | undefined {
  const [peaks, setPeaks] = useState<number[] | undefined>(() => cachedPeaks(fileId))
  useEffect(() => {
    if (!blob) return
    const hit = cachedPeaks(fileId)
    if (hit) {
      setPeaks(hit)
      return
    }
    let alive = true
    void waveformPeaks(fileId, blob, durationMs).then((p) => {
      if (alive) setPeaks(p)
    })
    return () => {
      alive = false
    }
  }, [fileId, blob, durationMs])
  return peaks
}

/**
 * A round video message.
 *
 * The poster frame is fetched first and is all a collapsed bubble shows, which
 * keeps the common case (scrolling past) to a single 256px image request. The
 * clip itself is only downloaded on the first tap, and its object URL is then
 * kept for the life of the bubble: the server has no Range support, so seeking
 * inside a partially downloaded file is not possible anyway, and a short clip
 * replayed from a cached blob costs nothing.
 */
function RoundVideoBubble({
  file,
  durationMs,
  track,
}: {
  file: FileShape
  durationMs: number
  track: PlaybackTrack
}) {
  const { t } = useTranslation()
  const st = useStore(playbackStore)
  const thumbId = file.thumbnailFileId
  const [poster, setPoster] = useState<string>()
  const [videoUrl, setVideoUrl] = useState<string>()
  const [loading, setLoading] = useState(false)
  const [loadFailed, setLoadFailed] = useState(false)
  const videoRef = useRef<HTMLVideoElement>(null)
  // First tap fetches the blob, so the <video> element does not exist yet; the
  // effect below hands playback to the element once React mounts it. Guards
  // replay-vs-first-tap because videoUrl keeps the element mounted after that.
  const startedRef = useRef(false)
  // Playback lives in the shared store: the disc is the visual for the bar's
  // active track, so it plays, grows, pauses and stops exactly when the bar
  // (or another media message taking over) says so.
  const active = st.track?.key === track.key
  const playing = active && st.playing
  const playbackFailed = active && st.failed === track.key

  useEffect(() => {
    if (!thumbId) return
    let alive = true
    void api
      .fileBlobUrl(thumbId)
      .then((u) => alive && setPoster(u))
      .catch(() => {
        /* a clip without a poster still plays; the play glyph stands in */
      })
    return () => {
      alive = false
    }
  }, [thumbId])

  // While this clip owns the store, register the bubble's <video> as the bar's
  // surface (so volume, pause, seek and stop reach it). If it scrolls back into
  // view while its track plays on the hidden fallback, registerVideo adopts the
  // running playback and the picture picks up where the sound was. When the
  // bubble leaves the list, its surface leaves with it and playback stops.
  useEffect(() => {
    const el = videoRef.current
    if (!el || !active) return
    playback.registerVideo(track, el)
    return () => playback.unregisterVideo(track, el)
  }, [active, track, videoUrl])

  // The first tap fetches the blob and only then mounts the <video>; playback
  // must be handed to that element once it exists, or the store would commit a
  // track that no element can carry and pause/stop would aim at a stale one.
  // When the register effect above already adopted running playback (skipping
  // to this clip while its disc is still mounted), the track is claimed and
  // this must not restart it from zero.
  useEffect(() => {
    const el = videoRef.current
    if (!el || !videoUrl || startedRef.current) return
    if (playbackStore.get().track?.key === track.key) return
    startedRef.current = true
    playback.playVideo(track, el, videoUrl)
  }, [videoUrl, track])

  async function play(): Promise<void> {
    if (videoUrl) {
      playback.playVideo(track, videoRef.current!, videoUrl)
      return
    }
    setLoading(true)
    setLoadFailed(false)
    try {
      const url = await api.fileBlobUrl(file.id)
      setVideoUrl(url)
    } catch {
      setLoadFailed(true)
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="flex flex-col items-start gap-1">
      {/*
        The circle is the bubble: no wrapper chrome, no padding, and the media
        itself is rounded rather than the container clipping. Clipping the
        container is what made this read as a rounded square with a circle
        inside it, and it also sliced the duration pill, whose corner can never
        sit inside a circular mask near the edge.
      */}
      <div
        className={`relative aspect-square shrink-0 transition-[width] duration-300 ease-out ${
          playing ? "w-60 sm:w-72" : "w-40 sm:w-48"
        }`}
      >
        {/*
          Playback is the interesting bit of a clip, so the disc grows to a
          fixed 1.5x while it runs and settles back when it stops — the width
          is what animates, not a transform, so the message list re-flows and
          the chat makes room instead of the bigger disc painting over its
          neighbours. Outgoing discs hug the column's right edge, so growing
          there anchors the top-right corner and extends left and down.

          The capture is 9:16 portrait and this is a square, so object-cover
          shows a horizontal band across the middle of the frame. Left at the
          default centre that band lands on the sender's chest and crops their
          head out, so the position is pulled up to a quarter height. This is an
          inline style rather than a utility on purpose: object-[50%_25%] is
          ambiguous with object-fit and Tailwind drops it without a warning, and
          so is the object-[position:...] spelling, so both would silently leave
          the crop centred.
        */}
        {videoUrl ? (
          <video
            ref={videoRef}
            src={videoUrl}
            playsInline
            loop
            // The store wires timeupdate/play/pause/error/ended onto this
            // element when it becomes the playback surface, and play() is what
            // starts audio — autoPlay would start it without registering the
            // track. A playing clip is the only thing allowed to move, and it
            // stops as soon as it is the one scrolled away (its surface
            // unregisters).
            className="h-full w-full rounded-full bg-elevated object-cover"
            style={{ objectPosition: "50% 25%" }}
          />
        ) : poster ? (
          <img
            src={poster}
            alt=""
            className="h-full w-full rounded-full bg-elevated object-cover"
            style={{ objectPosition: "50% 25%" }}
          />
        ) : (
          <div className="h-full w-full animate-pulse rounded-full bg-elevated" />
        )}

        {/* A separate ring, because an inset shadow on the container paints
            under the media and would be invisible once a poster or clip loads. */}
        <div
          className="pointer-events-none absolute inset-0 rounded-full"
          style={{ boxShadow: "inset 0 0 0 1px rgb(255 255 255 / 0.1)" }}
        />

        {!playing ? (
          <button
            type="button"
            onClick={() => void play()}
            disabled={loading}
            aria-label={t("conv.playVideo")}
            className="absolute inset-0 flex items-center justify-center rounded-full bg-black/25 transition hover:bg-black/35 active:bg-black/45 disabled:opacity-60"
          >
            <span className="flex h-11 w-11 items-center justify-center rounded-full bg-black/55 text-white backdrop-blur">
              {playbackFailed || loadFailed ? (
                <I.RetryIcon className="h-5 w-5" />
              ) : (
                <I.PlayIcon className="h-5 w-5 translate-x-px" />
              )}
            </span>
          </button>
        ) : null}

        {durationMs > 0 && (
          // Centred on the lower edge rather than tucked in a corner: a corner
          // pill cannot sit inside a circle without either clipping or visibly
          // overhanging, whereas the bottom centre of a disc is the one place
          // the curvature leaves room for it.
          <span className="absolute bottom-1 left-1/2 -translate-x-1/2 rounded-full bg-black/65 px-1.5 py-0.5 text-micro font-medium tabular-nums text-white">
            {fmtDuration(durationMs)}
          </span>
        )}
      </div>
      {file.name && <span className="max-w-44 truncate text-meta text-muted">{file.name}</span>}
    </div>
  )
}

function VoiceBubble({
  file,
  durationMs,
  mine,
  track,
}: {
  file: FileShape
  durationMs: number
  mine: boolean
  track: PlaybackTrack
}) {
  const { t } = useTranslation()
  const { url, blob, failed: urlFailed, retry } = useFileUrl(file.id)
  const st = useStore(playbackStore)
  // One shared element plays the whole chat, so only the clip that owns it is
  // live; the rest render their waveform at rest no matter what is playing.
  const active = st.track?.key === track.key
  const playing = active && st.playing
  const elapsedMs = active ? st.elapsedMs : 0
  const shown = durationMs
  const pct = shown > 0 ? (elapsedMs / shown) * 100 : 0
  const playbackFailed = urlFailed || (active && st.failed === track.key)
  // The bar is a fixed bucket count, so one decode covers every width and the
  // track can grow from its minimum to the real length without re-decoding. A
  // narrow track draws a collapsed subset of the peaks rather than sub-pixel bars.
  const peaks = useWaveformPeaks(file.id, blob, shown)
  const trackW = waveformTrackWidth(shown)
  const bars = peaks ? collapsePeaks(peaks, barCount(trackW)) : undefined
  // Bars before the playhead read as played, counted in whole bars so a
  // partially-elapsed clip lights a discrete step like every other progress
  // indicator in the app.
  const playedBars = bars ? Math.round((pct / 100) * bars.length) : 0
  const playedBg = mine ? "bg-white/80" : "bg-accent"
  const restBg = mine ? "bg-white/25" : "bg-elevated"

  function toggle(): void {
    if (active) {
      playback.toggle()
      return
    }
    if (!url) {
      if (urlFailed) retry()
      return
    }
    playback.play(track, url)
  }

  function seek(e: React.MouseEvent<HTMLDivElement>): void {
    e.stopPropagation()
    if (!active || shown <= 0) return
    const rect = e.currentTarget.getBoundingClientRect()
    const ratio = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width))
    playback.seek(ratio * shown)
  }

  function onKey(e: React.KeyboardEvent<HTMLDivElement>): void {
    if (e.key === " " || e.key === "Enter") {
      e.preventDefault()
      toggle()
    }
  }

  return (
    <div
      onClick={toggle}
      onKeyDown={onKey}
      role="button"
      tabIndex={0}
      aria-label={playbackFailed ? t("conv.voicePlaybackFailed") : t("helper.voiceMessage")}
      className={`flex w-fit max-w-full cursor-pointer select-none items-center gap-2 py-0.5 ${mine ? "text-accent-ink" : "text-text"}`}
    >
      <button
        onClick={(e) => {
          e.stopPropagation()
          toggle()
        }}
        disabled={!url && !urlFailed}
        className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-white/20 text-white transition hover:brightness-110 active:brightness-95 disabled:opacity-40"
        aria-label={playbackFailed ? t("conv.voicePlaybackFailed") : t("helper.voiceMessage")}
      >
        {playbackFailed ? (
          <I.RetryIcon className="h-3.5 w-3.5" />
        ) : playing ? (
          <I.PauseIcon className="h-3.5 w-3.5" />
        ) : (
          <I.PlayIcon className="h-3.5 w-3.5" />
        )}
      </button>
      <div
        onClick={seek}
        className="flex shrink cursor-pointer items-center overflow-hidden"
        style={{ width: trackW, height: WAVEFORM_TRACK_H }}
      >
        {bars ? (
          <div aria-hidden className="flex h-full w-full items-center gap-px">
            {bars.map((p, i) => (
              <div
                key={i}
                className={`flex-1 rounded-full ${i < playedBars ? playedBg : restBg}`}
                style={{ height: `${Math.max(10, Math.round(p * 100))}%` }}
              />
            ))}
          </div>
        ) : (
          <div className={`h-1.5 w-full overflow-hidden rounded-full ${restBg}`}>
            <div className={`h-full rounded-full ${playedBg}`} style={{ width: `${pct}%` }} />
          </div>
        )}
      </div>
      <span className={`shrink-0 text-micro tabular-nums ${mine ? "text-accent-ink-muted" : "text-muted"}`}>
        {fmtDuration(shown - elapsedMs)}
      </span>
    </div>
  )
}

function FileBubble({ file, mine }: { file: FileShape; mine: boolean }) {
  const { t } = useTranslation()
  const [status, setStatus] = useState<"idle" | "downloading" | "error">("idle")
  const label = file?.name || t("conv.file")

  async function download(): Promise<void> {
    if (!file) return
    setStatus("downloading")
    try {
      await downloadAttachment(file)
      setStatus("idle")
    } catch {
      setStatus("error")
    }
  }

  return (
    <button
      type="button"
      onClick={() => void download()}
      disabled={!file || status === "downloading"}
      aria-label={t("conv.downloadFile", { name: label })}
      className={`flex w-full min-w-44 max-w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-body transition disabled:cursor-wait disabled:opacity-60 ${mine ? "hover:bg-white/10 active:bg-white/10" : "hover:bg-elevated active:bg-elevated"}`}
    >
      <I.PaperclipIcon className="h-4 w-4 shrink-0" />
      <div className="min-w-0 flex-1">
        <div className="truncate font-medium">{label}</div>
        <div className="text-meta opacity-70">
          {status === "downloading"
            ? t("conv.downloading")
            : status === "error"
              ? t("conv.downloadFailed")
              : fmtBytes(file?.size ?? 0n)}
        </div>
      </div>
      {status === "error" ? (
        <I.RetryIcon className="h-4 w-4 shrink-0" />
      ) : (
        <I.DownloadIcon className="h-4 w-4 shrink-0" />
      )}
    </button>
  )
}

function StickerBubble({ file, alt }: { file: FileShape; alt: string }) {
  const { url } = useFileUrl(file.id)
  if (!url) return <div className="h-16 w-16 animate-pulse rounded-xl bg-elevated" />
  return (
    <img
      src={url}
      alt={alt}
      className="h-36 w-36 rounded-xl object-contain"
      draggable={false}
      loading="lazy"
    />
  )
}

function GifBubble({ file, alt }: { file: FileShape; alt: string }) {
  const { url } = useFileUrl(file.id)
  // No poster and no preload hint: the browser decodes an animated GIF on its own
  // schedule, and a poster frame would flash before the animation starts. The
  // pulse is only for the gap where the object url does not exist yet.
  if (!url) return <div className="h-36 w-48 animate-pulse rounded-xl bg-elevated" />
  return (
    <img
      src={url}
      alt={alt}
      className="max-h-72 max-w-72 rounded-xl object-contain"
      draggable={false}
      loading="lazy"
    />
  )
}

function LocationBubble({
  lat,
  lng,
  name,
  mine,
}: {
  lat: number
  lng: number
  name: string
  mine: boolean
}) {
  const { t } = useTranslation()
  const dim = mine ? "text-accent-ink-muted" : "text-muted"
  return (
    <div className={`flex min-w-44 max-w-full items-start gap-2.5 ${mine ? "text-accent-ink" : "text-text"}`}>
      <I.MapPinIcon
        className={`mt-0.5 h-5 w-5 shrink-0 ${mine ? "text-accent-ink/80" : "text-accent"}`}
      />
      <div className="min-w-0">
        <div className="truncate text-body font-medium">{name || t("helper.location")}</div>
        <div className={`text-meta tabular-nums ${dim}`}>
          {fmtCoordinate(lat)}, {fmtCoordinate(lng)}
        </div>
        <a
          href={`https://maps.google.com/?q=${lat},${lng}`}
          target="_blank"
          rel="noreferrer"
          onClick={(e) => e.stopPropagation()}
          className="mt-0.5 inline-block text-meta underline underline-offset-2 hover:opacity-80 active:opacity-70"
        >
          {t("conv.openInMaps")}
        </a>
      </div>
    </div>
  )
}

function ContactBubble({
  userId,
  mine,
  onOpenProfile,
}: {
  userId: string
  mine: boolean
  onOpenProfile: (peer: User) => void
}) {
  const { t } = useTranslation()
  const [contact, setContact] = useState<User>()
  useEffect(() => {
    let alive = true
    api
      .userGet(userId)
      .then((u) => alive && setContact(u))
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [userId])
  const name = contact ? displayName(contact) : t("helper.contact")
  return (
    <button
      onClick={() => contact && onOpenProfile(contact)}
      disabled={!contact}
      className={`flex min-w-44 max-w-full items-center gap-2.5 rounded-lg p-1 pr-3 text-left transition ${
        mine ? "hover:bg-white/10 active:bg-white/10" : "hover:bg-elevated active:bg-elevated"
      } disabled:cursor-default`}
      aria-label={t("conv.viewProfile", { name })}
    >
      <Avatar name={name} size="md" />
      <span className="min-w-0">
        <span className="block truncate text-body font-medium">{name}</span>
        <span className={`block truncate text-meta ${mine ? "text-accent-ink-muted" : "text-muted"}`}>
          {contact ? `@${contact.username}` : t("helper.contact")}
        </span>
      </span>
    </button>
  )
}

function PollBubble({
  poll,
  mine,
  ownerIsYou,
  onVote,
  onClose,
}: {
  poll: PollSnapshot
  mine: boolean
  ownerIsYou: boolean
  onVote: (optionId: number) => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const dim = mine ? "text-accent-ink-muted" : "text-muted"
  const total = Number(poll.totalVotes ?? 0n)
  const cast = poll.options.some((o) => o.mine)
  return (
    <div className={`min-w-56 max-w-xs ${mine ? "text-accent-ink" : "text-text"}`}>
      <div className="flex items-start gap-2">
        <I.PollIcon className="mt-0.5 h-4 w-4 shrink-0" />
        <div className="min-w-0">
          <div className="break-words text-body font-semibold leading-snug">{poll.question}</div>
          <div className={`text-micro ${dim}`}>
            {t("conv.voteCount", { count: total })}
            {poll.anonymous ? ` · ${t("conv.anonymous")}` : ""}
          </div>
        </div>
      </div>
      <div className="mt-2 flex flex-col gap-1.5">
        {poll.options.map((opt) => {
          const pct = opt.pct ?? 0
          return (
            <button
              key={opt.id}
              disabled={poll.closed}
              onClick={() => onVote(opt.id)}
              className={`relative overflow-hidden rounded-lg border px-2.5 py-1.5 text-left text-meta transition ${
                opt.mine
                  ? "border-accent font-semibold"
                  : mine
                    ? "border-white/25 hover:bg-white/10 active:bg-white/10"
                    : "border-border hover:bg-elevated active:bg-elevated"
              } disabled:opacity-80`}
              aria-label={opt.text}
            >
              <span
                className={`absolute inset-y-0 left-0 ${
                  opt.mine ? "bg-white/25" : mine ? "bg-white/10" : "bg-accent/15"
                }`}
                style={{ width: `${Math.min(100, pct)}%` }}
              />
              <span className="relative flex items-center justify-between gap-2">
                <span>{opt.text}</span>
                <span className={`shrink-0 tabular-nums ${opt.mine ? "font-semibold" : dim}`}>
                  {poll.closed || cast ? `${pct}% · ${opt.votes}` : t("conv.voteBtn")}
                </span>
              </span>
            </button>
          )
        })}
      </div>
      {poll.closed ? (
        <div className={`mt-2 flex items-center gap-1 text-meta ${dim}`}>
          <I.CloseIcon className="h-3 w-3" /> {t("conv.closed")}
        </div>
      ) : (
        <div className={`mt-2 flex items-center justify-between text-meta ${dim}`}>
          <span>{cast ? t("conv.removeVote") : t("conv.voteOne")}</span>
          {ownerIsYou && (
            <button
              onClick={onClose}
              className="rounded p-0.5 underline underline-offset-2 transition hover:opacity-80 active:opacity-70"
              aria-label={t("conv.closePoll")}
            >
              {t("conv.closePoll")}
            </button>
          )}
        </div>
      )}
    </div>
  )
}

/**
 * Turn a failed tap into something a person can read.
 *
 * The server's `error` values are stable wire tokens, not sentences: showing a
 * raw `forbidden` under a button is worse than showing nothing, and it leaks the
 * protocol into the UI. Only the two cases a user can actually act on get their
 * own text — the message is gone, or they are no longer in the chat — and
 * everything else collapses to one honest line rather than a wrong specific one.
 */
function keyboardErrorText(e: unknown, t: (k: string) => string): string {
  if (e instanceof api.ApiError) {
    if (e.status === 404) return t("conv.keyboardGone")
    if (e.status === 403) return t("conv.keyboardForbidden")
  }
  return t("conv.keyboardFailed")
}

/**
 * An inline keyboard attached to a message: a grid of buttons the bot laid out.
 *
 * This is the one bubble that holds state, which the rest of this file avoid.
 * The exception is not laziness: a poll tap updates a store the server then
 * confirms over the socket, so the vote is already on screen. A keyboard tap has
 * nothing to show — the bot's answer is a *new message* that arrives later, and
 * until it does the only honest states are "the tap is in flight" and "the tap
 * failed". Both have to live next to the buttons, because that is where the user
 * is looking, and a global banner would blame the composer for a button press.
 *
 * The button a bot posted is not re-enabled optimistically on success. It is
 * simply left in its pressed-looking state until a reply arrives or the user
 * navigates away, because the server's 202 means "accepted for delivery", not
 * "delivered" — see api.sendMessageCallback.
 */
function KeyboardBubble({
  rows,
  mine,
  onPress,
}: {
  rows: KeyboardRow[]
  mine: boolean
  onPress: (callbackData: string) => Promise<void>
}) {
  const { t } = useTranslation()
  const [busy, setBusy] = useState<string>()
  const [err, setErr] = useState<string>()

  // Nothing to render means nothing to press, and a keyboard-less message of this
  // shape is the bot's own doing. Rather than an empty gap in the bubble, fall
  // through to the text alone.
  if (rows.length === 0) return null

  async function press(callbackData: string): Promise<void> {
    if (busy) return
    setBusy(callbackData)
    setErr(undefined)
    try {
      await onPress(callbackData)
    } catch (e) {
      setErr(keyboardErrorText(e, t))
    } finally {
      setBusy(undefined)
    }
  }

  return (
    <div className="mt-2 flex flex-col gap-1.5">
      {rows.map((row, ri) => (
        <div key={ri} className="flex flex-wrap gap-1.5">
          {row.buttons.map((btn, bi) => {
            const pressed = busy === btn.callbackData
            return (
              <button
                key={bi}
                disabled={busy !== undefined}
                onClick={() => void press(btn.callbackData)}
                className={`min-w-0 flex-1 rounded-lg border px-2.5 py-1.5 text-meta transition ${
                  pressed
                    ? "border-accent font-semibold"
                    : mine
                      ? "border-white/25 hover:bg-white/10 active:bg-white/10"
                      : "border-border hover:bg-elevated active:bg-elevated"
                } disabled:opacity-60`}
                aria-label={btn.text}
              >
                {pressed ? t("conv.keyboardSending") : btn.text}
              </button>
            )
          })}
        </div>
      ))}
      {err && (
        <div className={`text-micro ${mine ? "text-accent-ink-muted" : "text-danger"}`} role="alert">
          {err}
        </div>
      )}
    </div>
  )
}

/** Contact picker for the share-a-contact composer flow. */
