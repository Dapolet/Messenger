import { pushKey, pushSubscribe, pushUnsubscribe, type PushSubscriptionJson } from "./api"
import { isDesktop } from "./desktop"

/**
 * Why a push toggle attempt failed. Reported instead of a bare boolean so
 * Settings can say something actionable — "Could not update push
 * notifications." was the only feedback for six very different failures.
 */
export type PushFailure =
  | "unsupported"
  | "service-worker-failed"
  | "permission-denied"
  | "server-disabled"
  | "subscribe-failed"
  | "request-failed"

export type PushResult = { ok: true } | { ok: false; reason: PushFailure }

const OK: PushResult = { ok: true }
const fail = (reason: PushFailure): PushResult => ({ ok: false, reason })

/**
 * Web push is a *web* feature. The Electron build already delivers native OS
 * notifications over IPC (see realtime.ts -> main/notifications.ts), and it
 * cannot do web push anyway: the app:// scheme is not registered with
 * `serviceWorkers` and the "notifications" permission is deliberately denied in
 * main/permissions.ts, so `Notification.requestPermission()` always resolves
 * "denied". Reporting the toggle as broken there was a bug in itself, so the
 * whole module is inert on desktop.
 */
export function pushSupported(): boolean {
  if (isDesktop()) return false
  return (
    typeof window !== "undefined" &&
    "serviceWorker" in navigator &&
    "PushManager" in window &&
    "Notification" in window
  )
}

export function decodeBase64Url(value: string): Uint8Array {
  const padded = value.replace(/-/g, "+").replace(/_/g, "/")
  const binary = atob(padded + "=".repeat((4 - (padded.length % 4)) % 4))
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i)
  return bytes
}

export async function registerServiceWorker(): Promise<ServiceWorkerRegistration | null> {
  if (!pushSupported()) return null
  try {
    const reg = await navigator.serviceWorker.register("/sw.js", { scope: "/" })
    // subscribe() binds to an *activated* worker, but on a fresh install (or
    // right after an update) register() resolves while the worker is still
    // installing, and pushManager.subscribe then rejects with an
    // InvalidStateError — which read as "your browser could not subscribe"
    // despite notification permission being granted. ready resolves only once
    // an active worker exists, so wait for it before handing the registration
    // on to the subscription call.
    await navigator.serviceWorker.ready
    return reg
  } catch {
    return null
  }
}

export async function isPushActive(): Promise<boolean> {
  if (!pushSupported() || Notification.permission !== "granted") return false
  try {
    const reg = await navigator.serviceWorker.getRegistration()
    const sub = await reg?.pushManager.getSubscription()
    return sub != null
  } catch {
    return false
  }
}

export async function pushEnabledByServer(): Promise<boolean> {
  try {
    return (await pushKey()).enabled
  } catch {
    return false
  }
}

export async function enablePush(): Promise<PushResult> {
  if (!pushSupported()) return fail("unsupported")
  const reg = await registerServiceWorker()
  if (!reg) return fail("service-worker-failed")
  if (Notification.permission !== "granted") {
    const perm = await Notification.requestPermission()
    if (perm !== "granted") return fail("permission-denied")
  }
  let key: Awaited<ReturnType<typeof pushKey>>
  try {
    key = await pushKey()
  } catch {
    return fail("request-failed")
  }
  if (!key.enabled || !key.publicKey) return fail("server-disabled")
  let sub = await reg.pushManager.getSubscription()
  if (!sub) {
    try {
      sub = await reg.pushManager.subscribe({
        userVisibleOnly: true,
        applicationServerKey: decodeBase64Url(key.publicKey) as unknown as BufferSource,
      })
    } catch {
      return fail("subscribe-failed")
    }
  }
  try {
    await pushSubscribe(sub.toJSON() as PushSubscriptionJson)
  } catch {
    return fail("request-failed")
  }
  return OK
}

export async function unsubscribePushLocal(): Promise<void> {
  if (!pushSupported()) return
  try {
    const reg = await navigator.serviceWorker.getRegistration()
    const sub = await reg?.pushManager.getSubscription()
    await sub?.unsubscribe()
  } catch {
    /* nothing to clean up */
  }
}

export async function disablePush(): Promise<PushResult> {
  if (!pushSupported()) return fail("unsupported")
  try {
    const reg = await navigator.serviceWorker.getRegistration()
    const sub = await reg?.pushManager.getSubscription()
    if (sub) {
      try {
        await pushUnsubscribe(sub.endpoint)
      } catch {
        /* server row may already be gone */
      }
      await sub.unsubscribe()
    }
    return OK
  } catch {
    return fail("request-failed")
  }
}

export function onServiceWorkerMessage(cb: (chatId: string | null) => void): () => void {
  if (typeof navigator === "undefined" || !("serviceWorker" in navigator)) return () => {}
  const handler = (event: MessageEvent) => {
    const data = event.data as { type?: string; chatId?: string | null } | null
    if (data && data.type === "bloom:open-chat") cb(data.chatId ?? null)
  }
  navigator.serviceWorker.addEventListener("message", handler)
  return () => navigator.serviceWorker.removeEventListener("message", handler)
}
