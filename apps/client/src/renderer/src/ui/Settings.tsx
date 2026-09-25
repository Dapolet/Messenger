import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@morse/shared"
import {
  ApiError,
  listSessions,
  meFull,
  patchMe,
  revokeSession,
  uploadFile,
  type Privacy,
  type SessionInfo,
} from "../api"
import { connStore, session, useStore } from "../stores"
import { appearance, appearanceStore, type Theme } from "../stores"
import * as desktop from "../desktop"
import * as push from "../push"
import { useAvatarUrl } from "../hooks"
import i18n, { LOCALES, changeLocale } from "../i18n"
import { displayName } from "./helpers"
import { Avatar } from "./Avatar"
import { FoldersManager } from "./FoldersManager"
import * as I from "./icons"

function fmtAgo(iso: string): string {
  const then = new Date(iso).getTime()
  if (Number.isNaN(then)) return i18n.t("helper.unknown")
  const diff = Math.max(0, Date.now() - then)
  const min = Math.floor(diff / 60_000)
  if (min < 1) return i18n.t("settings.ago.justNow")
  if (min < 60) return i18n.t("settings.ago.minutes", { n: min })
  const hrs = Math.floor(min / 60)
  if (hrs < 24) return i18n.t("settings.ago.hours", { n: hrs })
  return new Date(iso).toLocaleDateString()
}

const LAST_SEEN_OPTIONS: {
  value: Privacy["last_seen"]
  labelKey:
    | "settings.lastSeenEveryone"
    | "settings.lastSeenContacts"
    | "settings.lastSeenNobody"
}[] = [
  { value: "everyone", labelKey: "settings.lastSeenEveryone" },
  { value: "contacts", labelKey: "settings.lastSeenContacts" },
  { value: "nobody", labelKey: "settings.lastSeenNobody" },
]

export function SettingsView({
  user,
  onBack,
  onLogout,
}: {
  user: User
  onBack: () => void
  onLogout: () => void
}) {
  const { t, i18n } = useTranslation()
  const curLang = i18n.resolvedLanguage ?? "en"
  const conn = useStore(connStore)
  const [displayNameVal, setDisplayName] = useState(user.displayName ?? "")
  const [username, setUsername] = useState(user.username ?? "")
  const [bio, setBio] = useState(user.bio ?? "")
  const [saving, setSaving] = useState(false)
  const [saved, setSaved] = useState(false)
  const [error, setError] = useState<string>()

  const [privacy, setPrivacy] = useState<Privacy>({ last_seen: "everyone" })
  const [privSaving, setPrivSaving] = useState(false)
  const [privError, setPrivError] = useState<string>()
  const [privSaved, setPrivSaved] = useState(false)

  const [sessions, setSessions] = useState<SessionInfo[]>([])
  const [sessError, setSessError] = useState<string>()
  const [revoking, setRevoking] = useState<string>()

  const avatarUrl = useAvatarUrl(user.avatarFileId)
  const avatarInput = useRef<HTMLInputElement>(null)
  const [avatarBusy, setAvatarBusy] = useState(false)
  const [avatarError, setAvatarError] = useState<string>()
  const appearanceState = useStore(appearanceStore)

  const [launchAtLogin, setLaunchAtLogin] = useState(false)
  const [foldersOpen, setFoldersOpen] = useState(false)

  const [pushOn, setPushOn] = useState(false)
  const [pushAvailable, setPushAvailable] = useState(false)
  const [pushBusy, setPushBusy] = useState(false)
  const [pushError, setPushError] = useState<string>()

  useEffect(() => {
    if (!desktop.isDesktop()) return
    let alive = true
    desktop.getLoginItem().then((v) => alive && setLaunchAtLogin(v))
    return () => {
      alive = false
    }
  }, [])

  function toggleLaunchAtLogin(): void {
    void desktop.setLoginItem(!launchAtLogin).then((ok) => {
      if (ok) setLaunchAtLogin(!launchAtLogin)
    })
  }

  useEffect(() => {
    if (!push.pushSupported()) return
    let alive = true
    void push.pushEnabledByServer().then((enabled) => alive && setPushAvailable(enabled))
    void push.isPushActive().then((on) => alive && setPushOn(on))
    return () => {
      alive = false
    }
  }, [])

  async function togglePush(): Promise<void> {
    setPushBusy(true)
    setPushError(undefined)
    try {
      const next = pushOn ? await push.disablePush() : await push.enablePush()
      setPushOn(next)
      if (!next) setPushError(t("settings.pushError"))
    } catch {
      setPushError(t("settings.pushError"))
    } finally {
      setPushBusy(false)
    }
  }

  useEffect(() => {
    let alive = true
    meFull()
      .then((r) => {
        if (!alive) return
        setPrivacy(r.privacy)
        session.patch(r.user)
      })
      .catch(() => undefined)
    loadSessions()
      .then((s) => alive && setSessions(s))
      .catch(() => alive && setSessError(t("settings.errors.loadSessions")))
    return () => {
      alive = false
    }
  }, [])

  async function loadSessions(): Promise<SessionInfo[]> {
    const s = await listSessions()
    setSessions(s)
    return s
  }

  async function save(e: React.FormEvent): Promise<void> {
    e.preventDefault()
    if (saving) return
    setSaving(true)
    setError(undefined)
    setSaved(false)
    try {
      const r = await patchMe({
        display_name: displayNameVal.trim() || undefined,
        username: username.trim() || undefined,
        bio: bio.trim() || undefined,
      })
      session.patch(r.user)
      setPrivacy(r.privacy)
      setSaved(true)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t("settings.errors.save"))
    } finally {
      setSaving(false)
    }
  }

  async function savePrivacy(v: Privacy["last_seen"]): Promise<void> {
    if (privSaving) return
    setPrivSaving(true)
    setPrivError(undefined)
    setPrivSaved(false)
    try {
      const r = await patchMe({ privacy: { last_seen: v } })
      setPrivacy(r.privacy)
      setPrivSaved(true)
    } catch {
      setPrivError(t("settings.errors.privacy"))
    } finally {
      setPrivSaving(false)
    }
  }

  async function revoke(s: SessionInfo): Promise<void> {
    if (revoking) return
    // The current device is removed by logout, which deletes the session while
    // the access token is still valid. Revoking it first would leave a revoked
    // row behind (the delete would 401) and duplicate the device on re-login.
    if (s.is_current) {
      onLogout()
      return
    }
    setRevoking(s.id)
    setSessError(undefined)
    try {
      await revokeSession(s.id)
      setSessions((prev) =>
        prev.map((x) => (x.id === s.id ? { ...x, is_revoked: true } : x)),
      )
    } catch {
      setSessError(t("settings.errors.revoke"))
    } finally {
      setRevoking(undefined)
    }
  }

  function logout(): void {
    onLogout()
  }

  async function pickAvatar(e: React.ChangeEvent<HTMLInputElement>): Promise<void> {
    const file = e.target.files?.[0]
    if (!file) return
    setAvatarBusy(true)
    setAvatarError(undefined)
    try {
      const uploaded = await uploadFile(file, "photo")
      const r = await patchMe({ avatar_file_id: uploaded.id })
      session.patch(r.user)
    } catch (err) {
      setAvatarError(err instanceof ApiError ? err.message : t("settings.errors.avatar"))
    } finally {
      setAvatarBusy(false)
      e.target.value = ""
    }
  }

  async function removeAvatar(): Promise<void> {
    if (avatarBusy) return
    setAvatarBusy(true)
    setAvatarError(undefined)
    try {
      const r = await patchMe({ avatar_file_id: "" })
      session.patch(r.user)
    } catch {
      setAvatarError(t("settings.errors.removeAvatar"))
    } finally {
      setAvatarBusy(false)
    }
  }

  return (
    <section className="flex h-full min-w-0 flex-1 flex-col bg-bg">
      <header className="flex items-center gap-3 border-b border-border px-4 py-3">
        <button
          onClick={onBack}
          className="-ml-1 rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
          aria-label={t("common.backToChats")}
        >
          <I.BackIcon />
        </button>
        <div>
          <h2 className="text-lg font-semibold text-text">{t("settings.title")}</h2>
          <p className="text-sm text-muted">{t("settings.signedInAs", { name: displayName(user) })}</p>
        </div>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto p-6">
        <form onSubmit={save} className="mx-auto grid max-w-md gap-5">
          <section className="grid gap-4">
            <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">{t("settings.profile")}</h3>
            <div className="flex items-center gap-3">
              <Avatar name={displayName(user)} src={avatarUrl} online={false} size="lg" />
              <div className="grid gap-1.5">
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    onClick={() => avatarInput.current?.click()}
                    disabled={avatarBusy}
                    className="rounded-lg bg-elevated px-3 py-1.5 text-sm font-medium text-text transition hover:brightness-110 disabled:opacity-50"
                  >
                    {avatarBusy
                      ? t("settings.uploading")
                      : user.avatarFileId
                        ? t("settings.changePhoto")
                        : t("settings.uploadPhoto")}
                  </button>
                  {user.avatarFileId && (
                    <button
                      type="button"
                      onClick={() => void removeAvatar()}
                      disabled={avatarBusy}
                      className="rounded-lg px-3 py-1.5 text-sm font-medium text-danger transition hover:bg-danger/10 disabled:opacity-50"
                    >
                      {t("settings.remove")}
                    </button>
                  )}
                </div>
                {avatarError && <p className="text-sm text-danger">{avatarError}</p>}
                <input
                  ref={avatarInput}
                  type="file"
                  accept="image/*"
                  className="hidden"
                  onChange={(e) => void pickAvatar(e)}
                />
              </div>
            </div>
            <label className="grid gap-1.5 text-sm text-muted">
              {t("settings.displayName")}
              <input
                value={displayNameVal}
                onChange={(e) => setDisplayName(e.target.value)}
                className="rounded-lg border border-border bg-bg px-3 py-2 text-text outline-none focus:border-accent"
              />
            </label>
            <label className="grid gap-1.5 text-sm text-muted">
              {t("settings.username")}
              <input
                value={username}
                onChange={(e) => setUsername(e.target.value.replace(/\s/g, ""))}
                className="rounded-lg border border-border bg-bg px-3 py-2 text-text outline-none focus:border-accent"
              />
            </label>
            <label className="grid gap-1.5 text-sm text-muted">
              {t("settings.bio")}
              <textarea
                rows={3}
                value={bio}
                onChange={(e) => setBio(e.target.value.slice(0, 160))}
                className="resize-none rounded-lg border border-border bg-bg px-3 py-2 text-text outline-none focus:border-accent"
              />
            </label>
            {saved && <p className="text-sm text-teal">{t("settings.saved")}</p>}
            {error && (
              <p className="rounded-lg border border-danger/40 bg-danger/10 px-3 py-2 text-sm text-danger">
                {error}
              </p>
            )}
          </section>

          <section className="grid gap-3 border-t border-border pt-4">
            <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">{t("settings.privacy")}</h3>
            <label className="grid gap-1.5 text-sm text-muted">
              {t("settings.lastSeenWho")}
              <select
                value={privacy.last_seen}
                disabled={privSaving}
                onChange={(e) => void savePrivacy(e.target.value as Privacy["last_seen"])}
                className="rounded-lg border border-border bg-bg px-3 py-2 text-text outline-none focus:border-accent"
              >
                {LAST_SEEN_OPTIONS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {t(o.labelKey)}
                  </option>
                ))}
              </select>
            </label>
            {privSaved && <p className="text-sm text-teal">{t("settings.privacySaved")}</p>}
            {privError && (
              <p className="text-sm text-danger">{privError}</p>
            )}
          </section>

          <section className="grid gap-4 border-t border-border pt-4">
            <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">{t("settings.appearance")}</h3>
            <div className="flex items-center gap-1 rounded-xl border border-border bg-bg p-1">
              {(["system", "light", "dark"] as Theme[]).map((x) => (
                <button
                  key={x}
                  type="button"
                  onClick={() => appearance.setTheme(x)}
                  className={`flex flex-1 items-center justify-center gap-2 rounded-lg px-3 py-1.5 text-sm font-medium transition ${
                    appearanceState.theme === x ? "bg-accent text-accent-ink" : "text-muted hover:text-text"
                  }`}
                >
                  {x === "system" ? (
                    <I.MonitorIcon className="h-4 w-4" />
                  ) : x === "dark" ? (
                    <I.MoonIcon className="h-4 w-4" />
                  ) : (
                    <I.SunIcon className="h-4 w-4" />
                  )}
                  {x === "system" ? t("settings.system") : x === "dark" ? t("settings.dark") : t("settings.light")}
                </button>
              ))}
            </div>
          </section>

          <section className="grid gap-3 border-t border-border pt-4">
            <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">{t("settings.language")}</h3>
            <div className="flex flex-wrap items-center gap-2">
              {LOCALES.map((l) => (
                <button
                  key={l.code}
                  type="button"
                  aria-pressed={curLang === l.code}
                  onClick={() => changeLocale(l.code)}
                  className={`rounded-lg px-3 py-1.5 text-sm font-medium transition ${
                    curLang === l.code
                      ? "bg-accent text-accent-ink"
                      : "bg-elevated text-muted hover:text-text"
                  }`}
                >
                  {l.label}
                </button>
              ))}
            </div>
          </section>

          <section className="grid gap-3 border-t border-border pt-4">
            <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">{t("folders.section")}</h3>
            <p className="text-sm text-muted">{t("folders.sectionHint")}</p>
            <div>
              <button
                type="button"
                onClick={() => setFoldersOpen(true)}
                className="rounded-lg border border-border px-3 py-2 text-sm font-medium text-text transition hover:bg-elevated"
              >
                {t("folders.manage")}
              </button>
            </div>
          </section>

          {push.pushSupported() && (
            <section className="grid gap-3 border-t border-border pt-4">
              <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">
                {t("settings.notifications")}
              </h3>
              <label className="flex items-center justify-between gap-3">
                <span className="text-sm text-text">{t("settings.pushNotifications")}</span>
                <button
                  type="button"
                  role="switch"
                  aria-checked={pushOn}
                  disabled={pushBusy || !pushAvailable}
                  onClick={() => void togglePush()}
                  className={`relative h-6 w-11 rounded-full transition disabled:opacity-50 ${
                    pushOn ? "bg-accent" : "bg-elevated"
                  }`}
                >
                  <span
                    className={`absolute top-0.5 h-5 w-5 rounded-full bg-text shadow transition ${
                      pushOn ? "left-[22px]" : "left-0.5"
                    }`}
                  />
                </button>
              </label>
              {!pushAvailable && <p className="text-xs text-muted">{t("settings.pushUnavailable")}</p>}
              {pushError && <p className="text-sm text-danger">{pushError}</p>}
            </section>
          )}

          {desktop.isDesktop() && (
            <section className="grid gap-3 border-t border-border pt-4">
              <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">{t("settings.desktop")}</h3>
              <label className="flex items-center justify-between gap-3">
                <span className="text-sm text-text">{t("settings.launchAtLogin")}</span>
                <button
                  type="button"
                  role="switch"
                  aria-checked={launchAtLogin}
                  onClick={toggleLaunchAtLogin}
                  className={`relative h-6 w-11 rounded-full transition ${
                    launchAtLogin ? "bg-accent" : "bg-elevated"
                  }`}
                >
                  <span
                    className={`absolute top-0.5 h-5 w-5 rounded-full bg-text shadow transition ${
                      launchAtLogin ? "left-[22px]" : "left-0.5"
                    }`}
                  />
                </button>
              </label>
            </section>
          )}

          <section className="grid gap-3 border-t border-border pt-4">
            <div className="flex items-baseline justify-between">
              <h3 className="text-sm font-semibold uppercase tracking-wide text-muted">{t("settings.devices")}</h3>
              <button
                type="button"
                onClick={() =>
                  loadSessions().catch(() =>
                    setSessError(t("settings.errors.loadSessions")),
                  )
                }
                className="text-xs font-medium text-accent transition hover:brightness-110"
              >
                {t("settings.refresh")}
              </button>
            </div>
            {sessions.length === 0 && !sessError && (
              <p className="text-sm text-muted">{t("settings.loadingSessions")}</p>
            )}
            {sessError && <p className="text-sm text-danger">{sessError}</p>}
            <ul className="grid gap-2">
              {sessions.map((s) => (
                <li
                  key={s.id}
                  className="flex items-center gap-3 rounded-lg border border-border bg-bg px-3 py-2"
                >
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm text-text">
                      {s.device_name}
                      {s.is_current && (
                        <span className="ml-2 rounded bg-accent/15 px-1.5 py-0.5 text-xs font-medium text-accent">
                          {t("settings.thisDevice")}
                        </span>
                      )}
                    </p>
                    <p className="truncate text-xs text-muted">
                      {s.is_revoked
                        ? t("settings.signedOut")
                        : `${s.platform} · ${t("settings.lastActive", { time: fmtAgo(s.last_seen_at) })}`}
                    </p>
                  </div>
                  {!s.is_revoked && (
                    <button
                      type="button"
                      disabled={revoking === s.id}
                      onClick={() => void revoke(s)}
                      className="shrink-0 rounded-lg px-2 py-1 text-xs font-medium text-danger transition hover:bg-danger/10 disabled:opacity-50"
                    >
                      {t("common.signOut")}
                    </button>
                  )}
                </li>
              ))}
            </ul>
          </section>

          <div className="flex items-center gap-2 text-sm text-muted">
            <span
              className={`inline-block h-2 w-2 rounded-full ${
                conn.phase === "online"
                  ? "bg-success"
                  : conn.phase === "connecting"
                    ? "bg-warning animate-pulse"
                    : "bg-danger"
              }`}
            />
            {t("settings.connection", { phase: conn.phase })}
          </div>

          <div className="flex items-center gap-3 border-t border-border pt-4">
            <button
              type="button"
              onClick={logout}
              className="flex items-center gap-2 rounded-lg px-3 py-2 text-sm text-danger transition hover:bg-danger/10"
            >
              <I.LogoutIcon className="h-4 w-4" /> {t("common.signOut")}
            </button>
            <button
              type="submit"
              disabled={saving}
              className="ml-auto rounded-lg bg-accent px-4 py-2 font-semibold text-accent-ink transition hover:brightness-110 disabled:opacity-50"
            >
              {saving ? t("settings.saving") : t("settings.saveProfile")}
            </button>
          </div>
        </form>
      </div>
      {foldersOpen && <FoldersManager onClose={() => setFoldersOpen(false)} />}
    </section>
  )
}