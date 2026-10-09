/**
 * The conversation's own overlays: contact sharing, poll composing, and the
 * photo lightbox.
 *
 * All three are now `Dialog` (or, for the lightbox, a trapped full-bleed panel)
 * rather than hand-rolled scrims. Before this move two of them had no
 * `role="dialog"` at all, and in the poll composer the dialog close and the
 * remove-option button were both labelled with the dialog's own title, so a
 * screen reader offered two identically-named buttons.
 */
import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User, File as FileShape } from "@bloom/shared"
import type { ViewMessage } from "../../stores"
import { displayName } from "../helpers"
import * as api from "../../api"
import { Avatar } from "../Avatar"
import {
  Button,
  Dialog,
  IconButton,
  TextField,
  useEscape,
  useFocusTrap,
} from "../primitives"
import * as I from "../icons"

export function ContactShareModal({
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
  // These `data-*` markers are dead: nothing in the app queries for them. They
  // are kept because they are the only thing distinguishing this picker from a
  // generic dialog in devtools, and removing them is a separate cleanup.
  return (
    <div data-contact-picker className="contents">
      <Dialog onClose={onDismiss} label={title} size="sm" className="max-h-[70vh]">
        <Dialog.Header title={title} onClose={onDismiss} />
        <div className="border-b border-border p-3">
          <TextField
            autoFocus
            value={q}
            onChange={setQ}
            placeholder={all}
            aria-label={all}
          />
        </div>
        <Dialog.Body className="p-2">
          {loading && <p className="p-3 text-center text-body text-muted">{t("conv.loading")}</p>}
          {error && !loading && <p className="p-3 text-center text-body text-danger">{error}</p>}
          {!loading && !error && filtered.length === 0 && (
            <p className="p-3 text-center text-body text-muted">{empty}</p>
          )}
          {filtered.map((c) => (
            <button
              key={c.id}
              disabled={busyFromPicker}
              onClick={() => onPick(c.id)}
              className="flex w-full items-center gap-2.5 rounded-control p-2 text-left transition hover:bg-elevated active:bg-elevated disabled:opacity-40"
            >
              <Avatar name={displayName(c)} size="sm" />
              <span className="min-w-0">
                <span className="block truncate text-body text-text">{displayName(c)}</span>
                <span className="block truncate text-meta text-muted">@{c.username}</span>
              </span>
            </button>
          ))}
        </Dialog.Body>
      </Dialog>
    </div>
  )
}

/** Composer for sending a poll: question, options, anonymity toggle. */
export function PollComposerModal({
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
  // Dead marker; see ContactShareModal.
  return (
    <div data-poll-picker className="contents">
      <Dialog onClose={onDismiss} label={title} size="sm" className="max-h-[80vh]">
        <Dialog.Header title={title} onClose={onDismiss} />
        <Dialog.Body className="flex flex-col gap-3">
          <TextField
            autoFocus
            value={question}
            onChange={setQuestion}
            maxLength={200}
            placeholder={questionPlaceholder}
            aria-label={questionPlaceholder}
          />
          <div className="flex flex-col gap-2">
            {options.map((opt, i) => (
              <div key={i} className="flex items-center gap-2">
                <TextField
                  value={opt}
                  onChange={(v) =>
                    setOptions((opts) => opts.map((o, j) => (j === i ? v : o)))
                  }
                  maxLength={80}
                  placeholder={optionPlaceholder}
                  aria-label={t("conv.pollOptionPlaceholder", { n: i + 1 })}
                />
                {options.length > 2 && (
                  <IconButton
                    onClick={() => setOptions((opts) => opts.filter((_, j) => j !== i))}
                    disabled={busy}
                    label={t("conv.removeOption", { n: i + 1 })}
                    variant="danger"
                    className="hover:bg-elevated active:bg-elevated"
                  >
                    <I.CloseIcon className="h-4 w-4" />
                  </IconButton>
                )}
              </div>
            ))}
          </div>
          {options.length < 10 && (
            <Button
              onClick={() => setOptions((opts) => [...opts, ""])}
              disabled={busy}
              variant="ghost"
              size="sm"
              className="self-start text-accent"
            >
              <I.PlusIcon className="h-3.5 w-3.5" /> {addOption}
            </Button>
          )}
          <label className="flex items-center gap-2 text-body text-text">
            <input
              type="checkbox"
              checked={isAnonymous}
              onChange={(e) => setIsAnonymous(e.target.checked)}
              disabled={busy}
              className="h-4 w-4 accent-[var(--color-accent)]"
            />
            {anonymous}
          </label>
        </Dialog.Body>
        <Dialog.Footer className="p-3">
          <Button onClick={onDismiss} className="flex-1">
            {t("conv.cancelEdit")}
          </Button>
          <Button
            variant="primary"
            onClick={submit}
            disabled={!valid || busy}
            className="flex-1"
          >
            {voteBtn}
          </Button>
        </Dialog.Footer>
      </Dialog>
    </div>
  )
}

/** Full-screen photo lightbox over opened photos, ordered like the thread. */
export function PhotoGallery({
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
  const galleryRef = useRef<HTMLDivElement>(null)
  // A lightbox with no trap means Tab walks out into the conversation behind,
  // which is still mounted and still readable.
  useFocusTrap(galleryRef, true)
  useEscape(true, onClose)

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
      ref={galleryRef}
      className="fixed inset-0 z-50 flex flex-col bg-black/90"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
      data-gallery
      role="dialog"
      aria-modal="true"
      // Had aria-modal but no name, so it announced only "dialog".
      aria-label={t("conv.galleryLabel", { n: startIndex + 1, total: photos.length })}
    >
      <header className="flex items-center justify-between gap-3 px-4 py-3 text-body text-white/80">
        <span className="truncate">
          {isMine(photo.msg) ? t("common.you") : peerName}
          <span className="mx-2 text-white/40">·</span>
          {startIndex + 1}/{photos.length}
        </span>
        <IconButton
          onClick={onClose}
          label={t("common.close")}
          className="text-white/80 hover:bg-white/10 active:bg-white/10 hover:text-white active:text-white"
        >
          <I.CloseIcon className="h-5 w-5" />
        </IconButton>
      </header>
      <div className="flex min-h-0 flex-1 items-center justify-center px-2" onClick={(e) => e.stopPropagation()}>
        {photos.length > 1 && (
          <button
            onClick={() => onNavigate((startIndex - 1 + photos.length) % photos.length)}
            className="absolute left-2 rounded-full bg-white/10 p-2 text-white/90 transition hover:bg-white/25 active:bg-white/25"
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
            className="absolute right-2 rounded-full bg-white/10 p-2 text-white/90 transition hover:bg-white/25 active:bg-white/25"
            aria-label={t("conv.galleryNext")}
          >
            <I.ChevronRightIcon className="h-5 w-5" />
          </button>
        )}
      </div>
      {caption && (
        <footer onClick={(e) => e.stopPropagation()} className="px-6 pb-5 pt-2 text-center text-body text-white/90">
          {caption}
        </footer>
      )}
    </div>
  )
}

// The virtualized list alternates message rows with an optional unread
// divider; keys stay stable (message ids) so prepend keeps scroll state sane.
