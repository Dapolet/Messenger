import type { DeepLinkPayload } from "../preload/api"

let ready = false
let pending: DeepLinkPayload[] = []

export function resetDeepLinkDelivery(): void { ready = false }

export function queueDeepLink(payload: DeepLinkPayload): boolean {
  if (ready) return false
  pending.push(payload)
  // Bound events delivered by another process before the renderer is ready.
  if (pending.length > 32) pending.shift()
  return true
}

export function takePendingDeepLinks(): DeepLinkPayload[] {
  ready = true
  const links = pending
  pending = []
  return links
}
