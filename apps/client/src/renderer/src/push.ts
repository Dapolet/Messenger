import { pushKey, pushSubscribe, pushUnsubscribe, type PushSubscriptionJson } from "./api"

export function pushSupported(): boolean {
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
    return await navigator.serviceWorker.register("/sw.js", { scope: "/" })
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

export async function enablePush(): Promise<boolean> {
  if (!pushSupported()) return false
  const reg = await registerServiceWorker()
  if (!reg) return false
  if (Notification.permission !== "granted") {
    const perm = await Notification.requestPermission()
    if (perm !== "granted") return false
  }
  const { publicKey, enabled } = await pushKey()
  if (!enabled || !publicKey) return false
  let sub = await reg.pushManager.getSubscription()
  if (!sub) {
    sub = await reg.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: decodeBase64Url(publicKey) as unknown as BufferSource,
    })
  }
  await pushSubscribe(sub.toJSON() as PushSubscriptionJson)
  return true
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

export async function disablePush(): Promise<boolean> {
  if (!pushSupported()) return false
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
    return true
  } catch {
    return false
  }
}

export function onServiceWorkerMessage(cb: (chatId: string | null) => void): () => void {
  if (typeof navigator === "undefined" || !("serviceWorker" in navigator)) return () => {}
  const handler = (event: MessageEvent) => {
    const data = event.data as { type?: string; chatId?: string | null } | null
    if (data && data.type === "morse:open-chat") cb(data.chatId ?? null)
  }
  navigator.serviceWorker.addEventListener("message", handler)
  return () => navigator.serviceWorker.removeEventListener("message", handler)
}
