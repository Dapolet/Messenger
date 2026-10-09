/**
 * The GIF tab of the composer picker.
 *
 * Two facts about the third-party provider shape the whole file:
 *
 * 1. A provider url cannot be handed to <img src>. The app's CSP allows images
 *    only from 'self', blob: and data:, so a remote preview is blocked before it
 *    is ever requested. Every preview is therefore fetched with fetch() — which
 *    connect-src does allow for http(s) — and displayed from a blob: object url.
 *    That is also why the tab needs no image proxy of its own.
 * 2. Nothing in here is a message. A result is a url, and it becomes a message
 *    only once the parent has fetched it, uploaded it and enqueued a GifContent,
 *    which is the same path a pasted file takes.
 */
import { useCallback, useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import * as api from "../../api"

/**
 * How long typing settles before a search goes out. Providers bill per request,
 * so this is the difference between one request per word and one per sentence.
 */
const DEBOUNCE_MS = 300

/**
 * The term used to find out whether this deployment has a provider at all.
 *
 * Any term will do: the answer comes from the status code, not the contents.
 * Kept deliberately dull so the probe is not mistaken for a search when reading
 * a server log.
 */
const PROBE_QUERY = "hello"

type Phase = "idle" | "loading" | "ready" | "empty" | "error"

/**
 * Whether the GIF tab should exist, cached for the life of the window.
 *
 * Only a 404 counts as an answer. Hiding the tab is right when the server says
 * it has no provider; hiding it because the network blipped would make a
 * configured deployment look unconfigured until the next restart, with nothing
 * on screen to explain why the tab had disappeared.
 */
let cachedAvailable: boolean | undefined
let inflightProbe: Promise<boolean> | undefined

function probeAvailability(): Promise<boolean> {
  if (cachedAvailable !== undefined) return Promise.resolve(cachedAvailable)
  const probe = api
    .searchGifs(PROBE_QUERY)
    .then(() => {
      cachedAvailable = true
      return true
    })
    .catch((err: unknown) => {
      cachedAvailable = !(err instanceof api.ApiError && err.status === 404)
      return cachedAvailable
    })
    .finally(() => {
      inflightProbe = undefined
    })
  inflightProbe = probe
  return probe
}

/** Test seam: the cache above is module state and would leak between cases. */
export function resetGifAvailability(): void {
  cachedAvailable = undefined
  inflightProbe = undefined
}

/**
 * Resolve whether the tab can be shown, probing lazily so a client that never
 * opens the picker never makes the request.
 *
 * The third value marks the tab gone for the rest of the session, which is what
 * the panel calls when a search discovers the provider has been removed from
 * under it: the cache is the same one the tab reads, so both halves agree.
 */
export function useGifAvailability(enabled: boolean): [boolean, boolean, () => void] {
  const [available, setAvailable] = useState(cachedAvailable ?? false)
  const [checking, setChecking] = useState(false)
  const markUnavailable = useCallback(() => {
    cachedAvailable = false
    setAvailable(false)
    setChecking(false)
  }, [])
  useEffect(() => {
    if (!enabled) return
    if (cachedAvailable !== undefined) {
      setAvailable(cachedAvailable)
      return
    }
    let live = true
    setChecking(true)
    void probeAvailability().then((ok) => {
      if (!live) return
      setAvailable(ok)
      setChecking(false)
    })
    return () => {
      live = false
    }
  }, [enabled])
  return [available, checking, markUnavailable]
}

export function GifPanel({
  onSend,
  disabled,
  markUnavailable,
}: {
  onSend: (r: api.GifResult) => void
  disabled: boolean
  markUnavailable: () => void
}) {
  const { t } = useTranslation()
  const [query, setQuery] = useState("")
  const [results, setResults] = useState<api.GifResult[]>([])
  const [phase, setPhase] = useState<Phase>("idle")
  const [error, setError] = useState<string>()
  // Bumped per search. A provider can answer out of order, and a slow response
  // for "ca" must not overwrite the results for "cat".
  const seq = useRef(0)

  useEffect(() => {
    const q = query.trim()
    if (!q) {
      seq.current++
      setResults([])
      setPhase("idle")
      setError(undefined)
      return
    }
    const mine = ++seq.current
    setPhase("loading")
    const timer = window.setTimeout(() => {
      api.searchGifs(q).then(
        (r: api.GifResult[]) => {
          if (mine !== seq.current) return
          setResults(r)
          setPhase(r.length > 0 ? "ready" : "empty")
          setError(undefined)
        },
        (err: unknown) => {
          if (mine !== seq.current) return
          // A 404 mid-session means the provider was removed under us; report it
          // so the tab can disappear rather than keep failing.
          if (err instanceof api.ApiError && err.status === 404) {
            markUnavailable()
            return
          }
          setError(err instanceof Error ? err.message : "search failed")
          setPhase("error")
        },
      )
    }, DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [query, markUnavailable])

  return (
    <div className="flex flex-col">
      <input
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        placeholder={t("conv.gifSearchPlaceholder")}
        aria-label={t("conv.gifSearchPlaceholder")}
        className="mx-2 my-2 rounded-control bg-elevated px-3 py-2 text-sm text-text outline-none placeholder:text-muted focus:ring-1 focus:ring-accent"
      />
      {phase === "idle" ? (
        <p className="px-3 py-6 text-center text-sm text-muted">{t("conv.gifSearchHint")}</p>
      ) : phase === "loading" ? (
        <p className="px-3 py-6 text-center text-sm text-muted">{t("conv.gifSearching")}</p>
      ) : phase === "error" ? (
        <p className="px-3 py-6 text-center text-sm text-danger">{error}</p>
      ) : phase === "empty" ? (
        <p className="px-3 py-6 text-center text-sm text-muted">{t("conv.gifNoResults")}</p>
      ) : (
        <div className="grid max-h-[min(16rem,50dvh)] grid-cols-3 gap-1 overflow-y-auto p-2">
          {results.map((r) => (
            <GifTile key={r.id} result={r} disabled={disabled} onSend={onSend} />
          ))}
        </div>
      )}
    </div>
  )
}

/**
 * One result: its preview, fetched on demand.
 *
 * The fetch is deferred until the tile is near the viewport. A single search
 * returns dozens of results, and pulling every preview up front would spend the
 * user's data before they chose anything.
 */
function GifTile({
  result,
  disabled,
  onSend,
}: {
  result: api.GifResult
  disabled: boolean
  onSend: (r: api.GifResult) => void
}) {
  const { t } = useTranslation()
  const ref = useRef<HTMLButtonElement | null>(null)
  const [src, setSrc] = useState<string>()
  const [broken, setBroken] = useState(false)
  const loaded = useRef(false)

  useEffect(() => {
    const el = ref.current
    if (!el) return
    let url: string | undefined
    let live = true
    const io = new IntersectionObserver(
      (entries) => {
        if (!entries.some((e) => e.isIntersecting) || loaded.current) return
        loaded.current = true
        fetch(result.preview_url)
          .then((res) => (res.ok ? res.blob() : Promise.reject(new Error(`HTTP ${res.status}`))))
          .then((blob) => {
            if (!live) return
            url = URL.createObjectURL(blob)
            setSrc(url)
          })
          .catch(() => {
            if (live) setBroken(true)
          })
      },
      { rootMargin: "200px" },
    )
    io.observe(el)
    return () => {
      live = false
      io.disconnect()
      // Revoked on unmount, not on scroll-off: a tile that leaves the viewport
      // and comes back is still on screen and should not cost a second fetch.
      if (url) URL.revokeObjectURL(url)
    }
  }, [result.preview_url])

  // Fall back to the media url if the preview is unreachable, so a provider
  // with a broken thumbnail still offers a sendable GIF.
  const shown = src ?? (broken ? result.media_url : undefined)
  const ratio =
    result.width > 0 && result.height > 0 ? `${result.width} / ${result.height}` : "4 / 3"

  return (
    <button
      ref={ref}
      type="button"
      disabled={disabled}
      onClick={() => onSend(result)}
      aria-label={t("conv.sendGif")}
      className="overflow-hidden rounded-control bg-elevated transition hover:brightness-110 active:brightness-95 disabled:opacity-50"
      style={{ aspectRatio: ratio }}
    >
      {shown ? (
        <img
          src={shown}
          alt=""
          className="h-full w-full object-cover"
          draggable={false}
          // Only meaningful for a remote src; a blob: url is already local.
          referrerPolicy={shown === result.media_url ? "no-referrer" : undefined}
        />
      ) : (
        <span className="block h-full w-full animate-pulse" aria-hidden="true" />
      )}
    </button>
  )
}