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

function isAppRequest(url: string): boolean {
  const target = appOrigin()
  if (!target) return false
  try {
    const parsed = new URL(url)
    if (parsed.protocol === "file:") return target === "file://"
    return parsed.origin === target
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
