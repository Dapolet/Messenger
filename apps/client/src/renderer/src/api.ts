import { fromJson, toJson } from "@bufbuild/protobuf"
import {
  File as FileShape,
  FileSchema,
  MessageSchema,
  Message as MessageShape,
  SendMessageSchema,
  type SendMessage,
  User,
  UserSchema,
} from "@bloom/shared"
import type { BloomBridge } from "../../preload/api"

// The exposed subset of the preload API. Web mode lacks it entirely.
const bridge: BloomBridge | undefined = (globalThis as { bloom?: BloomBridge }).bloom

const BASE = import.meta.env.VITE_API_URL ?? "http://localhost:8080"

export class ApiError extends Error {
  constructor(
    public readonly status: number,
    message: string,
  ) {
    super(message)
    this.name = "ApiError"
  }
}

// ---- token lifecycle ------------------------------------------------------

// Web mode (no preload bridge) keeps the long-lived refresh token only in the
// server's HttpOnly cookie: it is never visible to JS, so the JS-visible
// localStorage is not used for it. The desktop build keeps it in the OS
// keychain through the preload bridge and therefore never sends the cookie.
const cookieMode = bridge === undefined

let accessToken: string | null = null
let requestEpoch = 0

function readStoredRefresh(): string | null {
  // Runs at module scope, so a throw here must not take the renderer down (the
  // keychain can be unavailable). Web mode has no JS-visible refresh token.
  try {
    return bridge?.getRefreshToken() ?? null
  } catch {
    return null
  }
}

let refreshToken: string | null = bridge ? readStoredRefresh() : null

// A pre-cookie-rotation install may have left the refresh token in localStorage
// for an XSS to read. This is the one chance to clear it without a session.
if (!bridge) {
  try {
    if (localStorage.getItem("bloom.refresh")) localStorage.removeItem("bloom.refresh")
  } catch {
    /* storage unavailable */
  }
}

function persistRefresh(token: string | null): void {
  if (bridge) {
    if (token) bridge.setRefreshToken(token)
    else bridge.clearRefreshToken()
  }
  // Web mode persists nothing: the cookie the server set on this response is the
  // whole story, and there is no durable JS-visible state to update.
}

function setTokens(res: AuthResponse): void {
  accessToken = res.access_token
  // Web mode keeps refreshToken at null on purpose: "is there a session?" is a
  // server question in cookie mode, answered by trying the refresh rather than
  // by checking local state. Only the keychain path stores the value.
  if (bridge) {
    refreshToken = res.refresh_token
    persistRefresh(res.refresh_token)
  }
}

export function hasRefreshToken(): boolean {
  return refreshToken !== null
}

export function getAccessToken(): string | null {
  return accessToken
}

export function refreshTokens(): Promise<boolean> {
  return tryRefresh()
}

export function clearTokens(): void {
  requestEpoch++
  accessToken = null
  refreshToken = null
  persistRefresh(null)
}

// ---- device ---------------------------------------------------------------

// Stable installation-scoped id: sitting in the Devices list is the *same
// physical device*, so repeated logins must reuse its session instead of
// stacking duplicates. Survives reloads and app restarts.
function deviceID(): string {
  try {
    const key = "bloom.device_id"
    let id = localStorage.getItem(key)
    if (!id) {
      id = crypto.randomUUID ? crypto.randomUUID() : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
      localStorage.setItem(key, id)
    }
    return id
  } catch {
    return ""
  }
}

function deviceInfo(): { name: string; platform: string; user_agent: string; id: string } {
  const ua = navigator.userAgent
  return {
    name: bridge ? "Bloom Desktop" : "Bloom Web",
    platform: (navigator as any).platform || "web",
    user_agent: ua,
    id: deviceID(),
  }
}

// ---- http -----------------------------------------------------------------

async function request<T>(
  path: string,
  init?: { method?: string; body?: unknown; auth?: boolean },
  retried = false,
): Promise<T> {
  const epoch = requestEpoch
  const headers: Record<string, string> = {}
  if (init?.body !== undefined) headers["Content-Type"] = "application/json"
  if (init?.auth && accessToken) headers["Authorization"] = `Bearer ${accessToken}`
  const signal = "timeout" in AbortSignal ? AbortSignal.timeout(10_000) : undefined
  const res = await fetch(`${BASE}${path}`, {
    method: init?.method ?? "GET",
    headers,
    body: init?.body !== undefined ? JSON.stringify(init.body) : undefined,
    signal,
    // Web mode sends and stores the refresh cookie, so cross-origin requests
    // must carry credentials; the desktop build keeps the token in the keychain
    // and has no cookie to attach.
    credentials: cookieMode ? "include" : "same-origin",
  })
  if (epoch !== requestEpoch) throw new Error("Session changed during request")
  if (res.status === 401 && init?.auth && !retried) {
    const ok = await tryRefresh()
    if (epoch !== requestEpoch) throw new Error("Session changed during request")
    if (ok) return request<T>(path, init, true)
    throw new ApiError(401, "unauthorized")
  }
  if (!res.ok) {
    let message = `HTTP ${res.status}`
    try {
      const body = (await res.json()) as { error?: string }
      if (body.error) message = body.error
    } catch {
      /* non-json body */
    }
    if (epoch !== requestEpoch) throw new Error("Session changed during request")
    throw new ApiError(res.status, message)
  }
  if (res.status === 204 || res.status === 205) return undefined as T
  const text = await res.text()
  if (epoch !== requestEpoch) throw new Error("Session changed during request")
  return (text.length > 0 ? JSON.parse(text) : undefined) as T
}

async function tryRefresh(throwTransient = false): Promise<boolean> {
  const epoch = requestEpoch
  // Web mode has no local refresh token to guard on: the credential is the
  // cookie, so the request either returns a fresh pair or 401s. Only the
  // keychain path can short-circuit a run without a token.
  if (bridge && !refreshToken) return false
  try {
    const res = await request<AuthResponse>("/v1/auth/refresh", {
      method: "POST",
      body: bridge
        ? { refresh_token: refreshToken, device: deviceInfo() }
        : // Cookie mode: the refresh token goes in the cookie, not the body.
          { device: deviceInfo() },
    })
    if (epoch !== requestEpoch) throw new Error("Session changed during request")
    setTokens(res)
    return true
  } catch (err) {
    if (throwTransient && !(err instanceof ApiError && (err.status === 401 || err.status === 403))) throw err
    return false
  }
}

// ---- auth ---------------------------------------------------------------

export interface AuthResponse {
  access_token: string
  refresh_token: string
  expires_in: number
  user: { [k: string]: unknown }
}

export function requestCode(destination: string): Promise<{ ok: boolean }> {
  return request("/v1/auth/request-code", { method: "POST", body: { destination, kind: "email" } })
}

export async function verifyCode(
  destination: string,
  code: string,
): Promise<{ user: User; expiresIn: number }> {
  const epoch = requestEpoch
  const res = await request<AuthResponse>("/v1/auth/verify-code", {
    method: "POST",
    body: { destination, kind: "email", code, device: deviceInfo() },
  })
  if (epoch !== requestEpoch) throw new Error("Session changed during login")
  requestEpoch++
  setTokens(res)
  return { user: fromJson(UserSchema, res.user as never), expiresIn: res.expires_in }
}

/** Attempts a session restore from the persisted refresh token. */
export async function restoreSession(): Promise<User | null> {
  // Web mode cannot see whether the cookie exists, so a signed-out boot costs
  // one 401 round-trip; the keychain path knows locally and skips the call.
  if (bridge && !refreshToken) return null
  const ok = await tryRefresh(true)
  if (!ok) {
    clearTokens()
    return null
  }
  try {
    return await me()
  } catch (err) {
    if (!(err instanceof ApiError && (err.status === 401 || err.status === 403))) throw err
    clearTokens()
    return null
  }
}

/**
 * Best-effort server-side logout: removes the current session row so it no
 * longer appears in the device list. The call is fire-and-forget so local
 * sign-out stays instant and works offline.
 *
 * The access token is captured synchronously here, but a long-lived session can
 * have an access token that expired while the app was closed -- and the logout
 * endpoint authenticates on it. Sending that anyway is a 401, the session row
 * survives, and the device stays in the user's device list looking live. So an
 * expired-token 401 is retried once behind a refresh, which is the only way to
 * actually revoke it. The 5s timeout is per attempt.
 */
export function logoutSession(): void {
  const send = (token: string, signal: AbortSignal | undefined): Promise<Response> =>
    fetch(`${BASE}/v1/auth/logout`, {
      method: "POST",
      headers: { Authorization: `Bearer ${token}` },
      signal,
      // Web mode: the response's Set-Cookie clearing bloom_refresh must be
      // accepted even though the access token was already dropped.
      credentials: cookieMode ? "include" : "same-origin",
    })

  const timeout = (): AbortSignal | undefined =>
    "timeout" in AbortSignal ? AbortSignal.timeout(5_000) : undefined

  const token = accessToken
  if (!token) return
  void (async () => {
    try {
      const res = await send(token, timeout())
      // Anything other than an auth rejection is terminal: the call is
      // best-effort and the local session is already gone either way.
      if (res.status !== 401) return
    } catch {
      // Offline or timed out; nothing to salvage and no refresh to try.
      return
    }

    // The access token was stale. A refresh needs the refresh token, which
    // clearTokens may already have dropped, so this is a no-op when the session
    // is fully signed out locally.
    if (!(await tryRefresh())) return
    const fresh = accessToken
    if (!fresh) return
    try {
      await send(fresh, timeout())
    } catch {
      /* best-effort */
    }
  })()
}

// ---- authed api ---------------------------------------------------------

interface MeSchema {
  [k: string]: unknown
}

export async function me(): Promise<User> {
  const res = await request<MeSchema>("/v1/me", { auth: true })
  return fromJson(UserSchema, res as never, { ignoreUnknownFields: true })
}

export interface Privacy {
  last_seen: "everyone" | "contacts" | "nobody"
  profile_photo?: string
}

export interface MeFull {
  user: User
  privacy: Privacy
}

type MeRaw = MeSchema & { privacy?: unknown }

export async function meFull(): Promise<MeFull> {
  const res = await request<MeRaw>("/v1/me", { auth: true })
  return {
    user: fromJson(UserSchema, res as never, { ignoreUnknownFields: true }),
    privacy: (res.privacy as Privacy) ?? { last_seen: "everyone" },
  }
}

export async function patchMe(patch: {
  display_name?: string
  username?: string
  bio?: string
  privacy?: { last_seen?: string }
  avatar_file_id?: string | null
}): Promise<MeFull> {
  const body: Record<string, unknown> = {}
  if (patch.display_name !== undefined) body.display_name = patch.display_name
  if (patch.username !== undefined) body.username = patch.username
  if (patch.bio !== undefined) body.bio = patch.bio
  if (patch.privacy !== undefined) body.privacy = patch.privacy
  if (patch.avatar_file_id !== undefined) body.avatar_file_id = patch.avatar_file_id
  const res = await request<MeRaw>("/v1/me", { method: "PATCH", body, auth: true })
  return {
    user: fromJson(UserSchema, res as never, { ignoreUnknownFields: true }),
    privacy: (res.privacy as Privacy) ?? { last_seen: "everyone" },
  }
}

// ---- sessions ------------------------------------------------------------

export interface SessionInfo {
  id: string
  device_name: string
  platform: string
  user_agent: string
  ip: string
  created_at: string
  last_seen_at: string
  expires_at?: string
  is_current: boolean
  is_revoked: boolean
}

export async function listSessions(): Promise<SessionInfo[]> {
  return request<SessionInfo[]>("/v1/auth/sessions", { auth: true })
}

export async function revokeSession(id: string): Promise<{ ok: boolean }> {
  return request<{ ok: boolean }>(`/v1/auth/sessions/${encodeURIComponent(id)}/revoke`, {
    method: "POST",
    auth: true,
  })
}

// ---- chats ---------------------------------------------------------------

export interface ChatDTO {
  id: string
  kind: string
  title?: string
  peer?: User
  lastSeq: bigint
  lastMessage?: MessageShape
  lastMessageAt?: Date
  unreadCount: bigint
  deliveredSeq: bigint
  readSeq: bigint
  isPinned: boolean
  isArchived: boolean
  mutedUntil?: Date
  draft?: string
}

interface ChatRaw {
  id: string
  kind: string
  title?: string | null
  peer?: { [k: string]: unknown } | null
  last_seq?: number | string | null
  last_message?: { [k: string]: unknown } | null
  last_message_at?: string | null
  unread_count?: number | string | null
  delivered_seq?: number | string | null
  read_seq?: number | string | null
  is_pinned?: boolean | null
  is_archived?: boolean | null
  muted_until?: string | null
  draft?: string | null
}

function toBigInt(v: number | string | null | undefined): bigint {
  if (v === null || v === undefined) return 0n
  return BigInt(v)
}

function parseChatDTO(raw: ChatRaw): ChatDTO {
  return {
    id: raw.id,
    kind: raw.kind,
    title: raw.title ?? undefined,
    peer: raw.peer ? fromJson(UserSchema, raw.peer as never) : undefined,
    lastSeq: toBigInt(raw.last_seq),
    lastMessage: raw.last_message ? fromJson(MessageSchema, raw.last_message as never) : undefined,
    lastMessageAt: raw.last_message_at ? new Date(raw.last_message_at) : undefined,
    unreadCount: toBigInt(raw.unread_count),
    deliveredSeq: toBigInt(raw.delivered_seq),
    readSeq: toBigInt(raw.read_seq),
    isPinned: raw.is_pinned ?? false,
    isArchived: raw.is_archived ?? false,
    mutedUntil: raw.muted_until ? new Date(raw.muted_until) : undefined,
    draft: raw.draft ?? undefined,
  }
}

export async function listChats(): Promise<ChatDTO[]> {
  const res = await request<ChatRaw[]>("/v1/chats", { auth: true })
  return res.map(parseChatDTO)
}

// ---- folders --------------------------------------------------------------

export interface FolderFilterDTO {
  include_chat_ids: string[]
  exclude_chat_ids: string[]
  unread_only: boolean
}

export interface FolderDTO {
  id: string
  name: string
  position: number
  filter: FolderFilterDTO
  chat_ids: string[]
  created_at: string
  updated_at: string
}

export async function listFolders(): Promise<FolderDTO[]> {
  const res = await request<{ folders: FolderDTO[] }>("/v1/folders", { auth: true })
  return res.folders
}

export async function createFolder(name: string, filter: FolderFilterDTO): Promise<FolderDTO> {
  return request<FolderDTO>("/v1/folders", { method: "POST", body: { name, filter }, auth: true })
}

export async function updateFolder(
  id: string,
  patch: { name?: string; filter?: FolderFilterDTO },
): Promise<FolderDTO> {
  return request<FolderDTO>(`/v1/folders/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: patch,
    auth: true,
  })
}

export async function deleteFolder(id: string): Promise<void> {
  await request(`/v1/folders/${encodeURIComponent(id)}`, {
    method: "DELETE",
    auth: true,
  })
}

export async function reorderFolders(folderIds: string[]): Promise<void> {
  await request<{ ok: boolean }>("/v1/folders/order", {
    method: "PUT",
    body: { folder_ids: folderIds },
    auth: true,
  })
}

export async function startDirect(userId: string): Promise<ChatDTO> {
  const res = await request<ChatRaw>("/v1/chats/direct", {
    method: "POST",
    body: { user_id: userId },
    auth: true,
  })
  return parseChatDTO(res)
}

/** Get-or-create the caller's Saved Messages chat. Idempotent server-side. */
export async function getOrCreateSaved(): Promise<ChatDTO> {
  const res = await request<ChatRaw>("/v1/chats/saved", { method: "POST", auth: true })
  return parseChatDTO(res)
}

export async function searchUsers(q: string): Promise<User[]> {
  const res = await request<{ [k: string]: unknown }[]>(`/v1/users/search?q=${encodeURIComponent(q)}`, {
    auth: true,
  })
  return res.map((u) => fromJson(UserSchema, u as never))
}

export async function userGet(id: string): Promise<User> {
  const res = await request<MeSchema>(`/v1/users/${encodeURIComponent(id)}`, { auth: true })
  return fromJson(UserSchema, res as never)
}

export async function listContacts(): Promise<User[]> {
  const res = await request<{ [k: string]: unknown }[]>("/v1/users/contacts", { auth: true })
  return res.map((u) => fromJson(UserSchema, u as never))
}

export interface MessagesPage {
  messages: MessageShape[]
  watermark: bigint
  /**
   * Highest (delivered, read) seq reached by anyone other than the caller, as
   * of the fetch. Only sent by the paginated-open endpoint; absent on the
   * difference/search pages, which hydrate into an already-open conversation.
   */
  peerDeliveredSeq: bigint
  peerReadSeq: bigint
}

interface MessagesRaw {
  messages: { [k: string]: unknown }[]
  watermark: number | string
  peer_delivered_seq?: number | string | null
  peer_read_seq?: number | string | null
}

export async function chatMessages(
  chatId: string,
  beforeSeq: bigint = 18446744073709551615n,
  limit = 50,
): Promise<MessagesPage> {
  const raw = await request<MessagesRaw>(
    `/v1/chats/${chatId}/messages?before_seq=${beforeSeq.toString()}&limit=${limit}`,
    { auth: true },
  )
  return {
    messages: raw.messages.map((m) => fromJson(MessageSchema, m as never)),
    watermark: toBigInt(raw.watermark),
    peerDeliveredSeq: toBigInt(raw.peer_delivered_seq),
    peerReadSeq: toBigInt(raw.peer_read_seq),
  }
}

export async function chatDifference(chatId: string, afterSeq: bigint): Promise<MessagesPage> {
  const raw = await request<MessagesRaw>(
    `/v1/chats/${chatId}/difference?after_seq=${afterSeq.toString()}&limit=1000`,
    { auth: true },
  )
  return {
    messages: raw.messages.map((m) => fromJson(MessageSchema, m as never)),
    watermark: toBigInt(raw.watermark),
    peerDeliveredSeq: toBigInt(raw.peer_delivered_seq),
    peerReadSeq: toBigInt(raw.peer_read_seq),
  }
}

/** Ctrl+F search results — same shape as MessagesPage so the panel hydrates
 *  hits through the exact message-list path it already uses. */
export interface SearchPage extends MessagesPage {}

interface SearchRaw {
  messages: { [k: string]: unknown }[]
  watermark: number | string
}

/**
 * Full-text search within a chat, newest first, paginated backwards via
 * beforeSeq — the identical wire the server Search endpoint returns, so the
 * panel builds a jump-to-message list like any messages page.
 */
export async function chatSearch(
  chatId: string,
  query: string,
  beforeSeq: bigint = 18446744073709551615n,
  limit = 50,
): Promise<SearchPage> {
  const raw = await request<SearchRaw>(
    `/v1/chats/${chatId}/search?q=${encodeURIComponent(query)}&before_seq=${beforeSeq.toString()}&limit=${limit}`,
    { auth: true },
  )
  return {
    messages: raw.messages.map((m) => fromJson(MessageSchema, m as never)),
    watermark: toBigInt(raw.watermark),
    peerDeliveredSeq: 0n,
    peerReadSeq: 0n,
  }
}

/**
 * Global full-text search across every conversation the caller belongs to,
 * newest first. `kind` narrows to a stored row kind ("" = any) and matches the
 * server's accepted set exactly, so an unsupported value fails loudly rather
 * than silently returning nothing.
 *
 * Pagination is an opaque (beforeTs, beforeId) cursor taken from the last hit,
 * because global results are ordered by (created_at, id) rather than by the
 * per-chat seq that chatSearch pages on.
 */
export async function globalSearch(
  query: string,
  kind = "",
  beforeTs = 0n,
  beforeId = "",
  limit = 50,
): Promise<MessageShape[]> {
  const params = new URLSearchParams({ q: query, limit: String(limit) })
  if (kind) params.set("kind", kind)
  if (beforeTs > 0n) {
    params.set("before_ts", beforeTs.toString())
    if (beforeId) params.set("before_id", beforeId)
  }
  const raw = await request<{ messages: { [k: string]: unknown }[] }>(`/v1/search/messages?${params}`, {
    auth: true,
  })
  return raw.messages.map((m) => fromJson(MessageSchema, m as never))
}

/**
 * Persists the caller's draft for a conversation. Sending an empty string
 * clears it on the server (kept in sync with the chat-list DTO).
 */
export async function saveChatDraft(chatId: string, draft: string): Promise<void> {
  await request(`/v1/chats/${encodeURIComponent(chatId)}/draft`, {
    method: "PUT",
    body: { draft },
    auth: true,
  })
}

export async function setChatPin(chatId: string, pinned: boolean): Promise<void> {
  await request(`/v1/chats/${encodeURIComponent(chatId)}/pin`, {
    method: "POST",
    body: { pinned },
    auth: true,
  })
}

export async function setChatArchive(chatId: string, archived: boolean): Promise<void> {
  await request(`/v1/chats/${encodeURIComponent(chatId)}/archive`, {
    method: "POST",
    body: { archived },
    auth: true,
  })
}

/** until === undefined unmutes; otherwise treats it as an ISO timestamp. */
export async function setChatMute(chatId: string, until?: Date): Promise<void> {
  await request(`/v1/chats/${encodeURIComponent(chatId)}/mute`, {
    method: "POST",
    body: { until: until ? until.toISOString() : null },
    auth: true,
  })
}

/** Deletes the conversation for every member ("delete for everyone"). */
export async function deleteChat(chatId: string): Promise<void> {
  await request(`/v1/chats/${encodeURIComponent(chatId)}`, {
    method: "DELETE",
    auth: true,
  })
}

export type PushKeyResponse = { publicKey: string; enabled: boolean }

export type PushSubscriptionJson = {
  endpoint: string
  keys: { p256dh: string; auth: string }
}

/** The VAPID application server key; `enabled:false` when push is not configured. */
export async function pushKey(): Promise<PushKeyResponse> {
  return request<PushKeyResponse>("/v1/push/key", { auth: true })
}

export async function pushSubscribe(sub: PushSubscriptionJson): Promise<void> {
  await request("/v1/push/subscribe", { method: "POST", body: sub, auth: true })
}

export async function pushUnsubscribe(endpoint: string): Promise<void> {
  await request("/v1/push/unsubscribe", { method: "POST", body: { endpoint }, auth: true })
}

/**
 * The conversation's pinned message, if any. The wire top-level key is
 * `message: Message|null` — null when nothing is pinned.
 */
export async function pinnedMessage(chatId: string): Promise<MessageShape | undefined> {
  const res = await request<{ message?: { [k: string]: unknown } | null }>(
    `/v1/chats/${encodeURIComponent(chatId)}/pinned`,
    { auth: true },
  )
  return res.message ? fromJson(MessageSchema, res.message as never) : undefined
}

/**
 * Pins or unpins a message in a conversation. The server broadcasts the
 * change to every member over the socket; the response echoes the resulting
 * pinned message (or null) so the UI can reconcile its own optimistic state.
 *
 * A 204 is the conventional reply to a successful pin, and request() maps an
 * empty body to undefined, so the body is optional here: reading a field off
 * it unconditionally threw a TypeError out of the function instead of returning
 * the documented "no change echoed".
 */
export async function setMessagePin(
  chatId: string,
  messageId: string,
  pinned: boolean,
): Promise<MessageShape | undefined> {
  const res = await request<{ message?: { [k: string]: unknown } | null } | undefined>(
    `/v1/chats/${encodeURIComponent(chatId)}/messages/${encodeURIComponent(messageId)}/pin`,
    { method: "POST", body: { pinned }, auth: true },
  )
  return res?.message ? fromJson(MessageSchema, res.message as never) : undefined
}

// ---- files / attachments --------------------------------------------------

export type UploadKind = "photo" | "file" | "thumb" | "audio" | "video" | "auto"

function rawToFile(raw: { [k: string]: unknown }): FileShape {
  return fromJson(FileSchema, raw as never)
}

/**
 * Uploads an attachment through an XHR so per-byte progress is visible. The
 * returned File proto carries the server-assigned id used by media messages.
 * Pass an AbortSignal to cancel the transfer (used for the single-part path of
 * small attachments).
 */
export function uploadFile(
  file: globalThis.File,
  kind: UploadKind,
  onProgress?: (percent: number) => void,
  retried = false,
  signal?: AbortSignal,
): Promise<FileShape> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new ApiError(0, "cancelled"))
      return
    }
    const xhr = new XMLHttpRequest()
    xhr.open("POST", `${BASE}/v1/files`)
    if (accessToken) xhr.setRequestHeader("Authorization", `Bearer ${accessToken}`)
    if (onProgress) {
      xhr.upload.onprogress = (e) => {
        if (e.lengthComputable) onProgress(Math.round((e.loaded / e.total) * 100))
      }
    }
    let settled = false
    const done = (fn: () => void) => {
      if (settled) return
      settled = true
      fn()
    }
    signal?.addEventListener("abort", () => xhr.abort())
    const fail = (status: number, message: string) => done(() => reject(new ApiError(status, message)))
    xhr.onabort = () => fail(0, "cancelled")
    xhr.onload = async () => {
      if (xhr.status === 401 && !retried) {
        if (await tryRefresh()) {
          done(() => resolve(uploadFile(file, kind, onProgress, true, signal)))
        } else {
          fail(401, "unauthorized")
        }
        return
      }
      if (xhr.status < 200 || xhr.status >= 300) {
        let message = `HTTP ${xhr.status}`
        try {
          const body = JSON.parse(xhr.responseText) as { error?: string }
          if (body.error) message = body.error
        } catch {
          /* non-json body */
        }
        fail(xhr.status, message)
        return
      }
      try {
        const body = JSON.parse(xhr.responseText) as { file?: { [k: string]: unknown } }
        done(() => resolve(rawToFile(body.file ?? {})))
      } catch {
        fail(xhr.status, "upload response could not be parsed")
      }
    }
    xhr.onerror = () => fail(0, "network error")
    const form = new FormData()
    form.append("file", file, file.name)
    form.append("kind", kind)
    xhr.send(form)
  })
}

/** Progress snapshot shared by resumable upload callbacks. */
export interface ResumableProgress {
  /** Bytes acknowledged by the server so far. */
  sent: number
  total: number
  percent: number
}

/**
 * Starts a chunked multipart upload, streams 5 MiB parts (S3's minimum for
 * non-final parts) with per-part retries (a dropped part resumes on the next
 * attempt), and completes with a client-computed SHA-256. Throwing an
 * AbortError aborts the session on the server.
 */
export async function uploadFileResumable(
  file: globalThis.File,
  kind: UploadKind,
  onProgress?: (p: ResumableProgress) => void,
  signal?: AbortSignal,
): Promise<FileShape> {
  const PART = 5 << 20
  const tries = 3
  const numParts = Math.max(1, Math.ceil(file.size / PART))
  const init = await request<{ upload_id: string }>("/v1/files/upload", {
    method: "POST",
    body: { name: file.name, mime: file.type, kind, size: file.size },
    auth: true,
  })
  const uploadId = init.upload_id
  const sha256 = await sha256Hex(file)
  let sent = 0
  let failed: unknown = null
  for (let part = 1; part <= numParts; part++) {
    const start = (part - 1) * PART
    const blob = file.slice(start, Math.min(start + PART, file.size))
    for (let attempt = 0; attempt <= tries; attempt++) {
      try {
        await putPart(uploadId, part, blob, signal)
        sent += blob.size
        onProgress?.({ sent, total: file.size, percent: Math.round((sent / file.size) * 100) })
        failed = null
        break
      } catch (err) {
        if (signal?.aborted || attempt === tries) {
          failed = err
          break
        }
        await new Promise((r) => setTimeout(r, Math.min(400 * (attempt + 1), 2000)))
      }
    }
    if (failed !== null) break
  }
  if (failed !== null) {
    await abortUpload(uploadId).catch(() => {})
    if (signal?.aborted) throw new ApiError(0, "cancelled")
    throw failed
  }
  try {
    const res = await request<{ file?: { [k: string]: unknown } }>(
      `/v1/files/upload/${encodeURIComponent(uploadId)}/complete`,
      { method: "POST", body: { sha256 }, auth: true },
    )
    return rawToFile(res.file ?? {})
  } catch (err) {
    await abortUpload(uploadId).catch(() => {})
    throw err
  }
}

async function putPart(
  uploadId: string,
  partNumber: number,
  blob: Blob,
  signal?: AbortSignal,
  retried = false,
): Promise<void> {
  const res = await fetch(`${BASE}/v1/files/upload/${encodeURIComponent(uploadId)}/parts/${partNumber}`, {
    method: "PUT",
    headers: accessToken ? { Authorization: `Bearer ${accessToken}` } : {},
    body: blob,
    signal,
  })
  if (res.status === 401 && accessToken && !retried) {
    if (await tryRefresh()) return putPart(uploadId, partNumber, blob, signal, true)
    throw new ApiError(401, "unauthorized")
  }
  if (!res.ok) {
    let message = `HTTP ${res.status}`
    try {
      const body = (await res.json()) as { error?: string }
      if (body.error) message = body.error
    } catch {
      /* non-json body */
    }
    throw new ApiError(res.status, message)
  }
}

async function abortUpload(uploadId: string): Promise<void> {
  await request(`/v1/files/upload/${encodeURIComponent(uploadId)}`, {
    method: "DELETE",
    auth: true,
  })
}

/** SHA-256 hex digest of a Blob via WebCrypto, matching the wire checksum. */
export async function sha256Hex(blob: Blob): Promise<string> {
  const buf = await blob.arrayBuffer()
  const digest = await crypto.subtle.digest("SHA-256", buf)
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("")
}

/**
 * Points a photo at its self-uploaded preview. Returns the updated photo file
 * carrying thumbnail_file_id.
 */
export async function linkThumbnail(photoId: string, thumbId: string): Promise<FileShape> {
  const res = await request<{ file?: { [k: string]: unknown } }>(
    `/v1/files/${encodeURIComponent(photoId)}/thumbnail`,
    { method: "PATCH", body: { thumbnail_file_id: thumbId }, auth: true },
  )
  return rawToFile(res.file ?? {})
}

/**
 * Cap on cached files. Both caches below hold whole file bodies for the life of
 * the window, so without a bound a long scroll through a media-heavy channel
 * grows memory until the tab is killed. The two caps are independent, so the
 * worst case is bounded at twice this many bodies rather than unbounded.
 *
 * Evicting is safe because every caller re-resolves on mount, so a bubble that
 * scrolls back just re-downloads.
 */
const FILE_CACHE_LIMIT = 300

const blobUrlCache = new Map<string, Promise<string>>()
const fileBlobCache = new Map<string, Promise<Blob>>()

/**
 * Marks `id` as most-recently-used, drops the oldest entries past the limit, and
 * returns the evicted values so the caller can release them.
 */
function touch<V>(cache: Map<string, V>, id: string, value: V): V[] {
  cache.delete(id)
  cache.set(id, value)
  const evicted: V[] = []
  while (cache.size > FILE_CACHE_LIMIT) {
    const oldest = cache.entries().next()
    if (oldest.done) break
    cache.delete(oldest.value[0])
    evicted.push(oldest.value[1])
  }
  return evicted
}

/** The actual download. Kept separate so a 401 retry cannot re-enter the cache. */
async function loadFileBlob(id: string, retried: boolean): Promise<Blob> {
  const headers: Record<string, string> = {}
  if (accessToken) headers["Authorization"] = `Bearer ${accessToken}`
  const res = await fetch(`${BASE}/v1/files/${encodeURIComponent(id)}`, { headers })
  if (res.status === 401 && !retried && accessToken) {
    if (await tryRefresh()) return loadFileBlob(id, true)
  }
  if (!res.ok) throw new ApiError(res.status, "download failed")
  return res.blob()
}

/**
 * Downloads a file id to a Blob. This is the one place the bytes are read:
 * anything that needs to re-inspect the file (decoding a waveform peak array,
 * say) goes through the cached Blob instead of re-fetching its own object URL,
 * so a clip is never pulled over the network twice.
 *
 * The in-flight request is memoized, not just the result, because the message
 * list is virtualized and mounts a burst of bubbles at once — memoizing only
 * the resolved blob would start one download per bubble in that burst.
 */
export function fileBlob(id: string): Promise<Blob> {
  const hit = fileBlobCache.get(id)
  if (hit) {
    touch(fileBlobCache, id, hit)
    return hit
  }
  const task = loadFileBlob(id, false).catch((err: unknown) => {
    // Never cache a failure: a transient 500 must not strand the id for the
    // life of the window, or the bubble's own retry button would be useless.
    fileBlobCache.delete(id)
    throw err
  })
  touch(fileBlobCache, id, task)
  return task
}

/**
 * Resolves an authenticated blob: URL for a file id (object URLs bypass the
 * Authorization header that <img> cannot send). Results are cached per id.
 */
export function fileBlobUrl(id: string): Promise<string> {
  const hit = blobUrlCache.get(id)
  if (hit) {
    touch(blobUrlCache, id, hit)
    return hit
  }
  const task = fileBlob(id)
    .then((blob) => URL.createObjectURL(blob))
    .catch((err: unknown) => {
      blobUrlCache.delete(id)
      throw err
    })
  // An object URL pins its Blob in the URL registry, so dropping the map entry
  // alone would not free the bytes; the revoked URL is what actually releases
  // them.
  for (const gone of touch(blobUrlCache, id, task)) {
    void gone.then((url) => URL.revokeObjectURL(url)).catch(() => {})
  }
  return task
}

// ---- groups, channels, invites, threads -----------------------------------
//
// The authority model matters for this whole section: the server resolves
// `myPermissions` and hands it over, and the UI renders exactly that. A client
// that re-derived role defaults, per-member overrides, and the channel kind's
// posting floor from the role name would be a second copy of those rules that
// could drift from the server's, and the drift would show up as controls the
// client offers and the server refuses. So `myPermissions` is the only thing
// that decides what a control may do here. The remaining rules — strict
// lower-rank mutation, no self-escalation, the single owner — are not mirrored
// either; the client sends the intent and renders the 403 if it comes back.

/**
 * A member row as the server lists it. `permissions` is that member's effective
 * set, already resolved by the server, so a permission editor can render a real
 * checkbox instead of guessing from the role name.
 */
export interface MemberDTO {
  userId: string
  role: string
  username: string
  displayName: string
  avatarFileId?: string
  joinedAt: string
  permissions: string[]
}

/** The group/channel info payload, including one page of members. */
export interface ChatInfoDTO {
  id: string
  kind: string
  title: string
  description: string
  avatarFileId?: string
  ownerId: string
  memberCount: number
  slowModeSeconds: number
  myRole: string
  /** The caller's effective permissions, already narrowed by the chat kind. */
  myPermissions: string[]
  members: MemberDTO[]
  membersOffset: number
  hasMoreMembers: boolean
  /**
   * Whether this channel accepts new replies. Absent from a server that predates
   * the field, so it is read defensively and defaults to true: a client talking
   * to an older server should show the affordance and let the reply attempt be
   * judged, not silently hide a feature that does not exist there anyway.
   */
  discussionsEnabled: boolean
}

export interface InviteLinkDTO {
  id: string
  label: string
  requiresApproval: boolean
  maxUses?: number
  useCount: number
  expiresAt?: string
  createdAt: string
  createdBy: string
}

export interface JoinRequestDTO {
  id: string
  userId: string
  username: string
  displayName: string
  avatarFileId?: string
  note: string
  createdAt: string
}

function parseMember(raw: { [k: string]: unknown }): MemberDTO {
  return {
    userId: raw.user_id as string,
    role: raw.role as string,
    username: (raw.username as string) ?? "",
    displayName: (raw.display_name as string) ?? "",
    avatarFileId: (raw.avatar_file_id as string) ?? undefined,
    joinedAt: (raw.joined_at as string) ?? "",
    permissions: (raw.permissions as string[]) ?? [],
  }
}

export function parseChatInfo(raw: { [k: string]: unknown }): ChatInfoDTO {
  const members = Array.isArray(raw.members) ? (raw.members as { [k: string]: unknown }[]) : []
  return {
    id: raw.id as string,
    kind: raw.kind as string,
    title: (raw.title as string) ?? "",
    description: (raw.description as string) ?? "",
    avatarFileId: (raw.avatar_file_id as string) ?? undefined,
    ownerId: (raw.owner_id as string) ?? "",
    memberCount: (raw.member_count as number) ?? 0,
    slowModeSeconds: (raw.slow_mode_seconds as number) ?? 0,
    myRole: (raw.my_role as string) ?? "",
    // Go marshals a nil slice as null, so the default is required here rather
    // than defensive: a member with no permissions is a real case.
    myPermissions: (raw.my_permissions as string[]) ?? [],
    members: members.map(parseMember),
    membersOffset: (raw.members_offset as number) ?? 0,
    hasMoreMembers: (raw.has_more_members as boolean) ?? false,
    // Defaults to true for the reason given on the field: a server that does not
    // send the key has no switch to report, and showing the affordance is the
    // harmless direction to be wrong in.
    discussionsEnabled: (raw.discussions_enabled as boolean) ?? true,
  }
}

function parseInvite(raw: { [k: string]: unknown }): InviteLinkDTO {
  return {
    id: raw.id as string,
    label: (raw.label as string) ?? "",
    requiresApproval: (raw.requires_approval as boolean) ?? false,
    maxUses: (raw.max_uses as number) ?? undefined,
    useCount: (raw.use_count as number) ?? 0,
    expiresAt: (raw.expires_at as string) ?? undefined,
    createdAt: (raw.created_at as string) ?? "",
    createdBy: (raw.created_by as string) ?? "",
  }
}

function parseJoinRequest(raw: { [k: string]: unknown }): JoinRequestDTO {
  return {
    id: raw.id as string,
    userId: raw.user_id as string,
    username: (raw.username as string) ?? "",
    displayName: (raw.display_name as string) ?? "",
    avatarFileId: (raw.avatar_file_id as string) ?? undefined,
    note: (raw.note as string) ?? "",
    createdAt: (raw.created_at as string) ?? "",
  }
}

const cid = encodeURIComponent

export async function createGroup(input: {
  title: string
  kind?: "group" | "channel"
  description?: string
  memberIds?: string[]
}): Promise<ChatDTO> {
  const raw = await request<ChatRaw>("/v1/chats/group", {
    method: "POST",
    body: {
      title: input.title,
      kind: input.kind ?? "group",
      description: input.description ?? "",
      member_ids: input.memberIds ?? [],
    },
    auth: true,
  })
  return parseChatDTO(raw)
}

/**
 * Reads a chat's shared settings plus one page of its members. The member page
 * is server-paginated because a channel is expected to be large; `offset` walks
 * it, and the caller knows it is looking at a subset only via `hasMoreMembers`.
 */
export async function getChatInfo(
  chatId: string,
  page?: { limit?: number; offset?: number },
): Promise<ChatInfoDTO> {
  const qs = new URLSearchParams()
  if (page?.limit !== undefined) qs.set("limit", String(page.limit))
  if (page?.offset !== undefined) qs.set("offset", String(page.offset))
  const q = qs.toString()
  const raw = await request<{ [k: string]: unknown }>(
    `/v1/chats/${cid(chatId)}/info${q ? `?${q}` : ""}`,
    { auth: true },
  )
  return parseChatInfo(raw)
}

export async function addMembers(chatId: string, userIds: string[]): Promise<number> {
  const res = await request<{ added?: number }>(`/v1/chats/${cid(chatId)}/members`, {
    method: "POST",
    body: { user_ids: userIds },
    auth: true,
  })
  return res.added ?? 0
}

export async function removeMember(chatId: string, userId: string): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}/members/${cid(userId)}`, { method: "DELETE", auth: true })
}

export async function setMemberRole(chatId: string, userId: string, role: string): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}/members/${cid(userId)}/role`, {
    method: "POST",
    body: { role },
    auth: true,
  })
}

/**
 * `grant` and `revoke` are the two halves of a per-member override, not a
 * replacement list: the server applies them to the role defaults, so sending
 * only `grant` leaves the role's other permissions in place.
 */
export async function setMemberPerms(
  chatId: string,
  userId: string,
  grant: string[],
  revoke: string[],
): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}/members/${cid(userId)}/permissions`, {
    method: "PUT",
    body: { grant, revoke },
    auth: true,
  })
}

export async function transferOwnership(chatId: string, userId: string): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}/members/${cid(userId)}/transfer`, {
    method: "POST",
    body: { user_id: userId },
    auth: true,
  })
}

/** Leaving is not undoable from the client, so callers confirm with the user. */
export async function leaveGroup(chatId: string): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}/leave`, { method: "POST", auth: true })
}

/**
 * Omitted fields are left alone; `description: ""` clears the description. The
 * server distinguishes the two because it decodes the patch into pointers.
 */
export async function updateChatMeta(
  chatId: string,
  patch: { title?: string; description?: string; slow_mode_seconds?: number },
): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}`, { method: "PATCH", body: patch, auth: true })
}

/** The token is in this response and nowhere else; the caller must show it now. */
export async function createInviteLink(
  chatId: string,
  input: { label?: string; requires_approval?: boolean; max_uses?: number; expires_in_seconds?: number },
): Promise<{ link: InviteLinkDTO; token: string }> {
  const res = await request<{ link: { [k: string]: unknown }; token: string }>(
    `/v1/chats/${cid(chatId)}/invites`,
    { method: "POST", body: input, auth: true },
  )
  return { link: parseInvite(res.link ?? {}), token: res.token }
}

export async function listInviteLinks(chatId: string): Promise<InviteLinkDTO[]> {
  // A bare array, not a wrapper object.
  const res = await request<{ [k: string]: unknown }[]>(`/v1/chats/${cid(chatId)}/invites`, {
    auth: true,
  })
  return res.map(parseInvite)
}

export async function revokeInviteLink(chatId: string, linkId: string): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}/invites/${cid(linkId)}`, { method: "DELETE", auth: true })
}

/**
 * The three outcomes are all success and lead to three different screens, so
 * this returns the whole result rather than collapsing it to a boolean.
 * `chat` is only set when the caller actually joined.
 */
export interface RedeemResult {
  chatId: string
  pending: boolean
  alreadyMember: boolean
  chat?: ChatDTO
}

export async function redeemInvite(token: string): Promise<RedeemResult> {
  const res = await request<{ [k: string]: unknown }>("/v1/chats/invites/redeem", {
    method: "POST",
    body: { token },
    auth: true,
  })
  return {
    chatId: (res.chat_id as string) ?? "",
    pending: (res.pending as boolean) ?? false,
    alreadyMember: (res.already_member as boolean) ?? false,
    chat: res.chat ? parseChatDTO(res.chat as ChatRaw) : undefined,
  }
}

export async function listJoinRequests(chatId: string): Promise<JoinRequestDTO[]> {
  // Registered as POST upstream: it takes pagination params and the admin pane
  // is not a public listing that anything should be able to prefetch.
  const res = await request<{ [k: string]: unknown }[]>(`/v1/chats/${cid(chatId)}/join-requests`, {
    method: "POST",
    auth: true,
  })
  return res.map(parseJoinRequest)
}

export async function decideJoinRequest(
  chatId: string,
  requestId: string,
  approve: boolean,
): Promise<void> {
  await request(`/v1/chats/${cid(chatId)}/join-requests/${cid(requestId)}/decide`, {
    method: "POST",
    body: { approve },
    auth: true,
  })
}

/**
 * Records that the caller has seen a channel post. `counted` false means this
 * view was already recorded, which is a success: the total the caller holds is
 * still correct. Safe to call on every scroll settle.
 */
export async function recordView(
  chatId: string,
  messageId: string,
): Promise<{ counted: boolean; viewCount: number }> {
  const res = await request<{ counted?: boolean; view_count?: number }>(
    `/v1/chats/${cid(chatId)}/messages/${cid(messageId)}/view`,
    { method: "POST", auth: true },
  )
  return { counted: res.counted ?? false, viewCount: res.view_count ?? 0 }
}

export interface ReplyResult {
  message: MessageShape
  created: boolean
  /** The post's live reply total as of this write, read back server-side. */
  commentCount: number
}

/**
 * Posts a reply under a channel post. The body is a full SendMessage envelope
 * rather than a text field because a reply is an ordinary message in the
 * channel's own stream: it gets the same idempotency key, the same content kinds
 * and the same `client_message_id` retry contract as any other send. The post it
 * answers is named by the path and cannot be set by the caller in the body.
 *
 * `commentCount` comes back from the same transaction that wrote the reply, so
 * the caller adopts the server's number rather than incrementing its own — which
 * is what keeps two people replying at once from disagreeing about the total.
 */
export async function postReply(
  chatId: string,
  postMessageId: string,
  msg: SendMessage,
): Promise<ReplyResult> {
  const res = await request<{
    message: { [k: string]: unknown }
    created?: boolean
    comment_count?: number
  }>(`/v1/chats/${cid(chatId)}/messages/${cid(postMessageId)}/replies`, {
    method: "POST",
    // Canonical protobuf JSON, matching the pbJSON the server replies with.
    body: toJson(SendMessageSchema, msg),
    auth: true,
  })
  return {
    message: fromJson(MessageSchema, res.message as never),
    created: res.created ?? false,
    commentCount: res.comment_count ?? 0,
  }
}

/**
 * Lists a post's replies for the inline expansion, oldest first, paging
 * backwards on `before_seq` the same way the channel does.
 *
 * The post itself is not included. A 404 means the post is gone, which the
 * caller renders as an empty discussion rather than an error: a post whose
 * channel was left is not something worth interrupting anyone over.
 */
export async function listReplies(
  chatId: string,
  postMessageId: string,
  beforeSeq?: bigint,
  limit = 50,
): Promise<MessageShape[]> {
  const qs = new URLSearchParams({ limit: String(limit) })
  // Omitted rather than sent as 0: 0 would page from before the first message
  // and return nothing.
  if (beforeSeq !== undefined && beforeSeq > 0n) qs.set("before_seq", beforeSeq.toString())
  const res = await request<{ replies?: { [k: string]: unknown }[] }>(
    `/v1/chats/${cid(chatId)}/messages/${cid(postMessageId)}/replies?${qs.toString()}`,
    { auth: true },
  )
  // The server pages backwards — `seq < before_seq` ordered descending — because
  // that is the direction a keyset walk can use the previous page's oldest item
  // for. Reading order is the opposite, so the page is reversed here and every
  // caller receives oldest-first without having to know the paging direction.
  return (res.replies ?? []).map((r) => fromJson(MessageSchema, r as never)).reverse()
}

/**
 * Turns a channel's discussion surface on or off.
 *
 * Turning it off hides the affordance and refuses new replies; replies that
 * already exist stay readable, so this is not destructive and needs no warning
 * beyond the control itself.
 */
export async function setDiscussionsEnabled(
  chatId: string,
  enabled: boolean,
): Promise<boolean> {
  const res = await request<{ discussions_enabled?: boolean }>(
    `/v1/chats/${cid(chatId)}/discussions`,
    { method: "PATCH", body: { enabled }, auth: true },
  )
  return res.discussions_enabled ?? enabled
}

/**
 * True when the server refused a reply because an admin disabled discussions.
 *
 * This is deliberately a distinct answer from a permission failure, and the
 * client needs to tell them apart: someone who is perfectly allowed to reply
 * should be told an admin turned the surface off, not that they may not do it.
 * The server writes the stable token `discussions_disabled` into `error`, which
 * `request` surfaces as the ApiError's message, so this compares exactly rather
 * than pattern-matching prose.
 */
export function isDiscussionsDisabled(err: unknown): boolean {
  return err instanceof ApiError && err.status === 403 && err.message === "discussions_disabled"
}

/**
 * The permission vocabulary, in a stable order, as wire keys.
 *
 * A permission editor needs to offer every permission, not only the ones the
 * caller holds, so this cannot be derived from `myPermissions` — an owner's list
 * and a member's list are different subsets and neither can offer what the other
 * can grant. The keys are untranslated: this is a wire value, and the client
 * renders a label it knows or falls back to the key itself.
 */
export async function listPermissions(): Promise<string[]> {
  const res = await request<{ permissions?: string[] }>("/v1/permissions", { auth: true })
  return res.permissions ?? []
}

// ---- bots ------------------------------------------------------------------

export interface BotDTO {
  user_id: string
  owner_id: string
  username: string
  display_name: string
  webhook_url?: string
  created_at: string
}

/**
 * The registration response, which carries the token.
 *
 * Kept as its own type rather than folded into BotDTO because the token appears
 * here and nowhere else, ever: not in the list, not in the get, and not on the
 * server to be shown again. A caller that wants to keep it must take it now; a
 * caller that loses it rotates. The type existing separately is the reminder.
 */
export interface BotWithToken {
  bot: BotDTO
  token: string
}

/** The path secret from setting a webhook. Also returned exactly once. */
export interface BotWebhookSecret {
  url: string
  secret: string
  webhook_path: string
}

export async function listBots(): Promise<BotDTO[]> {
  const res = await request<{ bots?: BotDTO[] }>("/v1/bots", { auth: true })
  return res.bots ?? []
}

export async function getBot(id: string): Promise<BotDTO> {
  return request<BotDTO>(`/v1/bots/${encodeURIComponent(id)}`, { auth: true })
}

export async function createBot(username: string, displayName: string): Promise<BotWithToken> {
  return request<BotWithToken>("/v1/bots", {
    method: "POST",
    body: { username, display_name: displayName },
    auth: true,
  })
}

export async function deleteBot(id: string): Promise<void> {
  await request(`/v1/bots/${encodeURIComponent(id)}`, { method: "DELETE", auth: true })
}

/**
 * Mint a new token for a bot, invalidating the old one.
 *
 * The response carries the token and nothing else: there is no "show token"
 * endpoint on the server, by design, so this is the only way back in after a
 * leak or a loss.
 */
export async function rotateBotToken(id: string): Promise<string> {
  const res = await request<{ token: string }>(`/v1/bots/${encodeURIComponent(id)}/token`, {
    method: "POST",
    auth: true,
  })
  return res.token
}

/** Point the bot at a webhook URL, or pass "" to clear it and stop delivery. */
export async function setBotWebhook(
  id: string,
  url: string,
): Promise<BotWebhookSecret | { cleared: true }> {
  return request<BotWebhookSecret | { cleared: true }>(
    `/v1/bots/${encodeURIComponent(id)}/webhook`,
    { method: "PUT", body: { url }, auth: true },
  )
}

export async function addBotToChat(chatId: string, botUserId: string): Promise<void> {
  await request(`/v1/chats/${encodeURIComponent(chatId)}/bots`, {
    method: "POST",
    body: { bot_user_id: botUserId },
    auth: true,
  })
}

export async function removeBotFromChat(chatId: string, botId: string): Promise<void> {
  await request(
    `/v1/chats/${encodeURIComponent(chatId)}/bots/${encodeURIComponent(botId)}`,
    { method: "DELETE", auth: true },
  )
}

/**
 * Report a button tap. Resolves once the server has *accepted* the tap for
 * delivery, which is not the same as the bot having seen it: the reply is
 * queued onto a bounded pool and the endpoint deliberately answers 202. So this
 * is enough to clear a spinner, and not enough to show a delivered receipt.
 *
 * The bot is not named here. It is resolved from the message that carries the
 * button, so a tap cannot be steered at a bot that did not post it.
 */
export async function sendMessageCallback(
  chatId: string,
  messageId: string,
  callbackData: string,
): Promise<{ accepted: boolean; update_id: string }> {
  return request<{ accepted: boolean; update_id: string }>(
    `/v1/chats/${encodeURIComponent(chatId)}/messages/${encodeURIComponent(messageId)}/callback`,
    { method: "POST", body: { callback_data: callbackData }, auth: true },
  )
}

// ---- GIF picker -----------------------------------------------------------

/**
 * One search result from the configured provider.
 *
 * A plain interface rather than a protobuf schema, because this is not a message
 * content type: nothing here is ever stored. The urls are fetched by the client,
 * uploaded through the ordinary attachment path, and only then does the result
 * become a message with a file behind it. The provider being a third party is
 * why the server vets these urls before they arrive.
 */
export interface GifResult {
  id: string
  preview_url: string
  media_url: string
  width: number
  height: number
}

/**
 * Search the GIF provider.
 *
 * Rejects with an ApiError carrying 404 when the deployment has no provider
 * configured, which is the signal to hide the tab rather than to show an empty
 * picker. That distinction is the reason this does not resolve to an empty list
 * on failure: "not configured" and "nothing matched" look identical to a caller
 * that only sees results.
 */
export async function searchGifs(q: string): Promise<GifResult[]> {
  const res = await request<{ results?: GifResult[] }>(`/v1/gifs?q=${encodeURIComponent(q)}`, {
    auth: true,
  })
  return res.results ?? []
}
