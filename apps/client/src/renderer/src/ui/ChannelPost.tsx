import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import { create } from "@bufbuild/protobuf"
import { SendMessageSchema, type Message as MessageShape } from "@bloom/shared"
import * as api from "../api"
import { messagesStore, useStore } from "../stores"
import { msgExcerpt, displayName } from "./helpers"
import { Button } from "./primitives"
import * as I from "./icons"

/**
 * How many replies one page holds.
 *
 * Discussion depth is the bound on how large this needs to be — replies cannot
 * nest, so a page is a flat list — while the load-older affordance keeps a long
 * discussion from being a wall. A full page is treated as "there may be more",
 * so a discussion of exactly this length shows one harmless extra click.
 */
const REPLY_PAGE = 50

/**
 * The affordances under a channel post: how many people have seen it, and the
 * discussion hanging off it.
 *
 * The discussion expands in place, under the post, rather than opening a
 * separate chat. A reply is an ordinary message in the channel's own stream, so
 * there is no second conversation to navigate to and no chat-list entry that
 * nobody remembers joining — clicking a comment count used to take you out of the
 * channel entirely, and coming back lost your place.
 *
 * Both numbers belong to the server. Views are deduplicated per viewer, so the
 * beacon fires once when the post settles into view and a `counted: false` reply
 * is a success, not a failure. The reply count is derived from the channel's
 * messages at read time, so there is no denormalized total here to reconcile.
 */
export function ChannelPostFooter({
  chatId,
  post,
  canReply,
  discussionsEnabled,
  onDiscussionsDisabled,
}: {
  chatId: string
  post: MessageShape
  /**
   * Whether the caller holds can_comment. Undefined means the permission fetch
   * has not landed, which reads as false: a member is never briefly offered a
   * reply the server will refuse.
   */
  canReply: boolean
  /** False hides the composer but leaves existing replies readable. */
  discussionsEnabled: boolean
  /**
   * Called when a reply is refused because discussions were switched off after
   * this footer rendered. The parent re-reads the channel so the rest of the
   * surface converges instead of leaving a composer that will fail every time.
   */
  onDiscussionsDisabled?: () => void
}) {
  const { t } = useTranslation()
  const [views, setViews] = useState<number>(post.viewCount)
  const [count, setCount] = useState<number>(post.commentCount)
  const [expanded, setExpanded] = useState(false)
  const beaconed = useRef(false)

  // The beacon watches this element rather than a document lookup by id: the id
  // would have to be minted in a parent that knows nothing about views, and a
  // chat with two panes open would let one post's footer observe the other's
  // element. A ref is the element itself, so there is nothing to keep in sync.
  const elRef = useRef<HTMLDivElement>(null)

  // A post re-rendered from a newer page carries newer counts; take them. This
  // is the only place the count is refreshed from props, so a reply that arrived
  // over the socket is reconciled here rather than double-counted.
  useEffect(() => {
    setViews(post.viewCount)
    setCount(post.commentCount)
  }, [post.viewCount, post.commentCount])

  const beacon = useCallback(() => {
    if (beaconed.current) return
    beaconed.current = true
    void api
      .recordView(chatId, post.id)
      .then((res) => setViews(res.viewCount))
      .catch(() => {
        // A missed beacon is not worth interrupting anyone over. Resetting the
        // guard means the next time the post scrolls into view it retries.
        beaconed.current = false
      })
  }, [chatId, post.id])

  useEffect(() => {
    // Observed rather than fired on mount: a channel can hold hundreds of posts
    // and only a window of them is mounted, so counting on mount would count
    // posts the reader never actually scrolled to.
    const el = elRef.current
    if (!el || typeof IntersectionObserver === "undefined") return
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) beacon()
      },
      { threshold: 0.5 },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [beacon])

  // A channel with discussions switched off shows no affordance at all, because
  // there is nothing to start and nothing to read. One that already has replies
  // keeps them readable: turning a switch off is not a deletion, and hiding
  // history that exists would be the one outcome the admin did not ask for.
  const showDiscussion = discussionsEnabled || count > 0

  return (
    <div ref={elRef} className="mt-1 pl-1">
      <div className="flex items-center gap-3 text-meta text-muted">
        <span>{t("group.views", { count: views })}</span>
        {showDiscussion && (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => setExpanded((v) => !v)}
            aria-expanded={expanded}
            className="px-1.5 hover:bg-elevated active:bg-elevated"
          >
            <I.ReplyIcon className="h-3.5 w-3.5" />
            {count === 0 ? t("group.newThread") : t("group.comments", { count })}
          </Button>
        )}
      </div>

      {expanded && (
        <ReplyThread
          chatId={chatId}
          post={post}
          canReply={canReply && discussionsEnabled}
          discussionsEnabled={discussionsEnabled}
          onCount={setCount}
          onDiscussionsDisabled={onDiscussionsDisabled}
        />
      )}
    </div>
  )
}

/**
 * The expanded discussion: the replies under a post, and a composer for adding
 * one.
 *
 * Replies are fetched on mount rather than preloaded for every post, because a
 * channel can hold hundreds of posts and almost none of them are open at once.
 * A reply that arrives while this is open arrives over the normal channel
 * stream, so it is already in the message store; the count prop is what tells
 * the footer to re-render, and this list is refreshed from the store's copy
 * rather than duplicating the realtime path.
 */
/**
 * Resolves display names for reply authors.
 *
 * The channel message stream carries sender ids and no names, and the renderer's
 * user cache only holds peers and contacts, so a subscriber who has never opened
 * a direct chat with anyone in the channel has nothing to name them from. These
 * are per-id lookups against a session-wide memo, so expanding a discussion
 * twice costs nothing and two posts about the same person cost one request.
 *
 * A name that fails to resolve falls back to the id's first segment rather than
 * blocking: a reply with an unreadable author is still a reply.
 */
const nameCache = new Map<string, string>()

function useSenderNames(ids: string[]): Record<string, string> {
  const [names, setNames] = useState<Record<string, string>>({})

  // Serialized so the key changes only when the set of ids does, not on every
  // render of a list that re-sorts.
  const key = [...new Set(ids)].sort().join(",")

  useEffect(() => {
    const missing = key === "" ? [] : key.split(",").filter((id) => !nameCache.has(id))
    if (missing.length === 0) {
      setNames(Object.fromEntries(key.split(",").filter(Boolean).map((id) => [id, nameCache.get(id) ?? ""])))
      return
    }
    let live = true
    void Promise.all(
      missing.map((id) =>
        api
          .userGet(id)
          .then((u) => {
            nameCache.set(id, displayName(u))
          })
          .catch(() => {
            nameCache.set(id, id.slice(0, 8))
          }),
      ),
    ).then(() => {
      if (!live) return
      const next: Record<string, string> = {}
      for (const id of key.split(",")) {
        if (id) next[id] = nameCache.get(id) ?? ""
      }
      setNames(next)
    })
    return () => {
      live = false
    }
  }, [key])

  return names
}

function ReplyThread({
  chatId,
  post,
  canReply,
  discussionsEnabled,
  onCount,
  onDiscussionsDisabled,
}: {
  chatId: string
  post: MessageShape
  canReply: boolean
  discussionsEnabled: boolean
  onCount: (n: number) => void
  onDiscussionsDisabled?: () => void
}) {
  const { t } = useTranslation()
  const [history, setHistory] = useState<MessageShape[] | undefined>(undefined)
  const [oldestSeq, setOldestSeq] = useState<bigint | undefined>(undefined)
  const [hasOlder, setHasOlder] = useState(false)
  const [loading, setLoading] = useState(true)
  const [loadingOlder, setLoadingOlder] = useState(false)
  const [text, setText] = useState("")
  const [sending, setSending] = useState(false)
  const [error, setError] = useState<string>()
  // Held for the life of the composer so a double-tap, a flaky connection or an
  // impatient retry all resolve to the same one reply rather than two. The
  // server deduplicates on it, so retrying is free of consequence.
  const clientMessageId = useRef(crypto.randomUUID())

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const page = await api.listReplies(chatId, post.id)
      setHistory(page)
      setOldestSeq(page[0]?.seq)
      // A short page means the walk reached the beginning of the discussion. The
      // alternative — asking whether more exist — would cost a second request on
      // every expansion to learn something the page length already says.
      setHasOlder(page.length >= REPLY_PAGE)
    } catch {
      // A post that has gone (deleted, or the channel was left) reads as an
      // empty discussion. The user asked to see replies, and there are none
      // they can have; an error banner would be noise.
      setHistory([])
      setHasOlder(false)
    } finally {
      setLoading(false)
    }
  }, [chatId, post.id])

  useEffect(() => {
    void load()
  }, [load])

  /**
   * A reply sent by anyone while this is open arrives on the channel's own
   * realtime stream, including the sender's own device, and the message store
   * already merged it. Reading the live set from there rather than subscribing
   * separately is what keeps one rule for message merging instead of two that
   * can disagree about dedup.
   *
   * The paged history is kept in local state because the store only holds what
   * has been paged into the channel, so older replies live in neither place;
   * `live` is merged over `history` by id for the same reason the composer
   * checks ids — a second delivery of one reply is a no-op, not a duplicate row.
   */
  const live = useStore(messagesStore).items.filter((i) => i.msg.threadRootId === post.id)
  const merged = useMemo(() => {
    const byId = new Map<string, MessageShape>()
    for (const r of history ?? []) byId.set(r.id, r)
    for (const item of live) byId.set(item.msg.id, item.msg)
    return [...byId.values()].sort((a, b) => (a.seq < b.seq ? -1 : a.seq > b.seq ? 1 : 0))
  }, [history, live])

  const names = useSenderNames(merged.map((r) => r.senderId))

  async function loadOlder(): Promise<void> {
    if (oldestSeq === undefined || loadingOlder) return
    setLoadingOlder(true)
    try {
      const page = await api.listReplies(chatId, post.id, oldestSeq)
      const first = page[0]
      if (!first) {
        setHasOlder(false)
        return
      }
      setHistory((prev) => {
        const seen = new Set((prev ?? []).map((r) => r.id))
        return [...page.filter((r) => !seen.has(r.id)), ...(prev ?? [])]
      })
      setOldestSeq(first.seq)
      if (page.length < REPLY_PAGE) setHasOlder(false)
    } catch {
      // The replies already on screen are still worth reading; a failed page of
      // older history is not worth an error where the composer is.
      setHasOlder(false)
    } finally {
      setLoadingOlder(false)
    }
  }

  async function submit(): Promise<void> {
    const body = text.trim()
    if (!body || sending) return
    setSending(true)
    setError(undefined)
    try {
      const res = await api.postReply(
        chatId,
        post.id,
        create(SendMessageSchema, {
          conversationId: chatId,
          clientMessageId: clientMessageId.current,
          content: { type: { case: "text", value: { text: body } } },
        }),
      )
      // The server returns the true total from the transaction that wrote this
      // reply, so the count is adopted rather than incremented. Two people
      // replying at once therefore agree on the number.
      onCount(res.commentCount)
      if (res.created) {
        // A fresh id per reply, so the next one is not deduplicated against this
        // one.
        clientMessageId.current = crypto.randomUUID()
        setText("")
        setHistory((prev) => {
          if (!prev) return [res.message]
          // The realtime envelope for this reply may already have been merged
          // above; the id check keeps one row either way.
          return prev.some((r) => r.id === res.message.id) ? prev : [...prev, res.message]
        })
      }
    } catch (err) {
      if (api.isDiscussionsDisabled(err)) {
        // Distinct from a permission failure, and the user may well hold
        // can_comment: an admin turned this off since the footer rendered. The
        // thread stays open so the replies already read stay readable, and the
        // parent is told so the rest of the surface catches up.
        setError(t("group.discussionsOff"))
        onDiscussionsDisabled?.()
      } else {
        setError(err instanceof Error ? err.message : t("group.sendComment"))
      }
    } finally {
      setSending(false)
    }
  }

  return (
    <div className="mt-1 ml-1 border-l border-border pl-3">
      {hasOlder && (
        <button
          onClick={() => void loadOlder()}
          disabled={loadingOlder}
          className="mt-1.5 text-meta text-accent transition hover:underline disabled:opacity-50"
        >
          {loadingOlder ? t("group.loadingReplies") : t("group.loadOlderReplies")}
        </button>
      )}

      {loading ? (
        <p className="py-1.5 text-meta text-muted">{t("group.loadingReplies")}</p>
      ) : merged.length > 0 ? (
        <ul className="grid gap-1.5 py-1.5">
          {merged.map((r) => (
            <li key={r.id} className="text-meta leading-snug">
              {/* The name is blank only while the lookup is in flight, which is
                  brief and does not shift the row. */}
              <span className="font-medium text-text">{names[r.senderId] ?? ""}</span>{" "}
              <span className="text-muted">{msgExcerpt(r)}</span>
            </li>
          ))}
        </ul>
      ) : (
        <p className="py-1.5 text-meta text-muted">{t("group.noComments")}</p>
      )}

      {error && <p className="py-1 text-meta text-danger">{error}</p>}

      {canReply ? (
        <div className="flex items-end gap-2 pb-1.5">
          <textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.shiftKey) {
                e.preventDefault()
                void submit()
              }
            }}
            rows={1}
            aria-label={t("group.commentPlaceholder")}
            placeholder={t("group.commentPlaceholder")}
            className="min-h-[2rem] flex-1 resize-none rounded-lg border border-border bg-elevated px-2 py-1.5 text-body text-text outline-none focus:border-accent"
          />
          <Button
            size="sm"
            variant="primary"
            onClick={() => void submit()}
            disabled={sending || text.trim() === ""}
          >
            {t("group.sendComment")}
          </Button>
        </div>
      ) : discussionsEnabled ? (
        // A subscriber who cannot reply still reads the discussion. Saying so is
        // better than an input that silently refuses every send.
        <p className="pb-1.5 text-meta text-muted">{t("group.cannotReply")}</p>
      ) : null}
    </div>
  )
}
