import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { useVirtualizer } from "@tanstack/react-virtual"
import { useTranslation } from "react-i18next"
import { create } from "@bufbuild/protobuf"
import type { User, File as FileShape } from "@bloom/shared"
import { MediaKind, PollOptionSchema, PollSchema } from "@bloom/shared"
import * as realtime from "../realtime"
import type { GifResult } from "../api"
import {
  chatInfo,
  chats,
  chatsStore,
  conversation,
  messagesStore,
  playback,
  presenceStore,
  typingStore,
  useStore,
  ViewMessage,
  wallpaperStore,
  wallpaperStyle,
  type PlaybackTrack,
} from "../stores"
import { useAvatarUrl, useMediaQuery, WIDE_QUERY } from "../hooks"
import type { ChatItem } from "../stores"
import { jump, jumpStore } from "../stores"
import { createDraftWriter } from "./draftWriter"
import { Avatar } from "./Avatar"
import { NowPlayingBar } from "./NowPlayingBar"
import { MessageSearch } from "./MessageSearch"
import { FallingEffect } from "./Effects"
import { GroupInfoPanel } from "./GroupInfo"
import { ChannelPostFooter } from "./ChannelPost"
import { Dialog, IconButton, Menu, Popover } from "./primitives"
import { PICKER_EMOJI, STICKERS } from "./conversation/pickerData"
import { GifPanel, useGifAvailability } from "./conversation/GifPicker"
import { fmtDayLabel, fmtDuration } from "./conversation/format"
import { buildRows } from "./conversation/rows"
import { Bubble } from "./conversation/Bubbles"
import { ContactShareModal, PhotoGallery, PollComposerModal } from "./conversation/Modals"
import {
  displayName,
  fmtLastSeen,
  insertEmojiAtCursor,
  isSelf,
  msgExcerpt,
  msgMedia,
  msgText,
  pollOf,
  recomputePoll,
  recomputeReactions,
  uuid,
} from "./helpers"
import * as api from "../api"
import * as cache from "../offline"
import { parseMarkdown } from "./markdown"
import { capturePosterFrame, uploadAttachment, uploadRoundVideo, uploadStickerImage, uploadVoice } from "./media"
import {
  extensionForMime,
  isSendableVideo,
  MAX_VIDEO_MS,
  MIN_VIDEO_MS,
  pickVideoMime,
  resolveRecordGesture,
  VIDEO_ASPECT,
  videoFileName,
} from "./recording"
import * as I from "./icons"

export function Conversation({
  chat,
  user,
  onBack,
  onOpenProfile,
  infoOpen,
  onOpenInfo,
  onCloseInfo,
}: {
  chat: ChatItem
  user: User
  /** Supplied only on narrow, where the list is hidden and back is the only way
   * out. Undefined on desktop; the header omits the arrow entirely. */
  onBack?: () => void
  onOpenProfile: (peer: User) => void
  /** Whether the group admin panel is open. Owned by the shell rather than by
   * this component, because on desktop the panel is a third column beside the
   * conversation rather than something drawn on top of it — it cannot be mounted
   * from in here. */
  infoOpen: boolean
  onOpenInfo: () => void
  onCloseInfo: () => void
}) {
  const { items, loading, loadingOlder, hasMore, error, pinned } = useStore(messagesStore)
  const { map: presenceMap } = useStore(presenceStore)
  const jumpTarget = useStore(jumpStore)
  const { map: typingMap } = useStore(typingStore)
  // Global (per-device) chat wallpaper: background paint plus, for snow and
  // sakura, the particle overlay drawn behind the messages.
  const wallpaperCss = wallpaperStyle(useStore(wallpaperStore))
  const { t } = useTranslation()
  const peer = chat.peer
  // Saved Messages has no peer, so the conversation title (or its localized
  // equivalent) is the only name available.
  const isSaved = chat.kind === "saved"
  // Groups and channels have no peer, so their header opens the admin panel
  // instead of a profile, and the composer is gated on what the server says the
  // caller may do rather than on the chat kind alone.
  const isGroup = chat.kind === "group" || chat.kind === "channel"
  const isChannel = chat.kind === "channel"
  // The group admin panel is docked beside this column on desktop and modal on a
  // phone, so the container is only mounted here when there is no room for it
  // beside. Same breakpoint the shell reserves the column with.
  const wide = useMediaQuery(WIDE_QUERY)
  const [myPermissions, setMyPermissions] = useState<string[] | undefined>(undefined)
  const [discussionsEnabled, setDiscussionsEnabled] = useState(true)
  const canPost = myPermissions?.includes("can_post") ?? !isChannel
  // can_comment is separate from can_post on purpose. A channel holds can_post at
  // admin so it stays broadcast, but everyone may reply under a post — that is
  // the entire reason a subscriber would be there. Reading the two from separate
  // keys is what keeps the composer and the reply box from drifting together.
  const canReply = myPermissions?.includes("can_comment") ?? false
  const peerName = isSaved ? t("chats.savedMessages") : (chat.title ?? displayName(peer))
  // Only 1:1 chats carry a peer object, so the avatar is exclusive to them.
  // Group and channel senders are referenced by id only (no per-sender lookup
  // exists server-side), so those chats keep the avatar-less bubbles.
  const peerAvatar = useAvatarUrl(peer?.avatarFileId)
  const showPeerAvatar = Boolean(peer) && !isSaved
  const presence = peer ? presenceMap[peer.id] : undefined
  const peerTyping = peer ? typingMap[peer.id] === true : false

  // The now-playing bar's playlist is the open chat's media messages (voice
  // and round video) in list order, rebuilt as the loaded window changes.
  // setPlaylist also stops a track whose chat is no longer the one open.
  useEffect(() => {
    const tracks: PlaybackTrack[] = []
    for (const item of items) {
      const voiceOrVideo = item.msg.content?.type
      if (voiceOrVideo?.case === "voice") {
        const voice = voiceOrVideo.value
        if (!voice?.file?.id) continue
        tracks.push({
          key: `${chat.id}/${item.msg.id}`,
          chatId: chat.id,
          kind: "voice",
          title: peerName,
          fileId: voice.file.id,
          durationMs: voice.durationMs,
        })
        continue
      }
      if (voiceOrVideo?.case === "video") {
        const video = voiceOrVideo.value
        if (!video?.file?.id) continue
        tracks.push({
          key: `${chat.id}/${item.msg.id}`,
          chatId: chat.id,
          kind: "video",
          title: peerName,
          fileId: video.file.id,
          durationMs: video.durationMs,
        })
      }
    }
    playback.setPlaylist(tracks)
  }, [items, chat.id, peerName])

  // Leaving the conversation clears the bar: a clip from a closed chat must
  // not keep playing invisibly while Settings or Contacts are open.
  useEffect(() => () => playback.stop(), [])

  const scrollRef = useRef<HTMLDivElement>(null)
  const stickRef = useRef(true)
  // Mirrors stickRef for rendering: when the user scrolls up we surface a
  // back-to-latest affordance above the composer, and it must be a state
  // change to appear/disappear.
  const [atLatest, setAtLatest] = useState(true)
  const itemEls = useRef(new Map<string, HTMLDivElement>())
  const fileRef = useRef<HTMLInputElement>(null)
  const mediaRef = useRef<HTMLInputElement>(null)
  const taRef = useRef<HTMLTextAreaElement>(null)
  const [draft, setDraft] = useState(() => chat.draft ?? "")
  const [uploading, setUploading] = useState<{
    name: string
    percent: number
    stage: "upload" | "thumbnail"
    cancel: () => void
  }>()
  const [uploadError, setUploadError] = useState<string>()
  // Location has its own status rather than borrowing the upload banner. The two
  // used to share one error slot, so a geolocation failure would surface as
  // "Upload failed: Could not retrieve your location" against an upload that had
  // actually succeeded.
  const [locating, setLocating] = useState(false)
  const [locationError, setLocationError] = useState<string>()
  // getCurrentPosition can reply up to 10s later, by which point the user may
  // have switched chats or closed the view. Bumping this token invalidates any
  // in-flight reply so a stale fix cannot be posted into the wrong conversation.
  const geoTokenRef = useRef(0)
  const [galleryIndex, setGalleryIndex] = useState<number>()
  const [dragOver, setDragOver] = useState(false)
  const typingTimerRef = useRef<number | undefined>(undefined)
  // Draft writes go through a writer rather than a bare timer, because a bare
  // timer has one failure mode that matters here and it is invisible until it
  // happens: a debounce armed by the last keystroke firing *after* the send that
  // cleared the draft, restoring the pre-send text into a chat the message was
  // just sent to.
  const draftWriter = useMemo(
    () =>
      createDraftWriter((id, text) => {
        chats.patchDraft(id, text)
        return api.saveChatDraft(id, text).catch(() => {
          /* draft is best-effort; the server value stays authoritative */
        })
      }),
    [chats],
  )
  const draftRef = useRef(draft)
  draftRef.current = draft
  const [replyingTo, setReplyingTo] = useState<ViewMessage>()
  const [editing, setEditing] = useState<ViewMessage>()
  // The composer grows up to a cap with its content instead of always sitting
  // one line deep; the cap equals max-h-40 on the textarea so the two agree.
  // Refitting on draft/edit/reply changes keeps the box honest when content is
  // set programmatically (edit) or cleared (send/cancel), and on window resize
  // because re-wrap changes scrollHeight.
  const fitComposer = useCallback(() => {
    const el = taRef.current
    if (!el) return
    el.style.height = "auto"
    el.style.height = `${el.scrollHeight}px`
  }, [])
  useEffect(() => {
    fitComposer()
    const onResize = () => fitComposer()
    window.addEventListener("resize", onResize)
    return () => window.removeEventListener("resize", onResize)
  }, [fitComposer, draft, editing, replyingTo])
  const [draftBeforeEdit, setDraftBeforeEdit] = useState("")
  const [fwdSource, setFwdSource] = useState<ViewMessage>()
  const [highlightId, setHighlightId] = useState<string>()
  // Rich-send popovers/composers.
  const [pickerOpen, setPickerOpen] = useState(false)
  const [pickerTab, setPickerTab] = useState<"emoji" | "sticker" | "gif">("emoji")
  // Resolved lazily, when the picker is first opened. Undefined means "not known
  // yet", which is what keeps the tab from flashing in and out before the probe
  // answers.
  const [gifAvailable, gifChecking, markGifUnavailable] = useGifAvailability(pickerOpen)
  useEffect(() => {
    // The probe can also discover mid-session that there is no provider, and a
    // user left looking at a tab that just vanished would see an empty panel.
    if (!gifAvailable && pickerTab === "gif") setPickerTab("emoji")
  }, [gifAvailable, pickerTab])
  const [contactShareOpen, setContactShareOpen] = useState(false)
  const [pollComposerOpen, setPollComposerOpen] = useState(false)
  // In-chat full-text search panel.
  const [searchOpen, setSearchOpen] = useState(false)
  // Press-and-hold voice recording.
  const [recording, setRecording] = useState(false)
  const [recordPhase, setRecordPhase] = useState<"recording" | "cancel">("recording")
  const [recordElapsed, setRecordElapsed] = useState(0)
  // A short tap on the mic button switches between voice and round video; a
  // longer press records in whichever mode is active. The choice persists, so
  // a user who only ever sends round video does not re-pick it every time.
  const [recordMode, setRecordMode] = useState<"voice" | "video">(() => {
    const stored = localStorage.getItem("bloom.recordMode")
    return stored === "video" ? "video" : "voice"
  })
  // Live preview of the camera while recording. Held in state so the preview
  // element mounts with the stream already attached and never shows a black
  // frame on the first paint.
  const [recStream, setRecStream] = useState<MediaStream | undefined>(undefined)
  const recVideoElRef = useRef<HTMLVideoElement | undefined>(undefined)
  const recMimeRef = useRef("")
  const recPointerDownRef = useRef(0)
  const recorderRef = useRef<MediaRecorder | undefined>(undefined)
  const recStreamRef = useRef<MediaStream | undefined>(undefined)
  const recChunksRef = useRef<Blob[]>([])
  const recStartRef = useRef(0)
  const recTimerRef = useRef<number | undefined>(undefined)
  const recCancelRef = useRef(false)
  const recDragStartRef = useRef(0)
  const recActiveRef = useRef(false)
  const recAttemptRef = useRef(0)
  // The i18n key of a getUserMedia failure from the press currently in flight,
  // held back until the button is released. A tap is a mode toggle rather than
  // an attempt to record, so it must not surface a recording error.
  const recFailedRef = useRef<string | undefined>(undefined)
  // How far into the history the user had read when this conversation opened.
  // Frozen per-open so the unread divider marks the pre-open boundary, not the
  // live read cursor.
  const [unreadBoundary] = useState(() => chat.readSeq)

  // The panel loads on open rather than with the conversation, so opening a
  // group does not pay for the member list, the invite links, and the join queue
  // of a chat the user may never administer.
  //
  // The load stays here rather than moving up with the flag: opening the panel
  // should fetch once, at the moment it is asked for, and not on every render of
  // a conversation the user merely looked at. `chatInfo.load` already discards a
  // response that arrives after the user has moved on.
  function openInfo(): void {
    onOpenInfo()
    void chatInfo.load(chat.id)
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
      // Drop any in-flight location lookup: its callback would otherwise post a
      // pin into whichever chat this view has since been reused for.
      geoTokenRef.current++
      setLocating(false)
      // Flush any un-sent draft so the chat list keeps the last keystrokes, but
      // only if one is actually waiting: otherwise the server already has this
      // text and the write would be noise.
      if (draftWriter.pending() && draftRef.current !== (chat.draft ?? "")) {
        draftWriter.flush(chat.id, draftRef.current)
      }
      draftWriter.cancel()
    }
  }, [chat.id, user.id])

  // A channel's composer is gated on the caller's effective permissions rather
  // than on the kind alone: a member of a broadcast channel can read and reply
  // but not post, and only the server knows which of those applies. The fetch
  // races nothing — until it lands the composer stays hidden, so a member is
  // never briefly offered a send the server will refuse.
  //
  // The channel's discussions switch comes back on the same request, so the
  // reply affordance appears already-correct rather than flashing in and then
  // vanishing for a member of a quiet channel.
  useEffect(() => {
    if (!isGroup) {
      setMyPermissions(undefined)
      return
    }
    let live = true
    setMyPermissions(undefined)
    void api
      .getChatInfo(chat.id)
      .then((info) => {
        if (!live) return
        setMyPermissions(info.myPermissions)
        setDiscussionsEnabled(info.discussionsEnabled)
      })
      .catch(() => {
        if (live) setMyPermissions([])
      })
    return () => {
      live = false
    }
  }, [chat.id, isGroup])

  // Scroll to the newest message on open and whenever new content arrives
  // while the user is pinned to the bottom.
  useEffect(() => {
    const el = scrollRef.current
    if (!el || !stickRef.current) return
    el.scrollTop = el.scrollHeight
  }, [items.length, loading])

  // Explicit return to the latest message from the affordance. Routing through
  // the virtualizer keeps the scroll extent exact; align "end" rests the last
  // row at the container's bottom edge like a native jump.
  function goLatest(): void {
    stickRef.current = true
    setAtLatest(true)
    const last = rowsRef.current.length - 1
    if (last >= 0) virtualizer.scrollToIndex(last, { align: "end" })
  }

  function onScroll(): void {
    const el = scrollRef.current
    if (!el) return
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 120
    stickRef.current = nearBottom
    setAtLatest(nearBottom)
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
    // Through the writer, not straight to the API: this has to cancel the
    // pending keystroke write, or that write lands afterwards and puts the text
    // back. The draft came back only when the send fell inside the debounce
    // window, which is why it looked intermittent.
    draftWriter.flush(chat.id, "")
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

  // A global or in-chat search hit asks the shell to open this conversation
  // around a seq. The request is matched on chat id so a hit clicked just before
  // the user switched chats is dropped rather than yanking them back, and it is
  // consumed exactly once so re-renders do not re-scroll.
  useEffect(() => {
    if (jumpTarget.token === 0 || jumpTarget.chatId !== chat.id) return
    jump.clear()
    const seq = jumpTarget.seq
    if (seq <= 0n) return
    const loaded = rowsRef.current.some((r) => r.type === "msg" && r.view.msg.seq === seq)
    if (loaded) {
      const row = rowsRef.current.find((r) => r.type === "msg" && r.view.msg.seq === seq)
      if (row && row.type === "msg") scrollToMessage(row.view.msg.id, "center")
      return
    }
    void conversation.openAt(chat.id, user.id, seq).then(() => {
      window.requestAnimationFrame(() => {
        const after = rowsRef.current.find((r) => r.type === "msg" && r.view.msg.seq === seq)
        if (after && after.type === "msg") scrollToMessage(after.view.msg.id, "center")
      })
    })
  }, [jumpTarget.token, jumpTarget.chatId, jumpTarget.seq, chat.id, user.id])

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
      const content = view.msg.content
      switch (content?.type.case) {
        case "text": {
          const text = content.type.value?.text ?? ""
          conversation.enqueueLocal(text, fresh, user.id, replyToSeq)
          if (text) {
            if (!realtime.sendText(chat.id, text, fresh, replyToSeq)) conversation.markFailed(fresh)
          }
          return
        }
        case "media": {
          const media = msgMedia(view.msg)
          if (media?.file) {
            conversation.enqueueMedia(media.file, media.caption, fresh, user.id, replyToSeq)
            if (!realtime.sendMedia(chat.id, fresh, media.file, media.caption, replyToSeq)) {
              conversation.markFailed(fresh)
            }
          }
          return
        }
        case "video": {
          const v = content.type.value
          const file = v.file
          if (file) {
            conversation.enqueueVideo(file, v.durationMs, fresh, user.id, replyToSeq)
            if (!realtime.sendVideo(chat.id, fresh, file, v.durationMs, replyToSeq)) {
              conversation.markFailed(fresh)
            }
          }
          return
        }
        case "voice": {
          const v = content.type.value
          const file = v.file
          if (file) {
            conversation.enqueueVoice(file, v.durationMs, fresh, user.id, replyToSeq)
            if (!realtime.sendVoice(chat.id, fresh, file, v.durationMs, replyToSeq)) {
              conversation.markFailed(fresh)
            }
          }
          return
        }
        case "sticker": {
          const s = content.type.value
          if (s.file) {
            conversation.enqueueSticker(s.file, s.emoji, fresh, user.id, replyToSeq)
            if (!realtime.sendSticker(chat.id, fresh, s.file, s.emoji, replyToSeq)) {
              conversation.markFailed(fresh)
            }
          }
          return
        }
        case "location": {
          const loc = content.type.value
          const name = loc.name ?? ""
          conversation.enqueueLocation(loc.latitude, loc.longitude, name, fresh, user.id, replyToSeq)
          if (!realtime.sendLocation(chat.id, fresh, loc.latitude, loc.longitude, name, replyToSeq)) {
            conversation.markFailed(fresh)
          }
          return
        }
        case "contact": {
          const userId = content.type.value.userId
          if (userId) {
            conversation.enqueueContact(userId, fresh, user.id, replyToSeq)
            if (!realtime.sendContact(chat.id, fresh, userId, replyToSeq)) {
              conversation.markFailed(fresh)
            }
          }
          return
        }
        case "poll": {
          const poll = content.type.value.poll
          if (poll) {
            conversation.enqueuePoll(
              { question: poll.question, options: poll.options, anonymous: poll.anonymous },
              fresh,
              user.id,
              replyToSeq,
            )
            if (!realtime.sendPoll(chat.id, fresh, poll, replyToSeq)) {
              conversation.markFailed(fresh)
            }
          }
          return
        }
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
    setLocationError(undefined)
    // The microphone path records/upload via uploadVoice; everything else from
    // the paperclip Media/File entry goes through the photo-or-file pipeline.
    if (file.type.startsWith("audio/")) {
      try {
        const f = await uploadVoice(file, (p) =>
          setUploading({ name: file.name, percent: p.percent, stage: p.stage, cancel: () => controller.abort() }),
          controller.signal,
        )
        const clientMessageId = uuid()
        conversation.enqueueVoice(f, 0, clientMessageId, user.id)
        if (!realtime.sendVoice(chat.id, clientMessageId, f, 0)) {
          conversation.markFailed(clientMessageId)
        }
        stickRef.current = true
      } catch (err) {
        if (err instanceof Error && err.message === "cancelled") return
        setUploadError(err instanceof Error ? err.message : "upload failed")
      } finally {
        setUploading(undefined)
      }
      return
    }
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

  function shareLocation(): void {
    setLocationError(undefined)
    // Whichever action started most recently owns the banner, so starting a
    // location lookup clears a stale upload error and vice versa.
    setUploadError(undefined)
    if (!("geolocation" in navigator)) {
      setLocationError(t("conv.locationUnavailable"))
      return
    }
    const token = ++geoTokenRef.current
    setLocating(true)
    navigator.geolocation.getCurrentPosition(
      (pos) => {
        if (token !== geoTokenRef.current) return
        setLocating(false)
        const clientMessageId = uuid()
        conversation.enqueueLocation(pos.coords.latitude, pos.coords.longitude, "", clientMessageId, user.id)
        if (!realtime.sendLocation(chat.id, clientMessageId, pos.coords.latitude, pos.coords.longitude, "")) {
          conversation.markFailed(clientMessageId)
        }
        stickRef.current = true
      },
      (err) => {
        if (token !== geoTokenRef.current) return
        setLocating(false)
        // PERMISSION_DENIED, POSITION_UNAVAILABLE and TIMEOUT are distinct causes
        // that all resolve to the same recovery step, so they share one message.
        // The code is logged because once it lands in the banner nothing else
        // tells them apart, and they need different fixes.
        console.warn("[location] getCurrentPosition failed", err.code, err.message)
        setLocationError(t("conv.locationUnavailable"))
      },
      { enableHighAccuracy: true, timeout: 10_000 },
    )
  }

  function shareContact(userId: string): void {
    setContactShareOpen(false)
    const clientMessageId = uuid()
    conversation.enqueueContact(userId, clientMessageId, user.id)
    if (!realtime.sendContact(chat.id, clientMessageId, userId)) {
      conversation.markFailed(clientMessageId)
    }
    stickRef.current = true
  }

  function createPoll(poll: { question: string; options: string[]; anonymous: boolean }): void {
    setPollComposerOpen(false)
    const options = poll.options
      .map((text) => text.trim())
      .filter(Boolean)
      .map((text, i) => ({ text, id: i + 1 }))
    if (options.length < 2) return
    const question = poll.question.trim()
    const clientMessageId = uuid()
    const protoPoll = create(PollSchema, {
      question,
      options: options.map((o) => create(PollOptionSchema, o)),
      closed: false,
      anonymous: poll.anonymous,
      totalVotes: 0n,
    })
    conversation.enqueuePoll({ question, options, anonymous: poll.anonymous }, clientMessageId, user.id)
    if (!realtime.sendPoll(chat.id, clientMessageId, protoPoll)) {
      conversation.markFailed(clientMessageId)
    }
    stickRef.current = true
  }

  function insertEmoji(emoji: string): void {
    const el = taRef.current
    const start = el?.selectionStart ?? draft.length
    const end = el?.selectionEnd ?? draft.length
    const { text: next, caret } = insertEmojiAtCursor(draft, start, end, emoji)
    setDraft(next)
    if (!editing) draftWriter.schedule(chat.id, next)
    window.requestAnimationFrame(() => {
      el?.focus()
      el?.setSelectionRange(caret, caret)
    })
  }

  async function sendSticker(sticker: { src: string; emoji: string }): Promise<void> {
    setPickerOpen(false)
    const controller = new AbortController()
    setUploading({ name: "sticker.png", percent: 0, stage: "upload", cancel: () => controller.abort() })
    try {
      const blob = await (await fetch(sticker.src)).blob()
      const file = new File([blob], "sticker.png", { type: "image/png" })
      const f = await uploadStickerImage(file, (p) =>
        setUploading({ name: "sticker.png", percent: p.percent, stage: p.stage, cancel: () => controller.abort() }),
        controller.signal,
      )
      const clientMessageId = uuid()
      conversation.enqueueSticker(f, sticker.emoji, clientMessageId, user.id)
      if (!realtime.sendSticker(chat.id, clientMessageId, f, sticker.emoji)) {
        conversation.markFailed(clientMessageId)
      }
      stickRef.current = true
    } catch (err) {
      if (err instanceof Error && err.message === "cancelled") return
      setUploadError(err instanceof Error ? err.message : "sticker failed")
    } finally {
      setUploading(undefined)
    }
  }

  /**
   * Send a searched GIF.
   *
   * The result is a provider url, not an upload: it is fetched into a blob here,
   * uploaded through the ordinary attachment path, and only then enqueued as a
   * GifContent. The fetch is what makes this work under the app's CSP, and
   * uploadAttachment passes an image/gif through without re-encoding — a photo
   * recompress would drop every frame but the first.
   */
  async function sendGif(result: GifResult): Promise<void> {
    setPickerOpen(false)
    const controller = new AbortController()
    const name = "gif.gif"
    setUploading({ name, percent: 0, stage: "upload", cancel: () => controller.abort() })
    try {
      const res = await fetch(result.media_url)
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      const blob = await res.blob()
      const file = new File([blob], name, { type: "image/gif" })
      const f = await uploadAttachment(file, (p) =>
        setUploading({ name, percent: p.percent, stage: p.stage, cancel: () => controller.abort() }),
        controller.signal,
      )
      const clientMessageId = uuid()
      conversation.enqueueGif(f, clientMessageId, user.id)
      if (!realtime.sendGif(chat.id, clientMessageId, f)) {
        conversation.markFailed(clientMessageId)
      }
    } catch (err) {
      if (err instanceof Error && err.message === "cancelled") return
      setUploadError(err instanceof Error ? err.message : "gif failed")
    } finally {
      setUploading(undefined)
    }
  }

  // ---- press-and-hold voice recording -------------------------------------------------

  function toggleRecordMode(): void {
    setRecordMode((m) => {
      const next = m === "voice" ? "video" : "voice"
      localStorage.setItem("bloom.recordMode", next)
      return next
    })
  }

  async function beginRecording(): Promise<void> {
    const attempt = ++recAttemptRef.current
    recCancelRef.current = false
    const wantVideo = recordMode === "video"
    try {
      // Portrait 9:16 at a modest ideal size: the bubble crops to a square, so
      // asking for a large landscape frame would only spend bandwidth on pixels
      // that get cropped away. The browser is free to ignore the ideal hint.
      const constraints: MediaStreamConstraints = wantVideo
        ? {
            audio: true,
            video: {
              facingMode: "user",
              width: { ideal: 720 },
              height: { ideal: Math.round(720 * VIDEO_ASPECT) },
            },
          }
        : { audio: true }
      const stream = await navigator.mediaDevices.getUserMedia(constraints)
      if (recAttemptRef.current !== attempt) {
        stream.getTracks().forEach((tr) => tr.stop())
        return
      }
      // A video request can still come back audio-only, on a host with no camera
      // or a permission that covers only the microphone. Fall back to voice
      // rather than uploading a silent clip that looks broken.
      const hasVideo = wantVideo && stream.getVideoTracks().length > 0
      if (wantVideo && !hasVideo) {
        setRecordMode("voice")
        localStorage.setItem("bloom.recordMode", "voice")
      }
      const mime = hasVideo ? pickVideoMime().mimeType : ""
      let rec: MediaRecorder
      try {
        rec = mime ? new MediaRecorder(stream, { mimeType: mime }) : new MediaRecorder(stream)
      } catch {
        rec = new MediaRecorder(stream)
      }
      recChunksRef.current = []
      rec.ondataavailable = (e) => {
        if (e.data.size > 0) recChunksRef.current.push(e.data)
      }
      recStreamRef.current = stream
      recorderRef.current = rec
      recMimeRef.current = rec.mimeType || mime
      rec.start(250)
      recStartRef.current = Date.now()
      setRecording(true)
      setRecordPhase("recording")
      if (hasVideo) setRecStream(stream)
      recTimerRef.current = window.setInterval(() => {
        const elapsed = Date.now() - recStartRef.current
        setRecordElapsed(elapsed)
        // The server refuses anything past 60s, so the client stops on its own
        // at the boundary rather than letting the timer drift over it on a busy
        // main thread and produce a clip that gets rejected.
        if (hasVideo && elapsed >= MAX_VIDEO_MS) void finishRecording(true)
      }, 200)
    } catch {
      if (recAttemptRef.current === attempt) {
        recActiveRef.current = false
        // Remember the failure instead of reporting it now. A denied mic or an
        // absent camera rejects in a few milliseconds, long before the button is
        // released, so reporting here would fire the error during a tap that
        // only meant to switch modes. The release knows which of the two gestures
        // actually happened and surfaces this only for a real hold.
        recFailedRef.current = wantVideo ? "conv.videoFailed" : "conv.voiceFailed"
      }
    }
  }

  async function finishRecording(shouldSend: boolean): Promise<void> {
    recActiveRef.current = false
    recAttemptRef.current++
    const rec = recorderRef.current
    const stream = recStreamRef.current
    if (recTimerRef.current !== undefined) window.clearInterval(recTimerRef.current)
    recTimerRef.current = undefined
    setRecordElapsed(0)
    setRecording(false)
    setRecStream(undefined)
    recorderRef.current = undefined
    recStreamRef.current = undefined
    // A failed getUserMedia, reported now that the gesture is known. On a tap
    // shouldSend is false, so switching modes stays silent even when the device
    // has no camera or a blocked mic; on a real hold the user asked to record and
    // deserves to know why nothing is happening.
    const failed = recFailedRef.current
    recFailedRef.current = undefined
    if (failed) {
      if (shouldSend) setUploadError(t(failed))
      return
    }
    if (!rec) {
      stream?.getTracks().forEach((tr) => tr.stop())
      return
    }
    // Whether this take is really a video is decided by what the browser gave
    // us, not by what the button was set to: a camera-less host silently
    // returns an audio-only stream, and sending that as a "video" would post a
    // silent clip.
    const isVideo = !!(stream?.getVideoTracks().length && rec.mimeType.startsWith("video/"))
    const done = new Promise<Blob>((resolve) => {
      rec.onstop = () => resolve(new Blob(recChunksRef.current, { type: rec.mimeType || recMimeRef.current || "audio/webm" }))
    })
    rec.stop()
    stream?.getTracks().forEach((tr) => tr.stop())
    const blob = await done
    const durationMs = Date.now() - recStartRef.current
    if (!shouldSend || recCancelRef.current) return
    if (blob.size === 0) return

    if (isVideo) {
      if (!isSendableVideo(durationMs, blob.size)) return
      await sendRoundVideo(blob, durationMs)
      return
    }
    // The server refuses clips longer than 15 minutes; fail fast rather than
    // let the message sit in "sending".
    if (durationMs < MIN_VIDEO_MS || durationMs > 15 * 60 * 1000) {
      if (durationMs >= MIN_VIDEO_MS) setUploadError(t("conv.voiceFailed"))
      return
    }
    const audio = new File([blob], `voice-${Date.now()}.webm`, { type: blob.type || "audio/webm" })
    const controller = new AbortController()
    setUploading({ name: "voice.webm", percent: 0, stage: "upload", cancel: () => controller.abort() })
    try {
      const f = await uploadVoice(audio, (p) =>
        setUploading({ name: "voice.webm", percent: p.percent, stage: p.stage, cancel: () => controller.abort() }),
        controller.signal,
      )
      const clientMessageId = uuid()
      conversation.enqueueVoice(f, durationMs, clientMessageId, user.id)
      if (!realtime.sendVoice(chat.id, clientMessageId, f, durationMs)) {
        conversation.markFailed(clientMessageId)
      }
      stickRef.current = true
    } catch (err) {
      if (err instanceof Error && err.message === "cancelled") return
      setUploadError(err instanceof Error ? err.message : t("conv.voiceFailed"))
    } finally {
      setUploading(undefined)
    }
  }

  /**
   * Uploads a recorded clip, its poster frame, and sends it as a round video.
   *
   * The poster is captured from a fresh object URL of the same bytes the user
   * just recorded, which is why no server-side transcode is needed. Both the
   * clip and the preview are best-effort after the bytes exist: a missing
   * poster degrades to a play glyph, so it must not fail the send.
   */
  async function sendRoundVideo(blob: Blob, durationMs: number): Promise<void> {
    const mime = blob.type || recMimeRef.current || "video/webm"
    const ext = extensionForMime(mime)
    const clip = new File([blob], videoFileName(ext), { type: mime })
    // Revoked after the poster is read; a blob URL kept alive for the life of
    // the renderer would pin the whole clip in memory.
    const url = URL.createObjectURL(blob)
    let poster: File | undefined
    try {
      poster = await capturePosterFrame(url)
    } finally {
      URL.revokeObjectURL(url)
    }
    const controller = new AbortController()
    setUploading({ name: clip.name, percent: 0, stage: "upload", cancel: () => controller.abort() })
    try {
      const f = await uploadRoundVideo(
        clip,
        poster,
        (p) => setUploading({ name: clip.name, percent: p.percent, stage: p.stage, cancel: () => controller.abort() }),
        controller.signal,
      )
      const clientMessageId = uuid()
      conversation.enqueueVideo(f, durationMs, clientMessageId, user.id)
      if (!realtime.sendVideo(chat.id, clientMessageId, f, durationMs)) {
        conversation.markFailed(clientMessageId)
      }
      stickRef.current = true
    } catch (err) {
      if (err instanceof Error && err.message === "cancelled") return
      setUploadError(err instanceof Error ? err.message : t("conv.videoFailed"))
    } finally {
      setUploading(undefined)
    }
  }

  useEffect(() => {
    return () => {
      recAttemptRef.current++
      recActiveRef.current = false
      if (recTimerRef.current !== undefined) window.clearInterval(recTimerRef.current)
      recStreamRef.current?.getTracks().forEach((tr) => tr.stop())
      const rec = recorderRef.current
      if (rec && rec.state !== "inactive") {
        try {
          rec.stop()
        } catch {}
      }
    }
  }, [])

  // ---- polls -------------------------------------------------------------------------

  function onVotePoll(view: ViewMessage, optionId: number): void {
    const poll = pollOf(view.msg)
    if (!poll || poll.closed) return
    const held = conversation.myPollOption(view.msg.id)
    const target = held === optionId ? undefined : optionId
    const next = recomputePoll(poll, held || undefined, target)
    conversation.rememberPollVote(view.msg.id, target)
    conversation.pollUpdated(view.msg.conversationId, view.msg.id, next)
    realtime.sendVote(view.msg.conversationId, view.msg.id, optionId, target === undefined)
  }

  function onClosePoll(view: ViewMessage): void {
    realtime.sendClosePoll(view.msg.conversationId, view.msg.id)
  }

  /**
   * Report an inline-keyboard button tap.
   *
   * A tap is an HTTP POST rather than a socket frame, because the server has to
   * resolve which bot owns the button from the message and answer before the
   * user's tap can be told apart from a spoofed one. Its 202 means the update is
   * queued, not delivered.
   *
   * Nothing is written to the store here on purpose. The only thing this tap
   * produces is a *new message* from the bot, and that arrives over the ordinary
   * WS path with no special casing — so an optimistic row here would be a second
   * copy of something the server is about to send. The error is rethrown for the
   * bubble to render: a silently ignored tap looks like a broken button.
   */
  async function onPressButton(view: ViewMessage, callbackData: string): Promise<void> {
    await api.sendMessageCallback(view.msg.conversationId, view.msg.id, callbackData)
  }

  const headerPresence = peerTyping
    ? t("chats.typing")
    : presence
      ? presence.online
        ? t("common.online")
        : fmtLastSeen(presence.lastSeenAt)
      : isSaved
        ? t("chats.savedHint")
        : peerName

  // A reply is an ordinary message in its channel's stream, so it arrives here
  // interleaved with the posts. It is shown under the post it belongs to, not as
  // a post of its own, so the timeline is filtered before anything else indexes
  // into it — otherwise the unread divider could land on a row that is not
  // rendered and scroll to the wrong place.
  //
  // Only channels can have replies, so this is unconditional: a group or direct
  // chat never sets thread_root_id and nothing is filtered.
  const timeline = useMemo(() => items.filter((i) => !i.msg.threadRootId), [items])

  // First message newer than the pre-open read boundary — the unread divider
  // sits directly above it.
  const unreadIndex = timeline.findIndex((i) => i.msg.seq > 0n && i.msg.seq > unreadBoundary)
  const rows = buildRows(timeline, unreadIndex)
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
      return row.type === "msg" ? row.view.msg.id : row.type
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
      className="animate-rise-in relative flex h-full min-w-0 flex-1 flex-col bg-bg"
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
          <p className="text-body font-medium text-accent">{t("conv.dropToSend")}</p>
        </div>
      )}
      {/* calc for the same reason as the composer footer: `py-3` here would
          otherwise compete with a `pt-safe` class for padding-top. */}
      <header className="flex items-center gap-3 border-b border-border px-4 pb-3 pt-[calc(0.75rem+env(safe-area-inset-top,0px))]">
        {/* Omitted on desktop, where the chat list is always beside this pane,
            so the control has nothing to navigate back to. */}
        {onBack && (
          <IconButton onClick={onBack} label={t("common.backToChats")} className="-ml-1">
            <I.BackIcon />
          </IconButton>
        )}
        <button
          onClick={() => (isGroup ? openInfo() : peer && onOpenProfile(peer))}
          className="flex min-w-0 items-center gap-3 rounded-lg p-1 text-left transition hover:bg-elevated/60 active:bg-elevated/60"
          disabled={!isGroup && !peer}
          aria-label={isGroup ? t("group.settings") : t("conv.viewProfile", { name: peerName })}
        >
          <Avatar name={peerName} online={presence?.online} size="sm" />
          <div className="min-w-0">
            <div className="truncate text-body font-semibold text-text">{peerName}</div>
            <div className={`truncate text-meta ${peerTyping ? "text-teal" : "text-muted"}`}>
              {headerPresence}
            </div>
          </div>
        </button>
        <IconButton onClick={() => setSearchOpen(true)} label={t("search.title")}>
          <I.SearchIcon />
        </IconButton>
        {isGroup && (
          <IconButton
            onClick={() => openInfo()}
            label={t("group.settings")}
            className="ml-auto"
          >
            <I.GearIcon />
          </IconButton>
        )}
      </header>

      <NowPlayingBar />

      {searchOpen && (
        <MessageSearch
          chatId={chat.id}
          self={user}
          onClose={() => setSearchOpen(false)}
          onPick={(seq) => {
            setSearchOpen(false)
            // Route through the same jump store the global palette uses, so
            // both entry points share one scroll-to-seq path.
            jump.request(chat.id, seq)
          }}
        />
      )}

      <div
        ref={scrollRef}
        onScroll={onScroll}
        className="relative flex-1 overflow-y-auto px-4 py-4"
        data-conversation-scroll
        style={{
          ...wallpaperCss,
          ...(wallpaperCss.backgroundImage
            ? { backgroundSize: "cover", backgroundPosition: "center", backgroundRepeat: "no-repeat" }
            : {}),
        }}
      >
        {wallpaperCss.effect && (
          <div className="pointer-events-none absolute inset-0 z-0" aria-hidden="true">
            <FallingEffect kind={wallpaperCss.effect} />
          </div>
        )}

        {recording && recStream && recordMode === "video" && (
          // While a round video is on the camera, the mic hole is nowhere near
          // the framing people reach for, so the take moves out of the composer
          // and onto the chat itself: the messages blur behind a big mirrored
          // preview, and the take is either slipped into the chat with Send or
          // discarded with Cancel — the same two outcomes the hold gesture can
          // still produce. The shell is mouse-transparent so the captured
          // pointer that is guiding the hold keeps sliding over it; only the
          // two buttons take events.
          <div
            className="absolute inset-0 z-30 flex flex-col items-center justify-center gap-6 overflow-hidden bg-bg/70 backdrop-blur-md"
            role="dialog"
            aria-label={t("conv.recording")}
          >
            <div className="relative aspect-square w-64 shrink-0 overflow-hidden rounded-full bg-black sm:w-80">
              <video
                ref={(el) => {
                  recVideoElRef.current = el ?? undefined
                  if (el) {
                    el.srcObject = recStream
                    void el.play().catch(() => {
                      /* autoplay can be refused; the recorder is unaffected */
                    })
                  }
                }}
                className="h-full w-full scale-x-[-1] object-cover"
                autoPlay
                muted
                playsInline
              />
              {/* A ring like the one on the sent disc: an inset box-shadow here
                  would paint under the media, so it sits on a layer above. */}
              <div
                className="pointer-events-none absolute inset-0 rounded-full"
                style={{ boxShadow: "inset 0 0 0 1px rgb(255 255 255 / 0.1)" }}
              />
            </div>
            <div
              className={`flex h-9 items-center justify-center gap-1.5 rounded-full px-4 text-meta font-medium text-white transition-colors ${
                recordPhase === "cancel" ? "bg-danger" : "bg-accent"
              }`}
            >
              <span
                className={`h-2 w-2 shrink-0 rounded-full bg-white ${recordPhase === "cancel" ? "" : "animate-pulse"}`}
              />
              <span className="shrink-0 tabular-nums">{fmtDuration(recordElapsed)}</span>
              <span className="min-w-0 truncate">{t(recordPhase === "cancel" ? "conv.releaseToCancel" : "conv.recording")}</span>
            </div>
            <div className="flex items-center gap-5">
              <IconButton
                onClick={() => void finishRecording(false)}
                size="lg"
                label={t("common.cancel")}
                className="rounded-full border border-border bg-panel text-text hover:bg-elevated active:brightness-95"
              >
                <I.CloseIcon className="h-5 w-5" />
              </IconButton>
              <IconButton
                onClick={() => void finishRecording(true)}
                size="lg"
                label={t("common.send")}
                className="rounded-full bg-accent text-accent-ink hover:brightness-110 active:brightness-95"
              >
                <I.SendIcon className="h-5 w-5" />
              </IconButton>
            </div>
          </div>
        )}

        <div className="relative z-10">
        {loading && items.length === 0 && (
          <div className="flex items-center justify-center gap-2 py-8 text-meta text-muted">
            <span className="h-4 w-4 shrink-0 animate-spin rounded-full border-2 border-current border-t-transparent" aria-hidden="true" />
            {t("conv.loading")}
          </div>
        )}
        {error && items.length === 0 && (
          <div className="py-8 text-center">
            <p className="text-body text-danger">{error}</p>
            <button
              type="button"
              onClick={() => void conversation.open(chat.id, user.id)}
              className="mt-3 rounded-lg bg-elevated px-3 py-1.5 text-body text-text transition hover:bg-elevated active:brightness-95"
            >
              {t("conv.retry")}
            </button>
          </div>
        )}
        {!loading && items.length === 0 && !error && (
          <div className="py-8 text-center">
            <p className="text-body text-muted">{t("conv.empty")}</p>
            <p className="mt-1 text-meta text-muted">{t("conv.emptyHint")}</p>
          </div>
        )}
        {loadingOlder && (
          <div className="flex items-center justify-center gap-2 py-2 text-meta text-muted">
            <span className="h-3 w-3 shrink-0 animate-spin rounded-full border-2 border-current border-t-transparent" aria-hidden="true" />
            {t("conv.loadingOlder")}
          </div>
        )}

        {pinned && !pinnedDeleted && (
          <button
            type="button"
            onClick={jumpToPinned}
            className="mb-3 flex w-full items-center gap-2 rounded-xl border border-border bg-panel px-3 py-2 text-left transition hover:bg-elevated active:brightness-95"
            data-pinned-banner
            aria-label={t("conv.jumpToMessage")}
          >
            <I.PinIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
            <div className="min-w-0 flex-1">
              <div className="text-micro font-semibold uppercase tracking-wider text-accent">
                {t("conv.pinned")}
              </div>
              <div className="truncate text-meta text-muted">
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
            // Day rows and the unread marker are the same overline divider with
            // a different label, so one <li> shell serves both. Keys are per
            // index because a long chat can hold several of either.
            if (row.type === "divider" || row.type === "day") {
              const isDay = row.type === "day"
              return (
                <li
                  key={`${isDay ? "day" : "unread"}-${vi.index}`}
                  data-index={vi.index}
                  ref={virtualizer.measureElement}
                  className="absolute left-0 top-0 w-full"
                  style={{ transform: `translateY(${vi.start}px)` }}
                >
                  {isDay ? (
                    <div data-day-divider>
                      <div className={`flex items-center gap-3 text-micro font-semibold uppercase tracking-wider my-3 text-muted`}>
                        <span className="h-px flex-1 bg-border" />
                        {fmtDayLabel(row.date)}
                        <span className="h-px flex-1 bg-border" />
                      </div>
                    </div>
                  ) : (
                    <div data-unread-divider>
                      <div className="my-2 flex items-center gap-3 text-micro font-semibold uppercase tracking-wider text-accent">
                        <span className="h-px flex-1 bg-border" />
                        {t("conv.newMessages")}
                        <span className="h-px flex-1 bg-border" />
                      </div>
                    </div>
                  )}
                </li>
              )
            }
            // The previous visible row decides whether this bubble opens a new
            // cluster. A divider row always starts one: a message after a day
            // change or the unread marker is a fresh run even if the sender
            // happened not to change.
            const prev = vi.index > 0 ? rows[vi.index - 1] : undefined
            const groupStart = prev?.type !== "msg" || prev.view.msg.senderId !== row.view.msg.senderId
            return (
              <li
                key={row.view.msg.id}
                data-index={vi.index}
                ref={virtualizer.measureElement}
                className="absolute left-0 top-0 w-full"
                style={{ transform: `translateY(${vi.start}px)` }}
                id={isChannel ? `post-${row.view.msg.id}` : undefined}
              >
                <Bubble
                  view={row.view}
                  user={user}
                  chatId={chat.id}
                  peerName={peerName}
                  groupStart={groupStart}
                  showPeerAvatar={showPeerAvatar}
                  peerAvatar={peerAvatar}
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
                  onOpenProfile={onOpenProfile}
                  onVotePoll={onVotePoll}
                  onClosePoll={onClosePoll}
                  onPressButton={onPressButton}
                />
                {isChannel && !row.view.msg.deletedAt && (
                  <ChannelPostFooter
                    chatId={chat.id}
                    post={row.view.msg}
                    canReply={canReply}
                    discussionsEnabled={discussionsEnabled}
                    onDiscussionsDisabled={() => setDiscussionsEnabled(false)}
                  />
                )}
              </li>
            )
          })}
        </ul>
        <div className="pointer-events-none sticky bottom-2 z-20 flex justify-end">
          {!atLatest && (
            <button
              onClick={goLatest}
              className="pointer-events-auto flex h-9 items-center gap-1.5 rounded-full border border-border bg-panel px-3 text-meta font-medium text-text shadow-sm transition hover:bg-elevated active:brightness-95"
              aria-label={t("conv.backToLatest")}
              title={t("conv.backToLatest")}
            >
              {Number(chat.unreadCount) > 0 && (
                <span className="min-w-4 rounded-full bg-accent px-1 text-center text-micro font-semibold text-accent-ink">
                  {Number(chat.unreadCount)}
                </span>
              )}
              <I.ArrowDownIcon className="h-4 w-4" />
            </button>
          )}
        </div>
        </div>
      </div>

      {/* calc rather than a `pb-safe` class: this footer already carries `py-3`,
          and whether a `pb-*` utility or a `py-*` shorthand wins the cascade
          depends on generated-CSS order. The inset is added to the base padding
          here so the result does not. */}
      {canPost && (
      <footer className="border-t border-border px-4 pb-[calc(0.75rem+env(safe-area-inset-bottom,0px))] pt-3">
        {(uploading || uploadError || locating || locationError) && (
          <div className="mb-2 flex items-center gap-2 rounded-xl bg-panel px-3 py-1.5 text-meta">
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
                  <IconButton
                    onClick={uploading.cancel}
                    label={t("conv.cancelUpload")}
                    size="sm"
                    className="shrink-0"
                  >
                    <I.CloseIcon className="h-3.5 w-3.5" />
                  </IconButton>
                )}
              </>
            ) : locationError ? (
              <span className="shrink-0 text-danger">{locationError}</span>
            ) : locating ? (
              <span className="shrink-0 animate-pulse text-muted">{t("conv.locating")}</span>
            ) : (
              <span className="shrink-0 text-danger">
                {t("conv.uploadFailed", { error: uploadError })}
              </span>
            )}
          </div>
        )}
        {(replyingTo || editing) && (
          <div className="mb-2 flex items-center gap-2 rounded-xl bg-panel px-3 py-2 text-meta">
            {editing ? (
              <>
                <I.EditIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
                <span className="shrink-0 font-medium">{t("conv.editing")}</span>
                <span className="truncate text-muted">{msgExcerpt(editing.msg)}</span>
                <IconButton
                  onClick={cancelEdit}
                  label={t("conv.cancelEdit")}
                  size="sm"
                  className="ml-auto"
                >
                  <I.CloseIcon className="h-3.5 w-3.5" />
                </IconButton>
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
                <IconButton
                  onClick={() => setReplyingTo(undefined)}
                  label={t("conv.cancelReply")}
                  size="sm"
                  className="ml-auto"
                >
                  <I.CloseIcon className="h-3.5 w-3.5" />
                </IconButton>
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
          <input
            ref={mediaRef}
            type="file"
            accept="image/*,video/*,audio/*"
            className="hidden"
            onChange={(e) => void onFilePicked(e)}
          />
          <Menu
            side="top"
            align="start"
            // Clamped, not fixed: `w-44` on a 320px screen plus the trigger's
            // offset overflows the viewport.
            className="w-[min(11rem,calc(100vw-2rem))]"
            trigger={(tp) => (
              <IconButton
                ref={tp.ref}
                onClick={tp.onClick}
                aria-expanded={tp["aria-expanded"]}
                aria-haspopup={tp["aria-haspopup"]}
                label={t("conv.attach")}
                disabled={!!uploading || locating}
              >
                <I.PaperclipIcon className="h-4.5 w-4.5" />
              </IconButton>
            )}
          >
            <Menu.Item onClick={() => mediaRef.current?.click()}>
              <I.ImageIcon className="h-4 w-4 text-accent" />
              {t("conv.attachMedia")}
            </Menu.Item>
            <Menu.Item onClick={() => fileRef.current?.click()}>
              <I.FileIcon className="h-4 w-4 text-accent" />
              {t("conv.attachFile")}
            </Menu.Item>
            <Menu.Item onClick={shareLocation}>
              <I.MapPinIcon className="h-4 w-4 text-accent" />
              {t("conv.shareLocation")}
            </Menu.Item>
            <Menu.Item onClick={() => setContactShareOpen(true)}>
              <I.PersonIcon className="h-4 w-4 text-accent" />
              {t("conv.shareContact")}
            </Menu.Item>
            <Menu.Item onClick={() => setPollComposerOpen(true)}>
              <I.PollIcon className="h-4 w-4 text-accent" />
              {t("conv.attachPoll")}
            </Menu.Item>
          </Menu>
          <Popover
            open={pickerOpen}
            onOpenChange={setPickerOpen}
            label={t("conv.emojiTab")}
            className="w-[min(20rem,calc(100vw-2rem))]"
            trigger={(pp) => (
              <IconButton
                ref={pp.ref}
                onClick={pp.onClick}
                aria-expanded={pp["aria-expanded"]}
                aria-haspopup={pp["aria-haspopup"]}
                label={t("conv.emojiTab")}
                disabled={!!uploading || locating}
              >
                <I.SmileIcon className="h-4.5 w-4.5" />
              </IconButton>
            )}
          >
            <div className="border-b border-border text-meta font-medium">
              <div role="tablist" className="flex">
                    <button
                      role="tab"
                      aria-selected={pickerTab === "emoji"}
                      className={`flex-1 px-3 py-2 transition ${pickerTab === "emoji" ? "text-accent" : "text-muted hover:text-text active:text-text"}`}
                      onClick={() => setPickerTab("emoji")}
                    >
                      {t("conv.emojiTab")}
                    </button>
<button
                  role="tab"
                  aria-selected={pickerTab === "sticker"}
                  className={`flex-1 px-3 py-2 transition ${pickerTab === "sticker" ? "text-accent" : "text-muted hover:text-text active:text-text"}`}
                  onClick={() => setPickerTab("sticker")}
                >
                  {t("conv.stickerTab")}
                </button>
                {/* Only rendered once the server has confirmed it has a provider,
                    so a deployment without one shows two tabs rather than a tab
                    that fails. */}
                {gifAvailable ? (
                  <button
                    role="tab"
                    aria-selected={pickerTab === "gif"}
                    className={`flex-1 px-3 py-2 transition ${pickerTab === "gif" ? "text-accent" : "text-muted hover:text-text active:text-text"}`}
                    onClick={() => setPickerTab("gif")}
                  >
                    {t("conv.gifTab")}
                  </button>
                ) : gifChecking ? (
                  <span className="flex-1" aria-hidden="true" />
                ) : null}
              </div>
            </div>
                  {pickerTab === "emoji" ? (
                    <div className="grid max-h-[min(16rem,50dvh)] grid-cols-7 overflow-y-auto p-2 sm:grid-cols-8">
                      {PICKER_EMOJI.map((em) => (
                        <IconButton
                          key={em}
                          onClick={() => insertEmoji(em)}
                          label={t("conv.insertEmoji", { emoji: em })}
                          size="sm"
                          className="text-title"
                        >
                          {em}
                        </IconButton>
                      ))}
                    </div>
                  ) : pickerTab === "sticker" ? (
                    <div className="grid max-h-[min(16rem,50dvh)] grid-cols-4 overflow-y-auto p-2">
                      {STICKERS.map((st) => (
                        <button
                          key={st.src}
                          onClick={() => void sendSticker(st)}
                          className="rounded-control p-1.5 transition hover:bg-elevated active:brightness-95"
                          aria-label={t("conv.sendSticker")}
                        >
                          <img
                            src={st.src}
                            alt={st.emoji}
                            className="h-16 w-16 rounded-control object-contain"
                          />
                        </button>
                      ))}
                    </div>
                  ) : (
                    <GifPanel
                      onSend={(r) => void sendGif(r)}
                      disabled={!!uploading}
                      markUnavailable={markGifUnavailable}
                    />
                  )}
          </Popover>
          <textarea
            ref={taRef}
            rows={1}
            value={draft}
            onChange={(e) => {
              const next = e.target.value
              setDraft(next)
              fitComposer()
              if (!editing) draftWriter.schedule(chat.id, next)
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
            // Matches the placeholder, but a placeholder is not an accessible
            // name: without this the composer announces as a bare "edit text",
            // which is the single most-used control in the app.
            aria-label={editing ? t("conv.editing") : t("conv.messagePlaceholder", { name: peerName })}
            className="max-h-40 min-w-24 flex-1 resize-none overflow-y-auto bg-transparent py-1.5 text-body text-text outline-none placeholder:text-placeholder"
          />
          <div
            className="flex shrink-0 touch-none items-center"
            style={{ touchAction: "none" }}
            onPointerDown={(e) => {
              if (uploading) return
              e.preventDefault()
              e.currentTarget.setPointerCapture(e.pointerId)
              recActiveRef.current = true
              recCancelRef.current = false
              recFailedRef.current = undefined
              recPointerDownRef.current = Date.now()
              recDragStartRef.current = e.clientX
              void beginRecording()
            }}
            onPointerMove={(e) => {
              if (!recActiveRef.current) return
              const cancel = e.clientX - recDragStartRef.current < -56
              recCancelRef.current = cancel
              if (recording) setRecordPhase(cancel ? "cancel" : "recording")
            }}
            onPointerUp={(e) => {
              if (!recActiveRef.current) return
              e.currentTarget.releasePointerCapture?.(e.pointerId)
              // Decided here, on the way up, and only from how long the button
              // was held. getUserMedia is slower than the tap threshold, so a
              // press that ends before the recorder exists still has to be
              // recognised as a tap; deciding any later would leave the toggle
              // unreachable on exactly the quick presses it is meant to serve.
              const gesture = resolveRecordGesture(Date.now() - recPointerDownRef.current)
              if (gesture === "toggle") {
                // Tear down first, and with shouldSend false so the sliver is
                // discarded rather than uploaded. Bumping the attempt counter
                // here also cancels an in-flight getUserMedia, which stops its
                // own tracks on the way out. Toggling after that keeps the
                // camera-less fallback from overwriting the mode just set.
                void finishRecording(false)
                toggleRecordMode()
                return
              }
              void finishRecording(true)
            }}
            onPointerCancel={() => {
              if (!recActiveRef.current) return
              void finishRecording(false)
            }}
          >
            {recording && recStream && recordMode === "video" ? (
              // The take's preview moved onto the chat itself, so the composer
              // slot only has to hold its shape: the hold pointer is still
              // captured here, and its release is what commits the take.
              <div className="h-9 w-40 shrink-0" aria-hidden="true" />
            ) : recording ? (
              <div className="flex shrink-0 items-center gap-2">
                {recStream && (
                  // Mirrored: the user is recording themselves, so an unmirrored
                  // preview is the one people reach for to check their framing.
                  <div className="h-9 w-9 shrink-0 overflow-hidden rounded-full border border-elevated bg-black">
                    <video
                      ref={(el) => {
                        recVideoElRef.current = el ?? undefined
                        if (el) {
                          el.srcObject = recStream
                          void el.play().catch(() => {
                            /* autoplay can be refused; the recorder is unaffected */
                          })
                        }
                      }}
                      className="h-full w-full scale-x-[-1] object-cover"
                      autoPlay
                      muted
                      playsInline
                    />
                  </div>
                )}
                <div
                  className={`flex h-9 w-40 shrink-0 items-center justify-center gap-1.5 overflow-hidden rounded-full text-meta font-medium text-white transition-colors ${
                    recordPhase === "cancel" ? "bg-danger" : "bg-accent"
                  }`}
                >
                  <span className="h-2 w-2 shrink-0 animate-pulse rounded-full bg-white" />
                  {/* Fixed-width pill, truncated label: the slot never resizes
                      mid-recording, so the composer's right side holds still. */}
                  <span className="min-w-0 truncate">{t(recordPhase === "cancel" ? "conv.releaseToCancel" : "conv.recording")}</span>
                  <span className="shrink-0 tabular-nums">{fmtDuration(recordElapsed)}</span>
                </div>
              </div>
            ) : (
              <IconButton
                disabled={!!uploading}
                size="lg"
                className="rounded-full hover:bg-elevated active:brightness-95 hover:text-text active:text-text disabled:opacity-40"
                label={
                  recordMode === "voice" ? t("conv.holdToRecord") : t("conv.holdToRecordVideo")
                }
                title={recordMode === "voice" ? t("conv.recordModeVoice") : t("conv.recordModeVideo")}
                tabIndex={-1}
              >
                {recordMode === "video" ? <I.VideoIcon className="h-4.5 w-4.5" /> : <I.MicIcon className="h-4.5 w-4.5" />}
              </IconButton>
            )}
          </div>
          <IconButton
            onClick={send}
            disabled={!draft.trim()}
            size="lg"
            className="rounded-full bg-accent text-accent-ink hover:brightness-110 active:brightness-95 disabled:opacity-40"
            label={t("common.send")}
          >
            <I.SendIcon className="h-4 w-4" />
          </IconButton>
        </div>
      </footer>
      )}

      {!canPost && (
        <footer className="border-t border-border px-4 py-3 text-center text-meta text-muted">
          {/* A channel subscriber can read and comment but not post. Saying so is
              better than an empty box that silently refuses every send. */}
          {t("group.cannotPost")}
        </footer>
      )}

      {/* Narrow only: on desktop the same panel is mounted as a third column by
          the shell, beside this conversation rather than over it. Both are gated
          on the same breakpoint, so exactly one of them exists at a time. */}
      {infoOpen && isGroup && !wide && <GroupInfoPanel onClose={onCloseInfo} />}

      {contactShareOpen && (
        <ContactShareModal
          title={t("conv.shareContact")}
          empty={t("conv.contactPickerEmpty")}
          all={t("conv.contactPickerTitle")}
          busyFromPicker={!!uploading}
          onDismiss={() => setContactShareOpen(false)}
          onPick={(userId) => shareContact(userId)}
        />
      )}

      {pollComposerOpen && (
        <PollComposerModal
          title={t("conv.pollTitle")}
          questionPlaceholder={t("conv.pollQuestionPlaceholder")}
          optionPlaceholder={t("conv.pollOptionPlaceholder")}
          addOption={t("conv.addOption")}
          anonymous={t("conv.anonymous")}
          voteBtn={t("conv.voteBtn")}
          busy={!!uploading}
          onDismiss={() => setPollComposerOpen(false)}
          onSubmit={(poll) => createPoll(poll)}
        />
      )}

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
        <Dialog
          onClose={() => setFwdSource(undefined)}
          label={t("conv.forwardTo")}
          size="sm"
        >
          <Dialog.Header title={t("conv.forwardTo")} onClose={() => setFwdSource(undefined)}>
            {fwdName && (
              <span className="max-w-40 truncate text-meta text-muted">
                {`${fwdName}: ${msgExcerpt(fwdSource.msg)}`}
              </span>
            )}
          </Dialog.Header>
          <Dialog.Body className="p-0 py-1">
            {forwardTargets.map((c) => (
              <button
                key={c.id}
                onClick={() => doForward(c)}
                className="flex w-full items-center gap-3 px-5 py-2 text-left transition hover:bg-elevated active:brightness-95"
              >
                <Avatar name={displayName(c.peer)} size="sm" />
                <div className="min-w-0 flex-1">
                  <div className="truncate text-body text-text">{displayName(c.peer)}</div>
                  {c.lastMessage && (
                    <div className="truncate text-meta text-muted">{msgExcerpt(c.lastMessage)}</div>
                  )}
                </div>
              </button>
            ))}
            {forwardTargets.length === 0 && (
              <p className="px-5 py-6 text-center text-body text-muted">{t("chats.empty")}</p>
            )}
          </Dialog.Body>
        </Dialog>
      )}
    </section>
  )
}
