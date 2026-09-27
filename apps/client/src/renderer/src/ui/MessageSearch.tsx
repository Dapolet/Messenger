import { useEffect, useMemo, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { Message, User } from "@bloom/shared"
import * as api from "../api"
import { fmtChatTime, isSelf, msgExcerpt } from "./helpers"
import { Avatar } from "./Avatar"
import * as I from "./icons"

const DEBOUNCE_MS = 220
const PAGE = 50

interface Hit {
  msg: Message
}

/**
 * Splits an excerpt around the query so the match can be emphasised.
 *
 * The server highlights nothing, and rendering the raw excerpt would leave the
 * user hunting for the term in a wall of text. Only the first match is
 * emphasised: a one-line excerpt has at most one worth pointing at.
 */
export function highlight(excerpt: string, query: string): [string, string, string] {
  const q = query.trim()
  if (!q) return [excerpt, "", ""]
  const at = excerpt.toLowerCase().indexOf(q.toLowerCase())
  if (at < 0) return [excerpt, "", ""]
  return [excerpt.slice(0, at), excerpt.slice(at, at + q.length), excerpt.slice(at + q.length)]
}

/**
 * In-chat full-text search panel.
 *
 * Results are the server's newest-first page and `before_seq` walks backwards
 * from the last hit, so "load more" appends rather than replaces. Picking a hit
 * closes the panel and asks the conversation to scroll to that message.
 *
 * The query reaches the same index the global palette uses, so a filename typed
 * here finds the attachment that carries it.
 */
export function MessageSearch({
  chatId,
  self,
  onPick,
  onClose,
}: {
  chatId: string
  self: User
  onPick: (seq: bigint) => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState("")
  const [hits, setHits] = useState<Hit[]>([])
  const [busy, setBusy] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState<string | undefined>(undefined)
  const inputRef = useRef<HTMLInputElement>(null)

  const q = query.trim()

  useEffect(() => {
    inputRef.current?.focus()
  }, [])

  useEffect(() => {
    if (!q) {
      setHits([])
      setBusy(false)
      setError(undefined)
      return
    }
    let alive = true
    setBusy(true)
    setError(undefined)
    const timer = window.setTimeout(() => {
      void api
        .chatSearch(chatId, q, undefined, PAGE)
        .then((page) => {
          if (alive) setHits(page.messages.map((msg) => ({ msg })))
        })
        .catch(() => {
          if (alive) setError(t("search.failed"))
        })
        .finally(() => {
          if (alive) setBusy(false)
        })
    }, DEBOUNCE_MS)
    return () => {
      alive = false
      window.clearTimeout(timer)
    }
  }, [chatId, q, t])

  async function loadMore(): Promise<void> {
    const last = hits[hits.length - 1]
    if (!last || loadingMore) return
    setLoadingMore(true)
    try {
      const page = await api.chatSearch(chatId, q, last.msg.seq, PAGE)
      // Dedupe on merge: the cursor is exclusive, but a message that arrived
      // between the two requests can shift the window and repeat a row.
      const seen = new Set(hits.map((h) => h.msg.id))
      setHits((prev) => [...prev, ...page.messages.filter((m) => !seen.has(m.id)).map((msg) => ({ msg }))])
    } catch {
      setError(t("search.failed"))
    } finally {
      setLoadingMore(false)
    }
  }

  const rendered = useMemo(
    () => hits.map((h) => ({ msg: h.msg, parts: highlight(msgExcerpt(h.msg), q) })),
    [hits, q],
  )

  return (
    <div
      className="absolute inset-0 z-30 flex flex-col bg-bg/95 backdrop-blur-sm"
      role="dialog"
      aria-label={t("search.title")}
    >
      <div className="flex items-center gap-2 border-b border-border px-4 py-3">
        <input
          ref={inputRef}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              e.preventDefault()
              onClose()
            }
          }}
          placeholder={t("search.placeholder")}
          aria-label={t("search.placeholder")}
          className="flex-1 bg-transparent text-sm text-text outline-none placeholder:text-muted/60"
        />
        <button
          onClick={onClose}
          className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
          aria-label={t("common.close")}
        >
          <I.CloseIcon className="h-4 w-4" />
        </button>
      </div>

      <div className="flex-1 overflow-y-auto px-2 py-2">
        {!q ? (
          <p className="px-2 py-6 text-center text-sm text-muted">{t("search.hint")}</p>
        ) : error ? (
          <p className="px-2 py-6 text-center text-sm text-danger">{error}</p>
        ) : busy && hits.length === 0 ? (
          <p className="px-2 py-6 text-center text-sm text-muted">{t("search.searching")}</p>
        ) : hits.length === 0 ? (
          <p className="px-2 py-6 text-center text-sm text-muted">{t("search.empty")}</p>
        ) : (
          <>
            {rendered.map(({ msg, parts }) => (
              <button
                key={msg.id}
                onClick={() => onPick(msg.seq)}
                className="flex w-full items-start gap-3 rounded-xl px-2 py-2 text-left transition hover:bg-elevated"
              >
                <Avatar name={isSelf(msg, self.id) ? t("search.you") : t("search.someone")} size="sm" />
                <div className="min-w-0 flex-1">
                  <div className="flex items-baseline justify-between gap-2">
                    <span className="truncate text-xs font-medium text-muted">
                      {isSelf(msg, self.id) ? t("search.you") : t("search.someone")}
                    </span>
                    <span className="shrink-0 text-[11px] text-muted">
                      {fmtChatTime(new Date(Number(msg.createdAt)))}
                    </span>
                  </div>
                  <p className="truncate text-sm text-text">
                    {parts[0]}
                    {parts[1] && <mark className="rounded bg-accent/30 px-0.5 text-text">{parts[1]}</mark>}
                    {parts[2]}
                  </p>
                </div>
              </button>
            ))}
            {hits.length >= PAGE && (
              <button
                onClick={() => void loadMore()}
                disabled={loadingMore}
                className="mt-2 w-full rounded-lg py-2 text-sm text-accent transition hover:bg-elevated disabled:opacity-50"
              >
                {loadingMore ? t("search.loadingMore") : t("search.loadMore")}
              </button>
            )}
          </>
        )}
      </div>
    </div>
  )
}
