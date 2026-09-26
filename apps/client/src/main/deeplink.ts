import type { DeepLinkPayload } from "../preload/api"

/**
 * URL schemes that address this app. `bloom` is the current name; `morse` is the
 * former one and is kept registered because invite links are already in the wild
 * inside other people's chats, where nothing here can rewrite them. Both are
 * parsed identically, so an old link keeps working and simply opens the chat.
 */
export const DEEP_LINK_SCHEMES = ["bloom", "morse"] as const

/**
 * Reduces a `bloom://` URL to a navigation target.
 *
 * This is a pure function in its own module so it can be tested without
 * Electron: the main process entry point imports `electron` at the top, which
 * cannot be loaded in a unit test, and URL parsing is exactly the kind of
 * string handling that is worth pinning down.
 *
 * Both verbs are reduced to a target here and acted on in the renderer, because
 * the main process has no session: it cannot read a chat list or redeem a link,
 * and a link opened before sign-in has to wait for one. An unrecognised URL
 * still yields a payload — the caller focuses the window either way, so a link
 * this does not understand is not a dead click.
 */
export function parseDeepLink(url: string): DeepLinkPayload {
  const payload: DeepLinkPayload = { url }
  const scheme = DEEP_LINK_SCHEMES.find((s) => url.startsWith(`${s}://`))
  if (!scheme) return payload
  const parts = url.slice(scheme.length + 3).split("/").filter(Boolean)
  const verb = parts[0]?.toLowerCase()
  if (verb === "chat" && parts[1]) payload.chatId = parts[1]
  // The invite token is carried through exactly as written. It is opaque and
  // may contain only characters that would be mangled by decoding, and the
  // server is the only thing entitled to decide whether it is live.
  if (verb === "join" && parts[1]) payload.joinToken = parts[1]
  return payload
}
