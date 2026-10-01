import { useEffect, useState } from "react"
import { fileBlobUrl } from "./api"

/**
 * The desktop/phone split, as a media query.
 *
 * Exported as a constant rather than repeated as a literal because it is now read
 * in three places that must not disagree: the shell that picks the two-pane
 * layout, the conversation that decides between the modal and the docked pane,
 * and the info panel that picks its own container. A second literal that drifted
 * by a pixel or two would put the docked pane and the layout that reserves room
 * for it on opposite sides of the breakpoint, which reads as a pane that opens
 * and is then covered by the chat.
 *
 * It is the `md` Tailwind breakpoint, so the desktop shell and the CSS grid agree
 * without anyone having to keep a note of it.
 */
export const WIDE_QUERY = "(min-width: 768px)"

/**
 * Subscribes to a CSS media query (e.g. "(min-width: 768px)") and re-renders
 * when it flips. The layout switches between the desktop two-pane shell and the
 * single-pane phone layout on this, rather than guessing width or CSS-only
 * hiding that would leave the sidebar mounted on top of a conversation.
 */
export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() =>
    typeof window !== "undefined" ? window.matchMedia(query).matches : false,
  )
  useEffect(() => {
    const mql = window.matchMedia(query)
    setMatches(mql.matches)
    const onChange = (e: MediaQueryListEvent) => setMatches(e.matches)
    mql.addEventListener("change", onChange)
    return () => mql.removeEventListener("change", onChange)
  }, [query])
  return matches
}

/** Resolves a file id to a blob URL for rendering (avatars, etc). Returns
 * undefined until the download succeeds; clears on id change. */
export function useAvatarUrl(fileId?: string): string | undefined {
  const [url, setUrl] = useState<string>()
  useEffect(() => {
    if (!fileId) {
      setUrl(undefined)
      return
    }
    let alive = true
    setUrl(undefined)
    fileBlobUrl(fileId)
      .then((u) => alive && setUrl(u))
      .catch(() => alive && setUrl(undefined))
    return () => {
      alive = false
    }
  }, [fileId])
  return url
}