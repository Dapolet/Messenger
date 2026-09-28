import { useEffect, useState } from "react"
import { fileBlobUrl } from "./api"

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