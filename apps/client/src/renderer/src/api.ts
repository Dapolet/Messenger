import { fromJson } from "@bufbuild/protobuf"
import {
  File as FileShape,
  FileSchema,
  MessageSchema,
  Message as MessageShape,
  User,
  UserSchema,
} from "@morse/shared"
import type { MorseBridge } from "../../preload/api"

// The exposed subset of the preload API. Web mode lacks it entirely.
const bridge: MorseBridge | undefined = (globalThis as { morse?: MorseBridge }).morse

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

let accessToken: string | null = null

function readStoredRefresh(): string | null {
  if (bridge) return bridge.getRefreshToken()
  try {
    return localStorage.getItem("morse.refresh")
  } catch {
    return null
  }
}

let refreshToken: string | null = readStoredRefresh()

function persistRefresh(token: string | null): void {
  if (bridge) {
    if (token) bridge.setRefreshToken(token)
    else bridge.clearRefreshToken()
    return
  }
  try {
    if (token) localStorage.setItem("morse.refresh", token)
    else localStorage.removeItem("morse.refresh")
  } catch {
    /* storage unavailable */
  }
}

function setTokens(res: AuthResponse): void {
  accessToken = res.access_token
  refreshToken = res.refresh_token
  persistRefresh(res.refresh_token)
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
    const key = "morse.device_id"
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
  const headers: Record<string, string> = {}
  if (init?.body !== undefined) headers["Content-Type"] = "application/json"
  if (init?.auth && accessToken) headers["Authorization"] = `Bearer ${accessToken}`
  const signal = "timeout" in AbortSignal ? AbortSignal.timeout(10_000) : undefined
  const res = await fetch(`${BASE}${path}`, {
    method: init?.method ?? "GET",
    headers,
    body: init?.body !== undefined ? JSON.stringify(init.body) : undefined,
    signal,
  })
  if (res.status === 401 && init?.auth && !retried) {
    const ok = await tryRefresh()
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
    throw new ApiError(res.status, message)
  }
  if (res.status === 204 || res.status === 205) return undefined as T
  const text = await res.text()
  return (text.length > 0 ? JSON.parse(text) : undefined) as T
}

async function tryRefresh(): Promise<boolean> {
  if (!refreshToken) return false
  try {
    const res = await request<AuthResponse>("/v1/auth/refresh", {
      method: "POST",
      body: { refresh_token: refreshToken, device: deviceInfo() },
    })
    setTokens(res)
    return true
  } catch {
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
  const res = await request<AuthResponse>("/v1/auth/verify-code", {
    method: "POST",
    body: { destination, kind: "email", code, device: deviceInfo() },
  })
  setTokens(res)
  return { user: fromJson(UserSchema, res.user as never), expiresIn: res.expires_in }
}

/** Attempts a session restore from the persisted refresh token. */
export async function restoreSession(): Promise<User | null> {
  if (!refreshToken) return null
  const ok = await tryRefresh()
  if (!ok) {
    clearTokens()
    return null
  }
  return me()
}

/**
 * Best-effort server-side logout: removes the current session row so it no
 * longer appears in the device list. The access token is captured synchronously
 * and the call is fire-and-forget (no refresh-on-401), so local sign-out stays
 * instant and works offline.
 */
export function logoutSession(): void {
  const token = accessToken
  if (!token) return
  const signal = "timeout" in AbortSignal ? AbortSignal.timeout(5_000) : undefined
  void fetch(`${BASE}/v1/auth/logout`, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}` },
    signal,
  }).catch(() => undefined)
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
}

interface MessagesRaw {
  messages: { [k: string]: unknown }[]
  watermark: number | string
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
  }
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
  return request<PushKeyResponse>("/v1/push/key")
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
 */
export async function setMessagePin(
  chatId: string,
  messageId: string,
  pinned: boolean,
): Promise<MessageShape | undefined> {
  const res = await request<{ message?: { [k: string]: unknown } | null }>(
    `/v1/chats/${encodeURIComponent(chatId)}/messages/${encodeURIComponent(messageId)}/pin`,
    { method: "POST", body: { pinned }, auth: true },
  )
  return res.message ? fromJson(MessageSchema, res.message as never) : undefined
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

const blobUrlCache = new Map<string, string>()

/**
 * Resolves an authenticated blob: URL for a file id (object URLs bypass the
 * Authorization header that <img> cannot send). Results are cached per id.
 */
export async function fileBlobUrl(id: string, retried = false): Promise<string> {
  const hit = blobUrlCache.get(id)
  if (hit) return hit
  const headers: Record<string, string> = {}
  if (accessToken) headers["Authorization"] = `Bearer ${accessToken}`
  const res = await fetch(`${BASE}/v1/files/${encodeURIComponent(id)}`, { headers })
  if (res.status === 401 && !retried && accessToken) {
    if (await tryRefresh()) return fileBlobUrl(id, true)
  }
  if (!res.ok) throw new ApiError(res.status, "download failed")
  const blob = await res.blob()
  const url = URL.createObjectURL(blob)
  blobUrlCache.set(id, url)
  return url
}