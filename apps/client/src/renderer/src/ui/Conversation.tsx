import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react"
import { createPortal } from "react-dom"
import { useVirtualizer } from "@tanstack/react-virtual"
import { useTranslation } from "react-i18next"
import { create } from "@bufbuild/protobuf"
import type { User, File as FileShape } from "@bloom/shared"
import { MediaKind, PollOptionSchema, PollSchema } from "@bloom/shared"
import * as realtime from "../realtime"
import {
  chatInfo,
  chats,
  chatsStore,
  conversation,
  messagesStore,
  presenceStore,
  typingStore,
  useStore,
  ViewMessage,
  wallpaperStore,
  wallpaperStyle,
} from "../stores"
import type { ChatItem } from "../stores"
import { jump, jumpStore } from "../stores"
import { Avatar } from "./Avatar"
import { MessageSearch } from "./MessageSearch"
import { FallingEffect } from "./Effects"
import { GroupInfoDialog } from "./GroupInfo"
import { ChannelPostFooter } from "./ChannelPost"
import {
  displayName,
  fmtBytes,
  fmtClock,
  fmtLastSeen,
  isSelf,
  msgExcerpt,
  msgMedia,
  msgText,
  pollOf,
  QUICK_REACTIONS,
  recomputePoll,
  recomputeReactions,
  uuid,
  insertEmojiAtCursor,
  type PollOptionRow,
  type PollSnapshot,
} from "./helpers"
import * as api from "../api"
import * as cache from "../offline"
import { parseMarkdown, segmentize, TextSegment } from "./markdown"
import type { TextEntityInput } from "../bloom"
import { capturePosterFrame, downloadAttachment, uploadAttachment, uploadRoundVideo, uploadStickerImage, uploadVoice } from "./media"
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
import {
  barCount,
  cachedPeaks,
  collapsePeaks,
  WAVEFORM_TRACK_H,
  waveformPeaks,
  waveformTrackWidth,
} from "./waveform"

// Emoji offered by the picker, in the order they are shown: the everyday ones
// first so the common cases are one tap from the top, then themed runs that a
// user scrolls to deliberately.
//
// Two constraints shape the list. Every entry must be usable as a reaction, not
// just as message text, because the same strings back the reaction bar. And
// every entry must stay inside the server's 16-rune cap (maxEmojiLen in
// internal/messages) — which rules out the long ZWJ sequences (family and
// profession emoji) that are well past it and that platforms also render
// inconsistently, so a reaction would either be refused or look unlike the
// button that sent it.
//
// The grid is a fixed 8 columns in a scrolling box, so length costs a scroll and
// not layout.
const PICKER_EMOJI = [
  // The first two rows are the ones a user reaches for constantly, and they are
  // the only ones visible without scrolling — so they are ordered by how often
  // they get sent rather than grouped by theme. Everything after them is a
  // themed run to scroll to on purpose.
  "😂", "😭", "😍", "🥰", "🥳", "😎", "😁", "🤣",
  "😊", "😘", "😇", "🤩", "🤗", "😀", "🙂", "🤔",
  // The rest of the faces and feelings.
  "🤯", "🫠", "🫡", "🤫", "🤥", "🥲", "😌", "😴",
  "😢", "😤", "😡", "🤠", "😈", "💀", "🤡", "👻",
  // Gestures and people.
  "👍", "👎", "👌", "✌️", "🤞", "🤟", "🤘", "👊",
  "✊", "🤛", "🤜", "👏", "🙌", "👐", "🤲", "🙏",
  "💪", "👋", "🤝", "🫶", "👀", "🧠", "👶", "🧑‍💻",
  // Hearts and symbols of affection.
  "❤️", "🧡", "💛", "💚", "💙", "💜", "🖤", "🤍",
  "🤎", "💔", "❣️", "💕", "💞", "💓", "💗", "💖",
  // Hands and approval.
  "✅", "❌", "❗", "❓", "⚠️", "🚫", "🔞", "♻️",
  // Celebration and emphasis. 👏 is the applause gesture and appears once, with
  // the other gestures above.
  "🎉", "🎊", "🔥", "✨", "💯", "⭐", "🌟", "💫",
  "🎈", "🎁", "🏆", "🥇", "🎯", "🎵", "🎶", "💃",
  // Nature and weather.
  "🌈", "☀️", "🌤️", "⛅", "🌧️", "⛈️", "❄️", "☃️",
  "🌊", "🍀", "🌸", "🌺", "🌻", "🌹", "🌷", "🌿",
  "🍂", "🌙", "🌍", "🌎", "🌏", "🌞", "🪐", "☄️",
  // Animals.
  "🐶", "🐱", "🐭", "🐹", "🐰", "🦊", "🐻", "🐼",
  "🐨", "🐯", "🦁", "🐮", "🐷", "🐸", "🐵", "🐔",
  "🐧", "🐦", "🦆", "🦉", "🦇", "🐺", "🐗", "🐴",
  "🦄", "🐝", "🦋", "🐌", "🐞", "🐢", "🐙", "🦀",
  "🐠", "🐟", "🐬", "🐳", "🦈", "🌵", "🌲", "🌴",
  // Food and drink.
  "🍏", "🍎", "🍐", "🍊", "🍋", "🍌", "🍉", "🍇",
  "🍓", "🫐", "🍈", "🍒", "🍑", "🥭", "🍍", "🥥",
  "🥝", "🍅", "🥑", "🥦", "🥕", "🌽", "🌶️", "🥔",
  "🍞", "🥐", "🧀", "🍳", "🥓", "🍔", "🍟", "🍕",
  "🌭", "🌮", "🌯", "🥗", "🍝", "🍜", "🍲", "🍣",
  "🍰", "🎂", "🍪", "🍩", "🍫", "🍬", "☕", "🍵",
  "🧋", "🥤", "🍺", "🍻", "🥂", "🍷", "🍸", "🧃",
  // Activity and travel.
  "⚽", "🏀", "🏈", "⚾", "🎾", "🏐", "🏉", "🎱",
  "🏓", "🏸", "🥅", "⛳", "🏹", "🎣", "🥊", "🛹",
  "🚴", "🏃", "🧗", "🏊", "🤸", "🧘", "🎿", "⛷️",
  "🏂", "🏋️", "🚗", "🚕", "🚌", "🚎", "🏎️", "🚓",
  "🚑", "🚒", "✈️", "🚀", "🛸", "🚁", "⛵", "🚢",
  "🚂", "🗺️", "🏔️", "🏕️", "🏖️", "🏝️", "🗼", "🗽",
  // Objects and work.
  "⌚", "📱", "💻", "⌨️", "🖥️", "🖨️", "🖲️", "💾",
  "💿", "📷", "📹", "🎥", "📞", "☎️", "📺", "📻",
  "⏰", "⌛", "🔋", "🔌", "💡", "🔦", "📔", "📚",
  "📝", "✏️", "📌", "📎", "✂️", "🔑", "🔒", "🔓",
  "🛠️", "⚙️", "🧰", "🧲", "⚖️", "🔧", "🔨", "🧪",
  "💊", "💉", "🩺", "🧬", "🔬", "🔭", "📡", "🕯️",
]

// Bundled client-side sticker artworks (simple PNGs; served via the upload
// pipeline so they behave like any photo attachment). Emoji is the sticker the
// artwork depicts.
const STICKERS: { src: string; emoji: string }[] = [
  { src: new URL("../assets/stickers/heart.png", import.meta.url).toString(), emoji: "❤️" },
  { src: new URL("../assets/stickers/star.png", import.meta.url).toString(), emoji: "⭐" },
  { src: new URL("../assets/stickers/bolt.png", import.meta.url).toString(), emoji: "⚡" },
  { src: new URL("../assets/stickers/smile.png", import.meta.url).toString(), emoji: "😀" },
]

function fmtCoordinate(v: number): string {
  return v.toFixed(6)
}

/** HH:MM:SS-friendly elapsed for voice bubbles. */
function fmtDuration(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000))
  const m = Math.floor(s / 60)
  const r = s % 60
  return `${m}:${r.toString().padStart(2, "0")}`
}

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
  const [infoOpen, setInfoOpen] = useState(false)
  const [myPermissions, setMyPermissions] = useState<string[] | undefined>(undefined)
  const [discussionsEnabled, setDiscussionsEnabled] = useState(true)
  const canPost = myPermissions?.includes("can_post") ?? !isChannel
  // can_comment is separate from can_post on purpose. A channel holds can_post at
  // admin so it stays broadcast, but everyone may reply under a post — that is
  // the entire reason a subscriber would be there. Reading the two from separate
  // keys is what keeps the composer and the reply box from drifting together.
  const canReply = myPermissions?.includes("can_comment") ?? false
  const peerName = isSaved ? t("chats.savedMessages") : (chat.title ?? displayName(peer))
  const presence = peer ? presenceMap[peer.id] : undefined
  const peerTyping = peer ? typingMap[peer.id] === true : false

  const scrollRef = useRef<HTMLDivElement>(null)
  const stickRef = useRef(true)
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
  const draftTimerRef = useRef<number | undefined>(undefined)
  const draftRef = useRef(draft)
  draftRef.current = draft
  const [replyingTo, setReplyingTo] = useState<ViewMessage>()
  const [editing, setEditing] = useState<ViewMessage>()
  const [draftBeforeEdit, setDraftBeforeEdit] = useState("")
  const [fwdSource, setFwdSource] = useState<ViewMessage>()
  const [highlightId, setHighlightId] = useState<string>()
  // Rich-send popovers/composers.
  const [attachOpen, setAttachOpen] = useState(false)
  const [pickerOpen, setPickerOpen] = useState(false)
  const [pickerTab, setPickerTab] = useState<"emoji" | "sticker">("emoji")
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

  function persistDraft(text: string): void {
    chats.patchDraft(chat.id, text)
    void api.saveChatDraft(chat.id, text).catch(() => {
      /* draft is best-effort; the server value stays authoritative */
    })
  }

  // The panel loads on open rather than with the conversation, so opening a
  // group does not pay for the member list, the invite links, and the join queue
  // of a chat the user may never administer.
  function openInfo(): void {
    setInfoOpen(true)
    void chatInfo.load(chat.id)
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
      // Drop any in-flight location lookup: its callback would otherwise post a
      // pin into whichever chat this view has since been reused for.
      geoTokenRef.current++
      setLocating(false)
      // Flush any un-sent draft so the chat list keeps the last keystrokes.
      if (draftTimerRef.current) {
        window.clearTimeout(draftTimerRef.current)
        if (draftRef.current !== (chat.draft ?? "")) {
          void api.saveChatDraft(chat.id, draftRef.current).catch(() => {})
        }
      }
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
    setAttachOpen(false)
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
    if (!editing) scheduleDraftSave(next)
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
          onClick={() => (isGroup ? openInfo() : peer && onOpenProfile(peer))}
          className="flex min-w-0 items-center gap-3 rounded-lg p-1 text-left transition hover:bg-elevated/60"
          disabled={!isGroup && !peer}
          aria-label={isGroup ? t("group.settings") : t("conv.viewProfile", { name: peerName })}
        >
          <Avatar name={peerName} online={presence?.online} size="sm" />
          <div className="min-w-0">
            <div className="truncate text-sm font-semibold text-text">{peerName}</div>
            <div className={`truncate text-xs ${peerTyping ? "text-teal" : "text-muted"}`}>
              {headerPresence}
            </div>
          </div>
        </button>
        <button
          onClick={() => setSearchOpen(true)}
          className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
          aria-label={t("search.title")}
        >
          <I.SearchIcon />
        </button>
        {isGroup && (
          <button
            onClick={() => openInfo()}
            className="ml-auto rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
            aria-label={t("group.settings")}
          >
            <I.GearIcon />
          </button>
        )}
      </header>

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
        <div className="relative z-10">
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
                id={isChannel ? `post-${row.view.msg.id}` : undefined}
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
                  onOpenProfile={onOpenProfile}
                  onVotePoll={onVotePoll}
                  onClosePoll={onClosePoll}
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
        </div>
      </div>

      {canPost && (
      <footer className="border-t border-border px-4 py-3">
        {(uploading || uploadError || locating || locationError) && (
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
          <input
            ref={mediaRef}
            type="file"
            accept="image/*,video/*,audio/*"
            className="hidden"
            onChange={(e) => void onFilePicked(e)}
          />
          <div className="relative">
            <button
              onClick={() => setAttachOpen((o) => !o)}
              disabled={!!uploading || locating}
              className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text disabled:opacity-40"
              aria-label={t("conv.attach")}
              aria-expanded={attachOpen}
            >
              <I.PaperclipIcon className="h-4.5 w-4.5" />
            </button>
            {attachOpen && (
              <>
                <div className="fixed inset-0 z-30" onClick={() => setAttachOpen(false)} />
                <div className="absolute bottom-full left-0 z-40 mb-2 w-44 overflow-hidden rounded-xl border border-border bg-panel p-1 shadow-2xl">
                  <button
                    className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-sm text-text transition hover:bg-elevated"
                    onClick={() => {
                      setAttachOpen(false)
                      mediaRef.current?.click()
                    }}
                  >
                    <I.ImageIcon className="h-4 w-4 text-accent" />
                    {t("conv.attachMedia")}
                  </button>
                  <button
                    className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-sm text-text transition hover:bg-elevated"
                    onClick={() => {
                      setAttachOpen(false)
                      fileRef.current?.click()
                    }}
                  >
                    <I.FileIcon className="h-4 w-4 text-accent" />
                    {t("conv.attachFile")}
                  </button>
                  <button
                    className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-sm text-text transition hover:bg-elevated"
                    onClick={shareLocation}
                  >
                    <I.MapPinIcon className="h-4 w-4 text-accent" />
                    {t("conv.shareLocation")}
                  </button>
                  <button
                    className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-sm text-text transition hover:bg-elevated"
                    onClick={() => {
                      setAttachOpen(false)
                      setContactShareOpen(true)
                    }}
                  >
                    <I.PersonIcon className="h-4 w-4 text-accent" />
                    {t("conv.shareContact")}
                  </button>
                  <button
                    className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-sm text-text transition hover:bg-elevated"
                    onClick={() => {
                      setAttachOpen(false)
                      setPollComposerOpen(true)
                    }}
                  >
                    <I.PollIcon className="h-4 w-4 text-accent" />
                    {t("conv.attachPoll")}
                  </button>
                </div>
              </>
            )}
          </div>
          <div className="relative">
            <button
              onClick={() => setPickerOpen((o) => !o)}
              disabled={!!uploading || locating}
              className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text disabled:opacity-40"
              aria-label={t("conv.emojiTab")}
              aria-expanded={pickerOpen}
            >
              <I.SmileIcon className="h-4.5 w-4.5" />
            </button>
            {pickerOpen && (
              <>
                <div className="fixed inset-0 z-30" onClick={() => setPickerOpen(false)} />
                <div className="absolute bottom-full left-0 z-40 mb-2 w-80 overflow-hidden rounded-xl border border-border bg-panel shadow-2xl">
                  <div className="flex border-b border-border text-xs font-medium">
                    <button
                      className={`flex-1 px-3 py-2 transition ${pickerTab === "emoji" ? "text-accent" : "text-muted hover:text-text"}`}
                      onClick={() => setPickerTab("emoji")}
                    >
                      {t("conv.emojiTab")}
                    </button>
                    <button
                      className={`flex-1 px-3 py-2 transition ${pickerTab === "sticker" ? "text-accent" : "text-muted hover:text-text"}`}
                      onClick={() => setPickerTab("sticker")}
                    >
                      {t("conv.stickerTab")}
                    </button>
                  </div>
                  {pickerTab === "emoji" ? (
                    <div className="grid max-h-64 grid-cols-8 overflow-y-auto p-2">
                      {PICKER_EMOJI.map((em) => (
                        <button
                          key={em}
                          onClick={() => insertEmoji(em)}
                          className="rounded-lg p-1 text-xl transition hover:bg-elevated"
                          aria-label={t("conv.insertEmoji")}
                        >
                          {em}
                        </button>
                      ))}
                    </div>
                  ) : (
                    <div className="grid max-h-64 grid-cols-4 overflow-y-auto p-2">
                      {STICKERS.map((st) => (
                        <button
                          key={st.src}
                          onClick={() => void sendSticker(st)}
                          className="rounded-lg p-1.5 transition hover:bg-elevated"
                          aria-label={t("conv.sendSticker")}
                        >
                          <img
                            src={st.src}
                            alt={st.emoji}
                            className="h-16 w-16 rounded-lg object-contain"
                          />
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              </>
            )}
          </div>
          <textarea
            ref={taRef}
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
            {recording ? (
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
                  className={`flex h-9 shrink-0 items-center gap-1.5 rounded-full px-3 text-xs font-medium text-white transition-colors ${
                    recordPhase === "cancel" ? "bg-danger" : "bg-accent"
                  }`}
                >
                  <span className="h-2 w-2 animate-pulse rounded-full bg-white" />
                  {t(recordPhase === "cancel" ? "conv.releaseToCancel" : "conv.recording")}
                  <span className="tabular-nums">{fmtDuration(recordElapsed)}</span>
                </div>
              </div>
            ) : (
              <button
                disabled={!!uploading}
                className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text disabled:opacity-40"
                aria-label={
                  recordMode === "voice" ? t("conv.holdToRecord") : t("conv.holdToRecordVideo")
                }
                title={recordMode === "voice" ? t("conv.recordModeVoice") : t("conv.recordModeVideo")}
                tabIndex={-1}
              >
                {recordMode === "video" ? <I.VideoIcon className="h-4.5 w-4.5" /> : <I.MicIcon className="h-4.5 w-4.5" />}
              </button>
            )}
          </div>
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
      )}

      {!canPost && (
        <footer className="border-t border-border px-4 py-3 text-center text-xs text-muted">
          {/* A channel subscriber can read and comment but not post. Saying so is
              better than an empty box that silently refuses every send. */}
          {t("group.cannotPost")}
        </footer>
      )}

      {infoOpen && isGroup && <GroupInfoDialog onClose={() => setInfoOpen(false)} />}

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
  onOpenProfile,
  onVotePoll,
  onClosePoll,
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
  onOpenProfile: (peer: User) => void
  onVotePoll: (view: ViewMessage, optionId: number) => void
  onClosePoll: (view: ViewMessage) => void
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
    : `relative max-w-full rounded-2xl px-3.5 py-2 ${
        mine ? "bg-accent text-accent-ink rounded-br-md" : "border border-border bg-panel text-text rounded-bl-md"
      }`
  const metaClass = mine && !roundVideo ? "text-accent-ink/70" : "text-muted"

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
          className={`${shellClass} ${optimistic ? "opacity-70" : ""}`}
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
            <div className={`mb-1 flex items-center gap-1 text-[10px] font-semibold uppercase tracking-wide ${metaClass}`}>
              <I.ForwardIcon className="h-3 w-3 shrink-0" />
              {t("conv.forwarded")}
            </div>
          )}
          <BubbleContent
            msg={msg}
            text={text}
            media={media}
            mine={mine}
            user={user}
            onOpenPhoto={onOpenPhoto}
            onOpenProfile={onOpenProfile}
            onVotePoll={(optionId) => onVotePoll(view, optionId)}
            onClosePoll={() => onClosePoll(view)}
          />
          <div className={`mt-1 flex items-center justify-end gap-1 text-[11px] ${metaClass}`}>
            {isPinned && <I.PinIcon className={`h-3 w-3 ${mine && !roundVideo ? "text-accent-ink/90" : "text-accent"}`} />}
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
  user,
  onOpenPhoto,
  onOpenProfile,
  onVotePoll,
  onClosePoll,
}: {
  msg: ViewMessage["msg"]
  text: string
  media: ReturnType<typeof msgMedia>
  mine: boolean
  user: User
  onOpenPhoto: (fileId: string) => void
  onOpenProfile: (peer: User) => void
  onVotePoll: (optionId: number) => void
  onClosePoll: () => void
}) {
  const { t } = useTranslation()
  const deleted = msg.deletedAt !== undefined && msg.deletedAt > 0n
  const entities = contentEntities(msg)
  const content = msg.content?.type
  if (!deleted) {
    if (content?.case === "video") {
      const video = content.value
      return <RoundVideoBubble file={video.file as FileShape} durationMs={video.durationMs} />
    }
    if (content?.case === "voice") {
      const voice = content.value
      return <VoiceBubble file={voice.file as FileShape} durationMs={voice.durationMs} mine={mine} />
    }
    if (content?.case === "sticker") {
      const sticker = content.value
      return <StickerBubble file={sticker.file as FileShape} alt={sticker.emoji || t("helper.sticker")} />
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
          <div className="flex items-center gap-2 pr-2 text-sm">
            <I.PaperclipIcon className="h-4 w-4 shrink-0" />
            <div className="min-w-0">
              <div className="truncate font-medium">{t("conv.file")}</div>
              <div className="text-xs opacity-70">{fmtBytes(0n)}</div>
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
function RoundVideoBubble({ file, durationMs }: { file: FileShape; durationMs: number }) {
  const { t } = useTranslation()
  const thumbId = file.thumbnailFileId
  const [poster, setPoster] = useState<string>()
  const [videoUrl, setVideoUrl] = useState<string>()
  const [loading, setLoading] = useState(false)
  const [playing, setPlaying] = useState(false)
  const [failed, setFailed] = useState(false)
  const videoRef = useRef<HTMLVideoElement>(null)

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

  async function play(): Promise<void> {
    if (videoUrl) {
      await videoRef.current?.play().catch(() => undefined)
      return
    }
    setLoading(true)
    try {
      const url = await api.fileBlobUrl(file.id)
      setVideoUrl(url)
    } catch {
      setFailed(true)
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
      <div className="relative aspect-square w-40 shrink-0 sm:w-48">
        {/*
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
            autoPlay
            playsInline
            loop
            // The feed is a scrolling list; a playing clip is the only thing
            // here allowed to move, and it stops as soon as it scrolls away.
            onPlay={() => setPlaying(true)}
            onPause={() => setPlaying(false)}
            onError={() => setFailed(true)}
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

        {failed ? (
          <div className="absolute inset-0 flex items-center justify-center rounded-full bg-elevated/70 text-muted">
            <I.VideoIcon className="h-6 w-6 opacity-60" />
          </div>
        ) : !playing ? (
          <button
            type="button"
            onClick={() => void play()}
            disabled={loading}
            aria-label={t("conv.playVideo")}
            className="absolute inset-0 flex items-center justify-center rounded-full bg-black/25 transition hover:bg-black/35 disabled:opacity-60"
          >
            <span className="flex h-11 w-11 items-center justify-center rounded-full bg-black/55 text-white backdrop-blur">
              <I.PlayIcon className="h-5 w-5 translate-x-px" />
            </span>
          </button>
        ) : null}

        {durationMs > 0 && (
          // Centred on the lower edge rather than tucked in a corner: a corner
          // pill cannot sit inside a circle without either clipping or visibly
          // overhanging, whereas the bottom centre of a disc is the one place
          // the curvature leaves room for it.
          <span className="absolute bottom-1 left-1/2 -translate-x-1/2 rounded-full bg-black/65 px-1.5 py-0.5 text-[10px] font-medium tabular-nums text-white">
            {fmtDuration(durationMs)}
          </span>
        )}
      </div>
      {file.name && <span className="max-w-44 truncate text-xs text-muted">{file.name}</span>}
    </div>
  )
}

function VoiceBubble({
  file,
  durationMs,
  mine,
}: {
  file: FileShape
  durationMs: number
  mine: boolean
}) {
  const { t } = useTranslation()
  const { url, blob, failed: urlFailed, retry } = useFileUrl(file.id)
  const audioRef = useRef<HTMLAudioElement>(null)
  const [playing, setPlaying] = useState(false)
  const [mediaError, setMediaError] = useState(false)
  const [elapsed, setElapsed] = useState(0)
  const [mediaDuration, setMediaDuration] = useState<number>(durationMs || 0)
  const shown = mediaDuration > 0 ? mediaDuration : durationMs
  const pct = shown > 0 ? Math.min(100, (elapsed * 1000) / shown) : 0
  const playbackFailed = urlFailed || mediaError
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
    const audio = audioRef.current
    if (!audio) return
    if (playing) {
      audio.pause()
      return
    }
    if (!url) {
      if (urlFailed) retry()
      return
    }
    if (mediaError && audio.error) audio.load()
    setMediaError(false)
    void audio.play().catch(() => {
      setMediaError(true)
      setPlaying(false)
    })
  }

  function seek(e: React.MouseEvent<HTMLDivElement>): void {
    e.stopPropagation()
    const audio = audioRef.current
    if (!audio || !url || shown <= 0) return
    const rect = e.currentTarget.getBoundingClientRect()
    const ratio = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width))
    audio.currentTime = (ratio * shown) / 1000
    setElapsed(audio.currentTime)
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
      <audio
        ref={audioRef}
        preload="metadata"
        src={url}
        onError={() => {
          setPlaying(false)
          setMediaError(true)
        }}
        onLoadedMetadata={(e) => {
          const d = e.currentTarget.duration
          if (d && Number.isFinite(d) && d > 0) setMediaDuration(Math.round(d * 1000))
          setMediaError(false)
        }}
        onCanPlay={() => setMediaError(false)}
        onTimeUpdate={(e) => setElapsed(e.currentTarget.currentTime)}
        onPlay={() => setPlaying(true)}
        onPause={() => setPlaying(false)}
        onEnded={() => {
          setPlaying(false)
          setElapsed(0)
        }}
      />
      <button
        onClick={(e) => {
          e.stopPropagation()
          toggle()
        }}
        disabled={!url && !urlFailed}
        className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-white/20 text-white transition hover:brightness-110 disabled:opacity-40"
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
      <span className={`shrink-0 text-[11px] tabular-nums ${mine ? "text-accent-ink/70" : "text-muted"}`}>
        {fmtDuration(shown - elapsed * 1000)}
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
      className={`flex w-full min-w-44 max-w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-sm transition disabled:cursor-wait disabled:opacity-60 ${mine ? "hover:bg-white/10" : "hover:bg-elevated"}`}
    >
      <I.PaperclipIcon className="h-4 w-4 shrink-0" />
      <div className="min-w-0 flex-1">
        <div className="truncate font-medium">{label}</div>
        <div className="text-xs opacity-70">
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
  const dim = mine ? "text-accent-ink/70" : "text-muted"
  return (
    <div className={`flex min-w-44 max-w-full items-start gap-2.5 ${mine ? "text-accent-ink" : "text-text"}`}>
      <I.MapPinIcon
        className={`mt-0.5 h-5 w-5 shrink-0 ${mine ? "text-accent-ink/80" : "text-accent"}`}
      />
      <div className="min-w-0">
        <div className="truncate text-sm font-medium">{name || t("helper.location")}</div>
        <div className={`text-xs tabular-nums ${dim}`}>
          {fmtCoordinate(lat)}, {fmtCoordinate(lng)}
        </div>
        <a
          href={`https://maps.google.com/?q=${lat},${lng}`}
          target="_blank"
          rel="noreferrer"
          onClick={(e) => e.stopPropagation()}
          className="mt-0.5 inline-block text-xs underline underline-offset-2 hover:opacity-80"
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
        mine ? "hover:bg-white/10" : "hover:bg-elevated"
      } disabled:cursor-default`}
      aria-label={t("conv.viewProfile", { name })}
    >
      <Avatar name={name} size="md" />
      <span className="min-w-0">
        <span className="block truncate text-sm font-medium">{name}</span>
        <span className={`block truncate text-xs ${mine ? "text-accent-ink/70" : "text-muted"}`}>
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
  const dim = mine ? "text-accent-ink/70" : "text-muted"
  const total = Number(poll.totalVotes ?? 0n)
  const cast = poll.options.some((o) => o.mine)
  return (
    <div className={`min-w-56 max-w-xs ${mine ? "text-accent-ink" : "text-text"}`}>
      <div className="flex items-start gap-2">
        <I.PollIcon className="mt-0.5 h-4 w-4 shrink-0" />
        <div className="min-w-0">
          <div className="break-words text-sm font-semibold leading-snug">{poll.question}</div>
          <div className={`text-[11px] ${dim}`}>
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
              className={`relative overflow-hidden rounded-lg border px-2.5 py-1.5 text-left text-xs transition ${
                opt.mine
                  ? "border-accent font-semibold"
                  : mine
                    ? "border-white/25 hover:bg-white/10"
                    : "border-border hover:bg-elevated"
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
        <div className={`mt-2 flex items-center gap-1 text-xs ${dim}`}>
          <I.CloseIcon className="h-3 w-3" /> {t("conv.closed")}
        </div>
      ) : (
        <div className={`mt-2 flex items-center justify-between text-xs ${dim}`}>
          <span>{cast ? t("conv.removeVote") : t("conv.voteOne")}</span>
          {ownerIsYou && (
            <button
              onClick={onClose}
              className="rounded p-0.5 underline underline-offset-2 transition hover:opacity-80"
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

/** Contact picker for the share-a-contact composer flow. */
function ContactShareModal({
  title,
  empty,
  all,
  busyFromPicker,
  onDismiss,
  onPick,
}: {
  title: string
  empty: string
  all: string
  busyFromPicker: boolean
  onDismiss: () => void
  onPick: (userId: string) => void
}) {
  const { t } = useTranslation()
  const [contacts, setContacts] = useState<User[]>([])
  const [q, setQ] = useState("")
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string>()
  useEffect(() => {
    let alive = true
    api
      .listContacts()
      .then((list) => {
        if (alive) setContacts(list)
      })
      .catch(() => {
        if (alive) setError(empty)
      })
      .finally(() => {
        if (alive) setLoading(false)
      })
    return () => {
      alive = false
    }
  }, [empty])
  const needle = q.trim().toLowerCase()
  const filtered = needle
    ? contacts.filter((c) => displayName(c).toLowerCase().includes(needle))
    : contacts
  return (
    <div
      className="fixed inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
      onClick={onDismiss}
      data-contact-picker
    >
      <div
        className="flex max-h-[70vh] w-full max-w-sm flex-col overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between border-b border-border px-4 py-3">
          <h2 className="text-sm font-semibold">{title}</h2>
          <button
            onClick={onDismiss}
            aria-label={title}
            className="rounded p-1 text-muted transition hover:bg-elevated hover:text-text"
          >
            <I.CloseIcon className="h-4 w-4" />
          </button>
        </div>
        <div className="border-b border-border p-3">
          <input
            autoFocus
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder={all}
            className="w-full rounded-lg border border-border bg-elevated px-3 py-1.5 text-sm text-text outline-none placeholder:text-muted/70"
          />
        </div>
        <div className="flex-1 overflow-y-auto p-2">
          {loading && <p className="p-3 text-center text-sm text-muted">{t("conv.loading")}</p>}
          {error && !loading && <p className="p-3 text-center text-sm text-danger">{error}</p>}
          {!loading && !error && filtered.length === 0 && (
            <p className="p-3 text-center text-sm text-muted">{empty}</p>
          )}
          {filtered.map((c) => (
            <button
              key={c.id}
              disabled={busyFromPicker}
              onClick={() => onPick(c.id)}
              className="flex w-full items-center gap-2.5 rounded-lg p-2 text-left transition hover:bg-elevated disabled:opacity-40"
            >
              <Avatar name={displayName(c)} size="sm" />
              <span className="min-w-0">
                <span className="block truncate text-sm text-text">{displayName(c)}</span>
                <span className="block truncate text-xs text-muted">@{c.username}</span>
              </span>
            </button>
          ))}
        </div>
      </div>
    </div>
  )
}

/** Composer for sending a poll: question, options, anonymity toggle. */
function PollComposerModal({
  title,
  questionPlaceholder,
  optionPlaceholder,
  addOption,
  anonymous,
  voteBtn,
  busy,
  onDismiss,
  onSubmit,
}: {
  title: string
  questionPlaceholder: string
  optionPlaceholder: string
  addOption: string
  anonymous: string
  voteBtn: string
  busy: boolean
  onDismiss: () => void
  onSubmit: (poll: { question: string; options: string[]; anonymous: boolean }) => void
}) {
  const { t } = useTranslation()
  const [question, setQuestion] = useState("")
  const [options, setOptions] = useState(["", ""])
  const [isAnonymous, setIsAnonymous] = useState(false)
  const valid = question.trim().length > 0 && options.filter((o) => o.trim()).length >= 2
  function submit(): void {
    onSubmit({
      question: question.trim(),
      options: options.map((o) => o.trim()).filter(Boolean),
      anonymous: isAnonymous,
    })
  }
  return (
    <div
      className="fixed inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
      onClick={onDismiss}
      data-poll-picker
    >
      <div
        className="flex max-h-[80vh] w-full max-w-sm flex-col overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between border-b border-border px-4 py-3">
          <h2 className="text-sm font-semibold">{title}</h2>
          <button
            onClick={onDismiss}
            aria-label={title}
            className="rounded p-1 text-muted transition hover:bg-elevated hover:text-text"
          >
            <I.CloseIcon className="h-4 w-4" />
          </button>
        </div>
        <div className="flex-1 overflow-y-auto p-4">
          <input
            autoFocus
            value={question}
            onChange={(e) => setQuestion(e.target.value)}
            maxLength={200}
            placeholder={questionPlaceholder}
            className="w-full rounded-lg border border-border bg-elevated px-3 py-2 text-sm text-text outline-none placeholder:text-muted/70"
          />
          <div className="mt-3 flex flex-col gap-2">
            {options.map((opt, i) => (
              <div key={i} className="flex items-center gap-2">
                <input
                  value={opt}
                  onChange={(e) =>
                    setOptions((opts) => opts.map((o, j) => (j === i ? e.target.value : o)))
                  }
                  maxLength={80}
                  placeholder={optionPlaceholder}
                  className="flex-1 rounded-lg border border-border bg-elevated px-3 py-2 text-sm text-text outline-none placeholder:text-muted/70"
                />
                {options.length > 2 && (
                  <button
                    onClick={() => setOptions((opts) => opts.filter((_, j) => j !== i))}
                    disabled={busy}
                    aria-label={title}
                    className="rounded p-1 text-muted transition hover:bg-elevated hover:text-danger disabled:opacity-40"
                  >
                    <I.CloseIcon className="h-4 w-4" />
                  </button>
                )}
              </div>
            ))}
          </div>
          {options.length < 10 && (
            <button
              onClick={() => setOptions((opts) => [...opts, ""])}
              disabled={busy}
              className="mt-2 flex items-center gap-1 rounded-lg px-2 py-1 text-xs text-accent transition hover:bg-elevated disabled:opacity-40"
            >
              <I.PlusIcon className="h-3.5 w-3.5" /> {addOption}
            </button>
          )}
          <label className="mt-3 flex items-center gap-2 text-sm text-text">
            <input
              type="checkbox"
              checked={isAnonymous}
              onChange={(e) => setIsAnonymous(e.target.checked)}
              disabled={busy}
              className="h-4 w-4 accent-[var(--color-accent)]"
            />
            {anonymous}
          </label>
        </div>
        <div className="flex gap-2 border-t border-border p-3">
          <button
            onClick={onDismiss}
            className="flex-1 rounded-lg py-2 text-sm font-medium text-muted transition hover:bg-elevated hover:text-text"
          >
            {t("conv.cancelEdit")}
          </button>
          <button
            onClick={submit}
            disabled={!valid || busy}
            className="flex-1 rounded-lg bg-accent py-2 text-sm font-semibold text-accent-ink transition hover:brightness-110 disabled:opacity-40"
          >
            {voteBtn}
          </button>
        </div>
      </div>
    </div>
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