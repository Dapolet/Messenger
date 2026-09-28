import { appOrigin } from "./protocol"

// navigation.ts decides what a page frame in this window may load or open.
//
// The renderer is the only surface that touches remote content (messages are
// fetched and rendered into it), so the main window must not be steerable: a
// link in a message can ask for a top-level navigation or a window.open with
// any URL, and both are mediated here. There is exactly one allowed page
// origin — the app's own — plus about:blank, which Chromium hands out for
// in-page downloads before a real document loads. http(s) targets are the
// user actually clicking an external link, so they are handed to the OS
// browser; every other protocol is refused outright.

// `app` is registered with standard: true, so Chromium treats app://renderer
// as a real origin, but the WHATWG URL spec still serialises a non-special
// scheme's origin as the opaque string "null". Rebuilding the authority tuple
// from protocol and host is what lets "app://renderer" compare equal to
// itself; the same trick permissions.ts uses for the permission gate.
function originOf(url: URL): string {
  if (url.protocol === "file:") return "file://"
  return `${url.protocol}//${url.host}`
}

const PACKAGED_ORIGIN = originOf(new URL(appOrigin()))

function isDevOrigin(parsed: URL): boolean {
  const value = process.env.ELECTRON_RENDERER_URL
  if (!value) return false
  try {
    return originOf(parsed) === originOf(new URL(value))
  } catch {
    return false
  }
}

/**
 * True when `url` is a page the main frame may actually load: the app's own
 * origin (packaged app://renderer, or the Vite dev server in dev) or the
 * about:blank placeholder. Everything else — a remote site, file:, a
 * javascript: URL — is refused.
 */
export function isAllowedPageUrl(url: string): boolean {
  if (url === "about:blank") return true
  let parsed: URL
  try {
    parsed = new URL(url)
  } catch {
    return false
  }
  return originOf(parsed) === PACKAGED_ORIGIN || isDevOrigin(parsed)
}

/**
 * True when a refused navigation/popup is an external link the user actually
 * clicked, so it can be handed to the system browser (shell.openExternal)
 * instead of being dropped. Only http(s) qualifies; an app:, file: or
 * javascript: target must not leave the app's hands.
 */
export function isOpenableExternal(url: string): boolean {
  let parsed: URL
  try {
    parsed = new URL(url)
  } catch {
    return false
  }
  return parsed.protocol === "https:" || parsed.protocol === "http:"
}