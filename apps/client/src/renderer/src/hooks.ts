import { useEffect, useState } from "react"
import { fileBlobUrl } from "./api"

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