import { session } from "electron"
import { appOrigin as packagedOrigin } from "./protocol"

// Renderer permission gate. Only the capabilities the UI actually uses are
// granted (press-and-hold voice → getUserMedia, share-my-location →
// geolocation), and only when the request comes from the app's own top-level
// origin — anything else (notifications, clipboard-read, fullscreen, …) is
// denied by default. The OS still enforces its own prompt via
// NSMicrophoneUsageDescription / NSLocationWhenInUseUsageDescription in the
// packaged app's Info.plist.
const ALLOWED = new Set<string>(["media", "geolocation"])

function appOrigin(): string | undefined {
  const devUrl = process.env.ELECTRON_RENDERER_URL
  if (devUrl) {
    try {
      return new URL(devUrl).origin
    } catch {
      return undefined
    }
  }
  return packagedOrigin()
}

// originOf returns an origin string that can be compared to another one.
//
// The subtlety this exists for: `app` is registered with standard: true, so
// Chromium treats it as a normal origin, but the WHATWG URL spec still calls a
// non-special scheme's origin opaque and serialises it as the literal string
// "null". So `new URL("app://renderer/index.html").origin` is "null", and
// comparing it to "app://renderer" never matches -- the check handler and the
// request handler disagreed, and the request handler denied the microphone and
// geolocation in every packaged build while dev (http://, a special scheme)
// worked fine.
//
// Rebuilding the tuple from protocol and host compares the same authority the
// browser is asking about, without depending on how the URL class chooses to
// serialise an opaque origin.
function originOf(url: URL): string {
  if (url.protocol === "file:") return "file://"
  return `${url.protocol}//${url.host}`
}

function isAppRequest(url: string): boolean {
  const target = appOrigin()
  if (!target) return false
  try {
    return originOf(new URL(url)) === target
  } catch {
    return false
  }
}

export function registerPermissions(): void {
  const ses = session.defaultSession

  ses.setPermissionCheckHandler((_webContents, permission, requestingOrigin) => {
    if (!ALLOWED.has(permission)) return false
    const target = appOrigin()
    return target !== undefined && requestingOrigin === target
  })

  ses.setPermissionRequestHandler((_webContents, permission, callback, details) => {
    if (!ALLOWED.has(permission) || !details.isMainFrame) {
      callback(false)
      return
    }
    callback(isAppRequest(details.requestingUrl))
  })
}
