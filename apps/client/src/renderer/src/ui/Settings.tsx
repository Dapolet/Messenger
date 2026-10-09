import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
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
import {
  MAX_WALLPAPER_BYTES,
  wallpaper,
  wallpaperStore,
  type WallpaperKind,
} from "../stores"
import * as desktop from "../desktop"
import * as push from "../push"
import { useAvatarUrl } from "../hooks"
import i18n, { LOCALES, changeLocale } from "../i18n"
import { displayName } from "./helpers"
import { Avatar } from "./Avatar"
import { FoldersManager } from "./FoldersManager"
import { BotsManager } from "./BotsManager"
import { Button, IconButton, Segmented, Switch, TextArea, TextField } from "./primitives"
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

/**
 * The server lists every session row a user has ever created and never prunes
 * them: revoking soft-flips `status`, and only logging out of your own device
 * hard-deletes the row. Those dead rows are all identical to look at, so
 * rendering them stacks up a wall of "Signed out" entries that the user can do
 * nothing with. The device list is for devices you can still act on, so anything
 * revoked or past its expiry is dropped here.
 */
function isLiveSession(s: SessionInfo): boolean {
  if (s.is_revoked) return false
  return !s.expires_at || new Date(s.expires_at).getTime() > Date.now()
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

/**
 * The wallpaper gallery. `swatch` is a Tailwind background utility used for the
 * solid/pattern previews; snow and sakura are gradients that hint at the
 * particle overlay. `custom` shows the uploaded image once one is set.
 */
const WALLPAPER_KINDS: {
  kind: WallpaperKind
  labelKey: string
  swatch: string
}[] = [
  {
    kind: "pattern",
    labelKey: "settings.wallpaperDefault",
    swatch: "bg-[url('/pattern.svg')] bg-cover bg-center",
  },
  { kind: "black", labelKey: "settings.wallpaperBlack", swatch: "bg-black" },
  {
    kind: "snow",
    labelKey: "settings.wallpaperSnow",
    swatch: "bg-gradient-to-b from-[#1b2430] to-[#2a3340]",
  },
  {
    kind: "sakura",
    labelKey: "settings.wallpaperSakura",
    swatch: "bg-gradient-to-b from-[#2a1b26] to-[#40283a]",
  },
  { kind: "custom", labelKey: "settings.wallpaperCustom", swatch: "bg-elevated" },
]

/** Preview background for the custom swatch (blank until an image is picked). */
function wallpaperBg(state: { custom?: string }): string | undefined {
  return state.custom ? `url("${state.custom}") center / cover no-repeat` : undefined
}

type SettingCategory = "profile" | "appearance" | "privacy" | "folders" | "devices" | "notifications" | "bots"

/** The settings rail. Notifications is appended separately, since it only exists where push is supported. */
const CATEGORIES: { id: SettingCategory; labelKey: string; Icon: (p: { className?: string }) => React.ReactElement }[] = [
  { id: "profile", labelKey: "settings.profile", Icon: I.PersonIcon },
  { id: "appearance", labelKey: "settings.appearance", Icon: I.MonitorIcon },
  { id: "privacy", labelKey: "settings.privacy", Icon: I.LockIcon },
  { id: "folders", labelKey: "folders.section", Icon: I.FileIcon },
  { id: "bots", labelKey: "bots.section", Icon: I.RobotIcon },
  { id: "devices", labelKey: "settings.devices", Icon: I.LaptopIcon },
]

export function SettingsView({
  user,
  onBack,
  onLogout,
}: {
  user: User
  /** Supplied only on narrow; undefined on desktop, where the list stays
   * visible and the arrow would have nowhere to go. */
  onBack?: () => void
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

  const wallpaperState = useStore(wallpaperStore)
  const wallpaperInput = useRef<HTMLInputElement>(null)
  const [wallpaperError, setWallpaperError] = useState<string>()

  const [launchAtLogin, setLaunchAtLogin] = useState(false)
  const [foldersOpen, setFoldersOpen] = useState(false)
  const [botsOpen, setBotsOpen] = useState(false)
  const [cat, setCat] = useState<SettingCategory>("profile")
  // Notifications joins the categories only where push is supported; it is a
  // plain array so both the phone chip row and the desktop rail render it once.
  const cats: { id: SettingCategory; labelKey: string; Icon: (p: { className?: string }) => React.ReactElement }[] = [
    ...CATEGORIES,
    ...(push.pushSupported()
      ? [{ id: "notifications" as const, labelKey: "settings.notifications", Icon: I.BellIcon }]
      : []),
  ]

  const [pushOn, setPushOn] = useState(false)
  const [pushAvailable, setPushAvailable] = useState(false)
  const [pushBusy, setPushBusy] = useState(false)
  const [pushError, setPushError] = useState<string>()

  useEffect(() => {
    if (!desktop.isDesktop()) return
    let alive = true
    desktop.getLoginItem().then((v) => alive && setLaunchAtLogin(v)).catch(() => {
      if (alive) setSessError(t("settings.errors.loginItem"))
    })
    return () => {
      alive = false
    }
  }, [])

  function toggleLaunchAtLogin(): void {
    setSessError(undefined)
    void desktop.setLoginItem(!launchAtLogin).then(setLaunchAtLogin).catch(() => {
      setSessError(t("settings.errors.loginItem"))
    })
  }

  /**
   * Reads a picked image into a data URL and stores it as the custom wallpaper.
   * The image is never uploaded: it lives in localStorage, so the size cap also
   * guards the storage quota.
   */
  function onWallpaperPicked(e: React.ChangeEvent<HTMLInputElement>): void {
    const file = e.target.files?.[0]
    e.target.value = ""
    if (!file) return
    setWallpaperError(undefined)
    if (file.size > MAX_WALLPAPER_BYTES) {
      setWallpaperError(t("settings.wallpaperTooLarge"))
      return
    }
    const reader = new FileReader()
    reader.onerror = () => setWallpaperError(t("settings.wallpaperTooLarge"))
    reader.onload = () => {
      const dataUrl = typeof reader.result === "string" ? reader.result : ""
      if (!dataUrl.startsWith("data:image/")) {
        setWallpaperError(t("settings.wallpaperTooLarge"))
        return
      }
      wallpaper.setCustom(dataUrl)
    }
    reader.readAsDataURL(file)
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
      const res = pushOn ? await push.disablePush() : await push.enablePush()
      if (res.ok) setPushOn(!pushOn)
      if (!res.ok) setPushError(t(`settings.pushErrors.${res.reason}`))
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
    const s = (await listSessions()).filter(isLiveSession)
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
        bio: bio.trim(),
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
      // The row is gone from the list rather than flipped to a "Signed out"
      // placeholder, since revoked sessions are no longer rendered at all.
      setSessions((prev) => prev.filter((x) => x.id !== s.id))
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
    <section className="animate-rise-in flex h-full min-w-0 flex-1 flex-col bg-bg">
      {/* calc for the same reason as the conversation header: on a phone this
          pane is the whole screen, so the header has to clear the notch, and
          `py-3` would compete with a `pt-safe` class for padding-top. */}
      <header className="flex items-center gap-3 border-b border-border px-4 pb-3 pt-[calc(0.75rem+env(safe-area-inset-top,0px))]">
        {onBack && (
          <IconButton onClick={onBack} label={t("common.backToChats")} className="-ml-1">
            <I.BackIcon />
          </IconButton>
        )}
        <div>
          <h2 className="text-title-sm font-semibold text-text">{t("settings.title")}</h2>
          <p className="text-body text-muted">{t("settings.signedInAs", { name: displayName(user) })}</p>
        </div>
      </header>

      {/* Phones: categories as a horizontal chip scroll so the pane below keeps
          the whole width. Desktop: the vertical rail, kept at sm+. */}
      <nav aria-label={t("settings.navLabel")} className="flex shrink-0 gap-1 overflow-x-auto border-b border-border px-3 py-2 sm:hidden">
        {cats.map((c) => (
          <button
            key={c.id}
            type="button"
            onClick={() => setCat(c.id)}
            aria-current={cat === c.id ? "page" : undefined}
            className={`flex shrink-0 items-center gap-1.5 rounded-full px-3 py-1.5 text-body font-medium transition ${
              cat === c.id
                ? "bg-accent text-accent-ink"
                : "bg-elevated text-muted hover:text-text active:text-text"
            }`}
          >
            <c.Icon className="h-4 w-4" />
            {t(c.labelKey)}
          </button>
        ))}
      </nav>

      <div className="flex min-h-0 flex-1">
        <nav
          aria-label={t("settings.navLabel")}
          className="hidden w-52 shrink-0 flex-col border-r border-border bg-panel sm:flex"
        >
          <div className="min-h-0 flex-1 overflow-y-auto p-2">
            {cats.map((c) => (
              <button
                key={c.id}
                type="button"
                onClick={() => setCat(c.id)}
                aria-current={cat === c.id ? "page" : undefined}
                className={`flex w-full items-center gap-2.5 rounded-lg px-3 py-2 text-body font-medium transition ${
                  cat === c.id
                    ? "bg-accent text-accent-ink"
                    : "text-muted hover:bg-elevated/60 hover:text-text active:text-text"
                }`}
              >
                <c.Icon className="h-4.5 w-4.5" />
                {t(c.labelKey)}
              </button>
            ))}
          </div>
        </nav>

        <div className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
          {cat === "profile" ? (
            <form onSubmit={save} className="mx-auto grid max-w-md gap-5">
              <section className="grid gap-4">
                <div className="flex items-center gap-3">
                  <Avatar name={displayName(user)} src={avatarUrl} online={false} size="lg" />
                  <div className="grid gap-1.5">
                    <div className="flex items-center gap-2">
                      <Button
                        type="button"
                        size="sm"
                        onClick={() => avatarInput.current?.click()}
                        disabled={avatarBusy}
                      >
                        {avatarBusy
                          ? t("settings.uploading")
                          : user.avatarFileId
                            ? t("settings.changePhoto")
                            : t("settings.uploadPhoto")}
                      </Button>
                      {user.avatarFileId && (
                        <Button
                          type="button"
                          size="sm"
                          variant="danger"
                          onClick={() => void removeAvatar()}
                          disabled={avatarBusy}
                        >
                          {t("settings.remove")}
                        </Button>
                      )}
                    </div>
                    {avatarError && <p className="text-body text-danger">{avatarError}</p>}
                    <input
                      ref={avatarInput}
                      type="file"
                      accept="image/*"
                      className="hidden"
                      onChange={(e) => void pickAvatar(e)}
                    />
                  </div>
                </div>
                <TextField label={t("settings.displayName")} value={displayNameVal} onChange={setDisplayName} />
                <TextField label={t("settings.username")} value={username} onChange={(v) => setUsername(v.replace(/\s/g, ""))} />
                <TextArea label={t("settings.bio")} rows={3} maxLength={160} value={bio} onChange={setBio} />
                {saved && <p className="text-body text-teal">{t("settings.saved")}</p>}
                {error && (
                  <p className="rounded-lg border border-danger/40 bg-danger-soft px-3 py-2 text-body text-danger">
                    {error}
                  </p>
                )}
              </section>
              <div className="flex justify-end border-t border-border pt-4">
                <Button type="submit" variant="primary" disabled={saving} className="ml-auto">
                  {saving ? t("settings.saving") : t("settings.saveProfile")}
                </Button>
              </div>
            </form>
          ) : cat === "appearance" ? (
            <div className="mx-auto grid max-w-md gap-5">
              <section className="grid gap-4">
                <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("settings.appearance")}</h3>
                <Segmented
                  label={t("settings.appearance")}
                  value={appearanceState.theme}
                  onChange={(x) => appearance.setTheme(x)}
                  options={[
                    {
                      value: "system",
                      label: t("settings.system"),
                      icon: <I.MonitorIcon className="h-4 w-4" />,
                    },
                    {
                      value: "light",
                      label: t("settings.light"),
                      icon: <I.SunIcon className="h-4 w-4" />,
                    },
                    {
                      value: "dark",
                      label: t("settings.dark"),
                      icon: <I.MoonIcon className="h-4 w-4" />,
                    },
                  ]}
                />
              </section>

              <section className="grid gap-3 border-t border-border pt-4">
                <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("settings.wallpaper")}</h3>
                <div className="flex flex-wrap items-center gap-2">
                  {WALLPAPER_KINDS.map((k) => (
                    <button
                      key={k.kind}
                      type="button"
                      aria-pressed={wallpaperState.kind === k.kind}
                      onClick={() => wallpaper.setKind(k.kind)}
                      className={`flex items-center gap-2 rounded-lg px-3 py-1.5 text-body font-medium transition ${
                        wallpaperState.kind === k.kind
                          ? "bg-accent text-accent-ink"
                          : "bg-elevated text-muted hover:text-text active:text-text"
                      }`}
                    >
                      <span
                        aria-hidden="true"
                        className={`h-4 w-4 rounded border border-border ${k.swatch}`}
                        style={k.kind === "custom" ? { backgroundImage: wallpaperBg(wallpaperState) } : undefined}
                      />
                      {t(k.labelKey)}
                    </button>
                  ))}
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className="bg-elevated"
                    onClick={() => wallpaperInput.current?.click()}
                  >
                    <I.PaperclipIcon className="h-4 w-4" />
                    {t("settings.wallpaperUpload")}
                  </Button>
                  <input
                    ref={wallpaperInput}
                    type="file"
                    accept="image/*"
                    className="hidden"
                    onChange={onWallpaperPicked}
                    aria-label={t("settings.wallpaperUpload")}
                  />
                </div>
                {wallpaperState.kind === "custom" && (
                  <button
                    type="button"
                    onClick={() => wallpaper.clearCustom()}
                    className="justify-self-start text-meta text-muted underline transition hover:text-text active:text-text"
                  >
                    {t("settings.wallpaperDefault")}
                  </button>
                )}
                {wallpaperError && <p className="text-body text-danger">{wallpaperError}</p>}
              </section>

              <section className="grid gap-3 border-t border-border pt-4">
                <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("settings.language")}</h3>
                <Segmented
                  label={t("settings.language")}
                  value={curLang}
                  onChange={(code) => changeLocale(code)}
                  options={LOCALES.map((l) => ({ value: l.code, label: l.label }))}
                />
              </section>
            </div>
          ) : cat === "privacy" ? (
            <div className="mx-auto grid max-w-md gap-5">
              <section className="grid gap-3">
                <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("settings.privacy")}</h3>
                <label className="grid gap-1.5 text-body text-muted">
                  {t("settings.lastSeenWho")}
                  <select
                    value={privacy.last_seen}
                    disabled={privSaving}
                    onChange={(e) => void savePrivacy(e.target.value as Privacy["last_seen"])}
                    className="rounded-control border border-border-strong bg-bg px-3 py-2 text-body text-text"
                  >
                    {LAST_SEEN_OPTIONS.map((o) => (
                      <option key={o.value} value={o.value}>
                        {t(o.labelKey)}
                      </option>
                    ))}
                  </select>
                </label>
                {privSaved && <p className="text-body text-teal">{t("settings.privacySaved")}</p>}
                {privError && (
                  <p className="text-body text-danger">{privError}</p>
                )}
              </section>
            </div>
          ) : cat === "folders" ? (
            <div className="mx-auto grid max-w-md gap-5">
              <section className="grid gap-3">
                <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("folders.section")}</h3>
                <p className="text-body text-muted">{t("folders.sectionHint")}</p>
                <div>
                  <Button type="button" variant="secondary" onClick={() => setFoldersOpen(true)}>
                    {t("folders.manage")}
                  </Button>
                </div>
              </section>
            </div>
          ) : cat === "bots" ? (
            <div className="mx-auto grid max-w-md gap-5">
              <section className="grid gap-3">
                <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("bots.section")}</h3>
                <p className="text-body text-muted">{t("bots.hint")}</p>
                <div>
                  <Button type="button" variant="secondary" onClick={() => setBotsOpen(true)}>
                    {t("bots.manage")}
                  </Button>
                </div>
              </section>
            </div>
          ) : cat === "notifications" ? (
            <div className="mx-auto grid max-w-md gap-5">
              <section className="grid gap-3">
                <h3 className="text-body font-semibold uppercase tracking-wide text-muted">
                  {t("settings.notifications")}
                </h3>
                <label className="flex items-center justify-between gap-3">
                  <span className="text-body text-text">{t("settings.pushNotifications")}</span>
                  <Switch
                    checked={pushOn}
                    onChecked={() => void togglePush()}
                    disabled={pushBusy || !pushAvailable}
                    ariaLabel={t("settings.pushNotifications")}
                  />
                </label>
                {!pushAvailable && <p className="text-meta text-muted">{t("settings.pushUnavailable")}</p>}
                {pushError && <p className="text-body text-danger">{pushError}</p>}
              </section>
            </div>
          ) : (
            <div className="mx-auto grid max-w-md gap-5">
              {desktop.isDesktop() && (
                <section className="grid gap-3">
                  <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("settings.desktop")}</h3>
                  <label className="flex items-center justify-between gap-3">
                    <span className="text-body text-text">{t("settings.launchAtLogin")}</span>
                    <Switch
                      checked={launchAtLogin}
                      onChecked={toggleLaunchAtLogin}
                      ariaLabel={t("settings.launchAtLogin")}
                    />
                  </label>
                </section>
              )}

              <section className="grid gap-3 border-t border-border pt-4">
                <div className="flex items-baseline justify-between">
                  <h3 className="text-body font-semibold uppercase tracking-wide text-muted">{t("settings.devices")}</h3>
                  <button
                    type="button"
                    onClick={() =>
                      loadSessions().catch(() =>
                        setSessError(t("settings.errors.loadSessions")),
                      )
                    }
                    className="text-meta font-medium text-accent transition hover:brightness-110 active:brightness-95"
                  >
                    {t("settings.refresh")}
                  </button>
                </div>
                {sessions.length === 0 && !sessError && (
                  <p className="text-body text-muted">{t("settings.loadingSessions")}</p>
                )}
                {sessError && <p className="text-body text-danger">{sessError}</p>}
                <ul className="grid gap-2">
                  {sessions.map((s) => (
                    <li
                      key={s.id}
                      className="flex items-center gap-3 rounded-lg border border-border bg-bg px-3 py-2"
                    >
                      <div className="min-w-0 flex-1">
                        <p className="truncate text-body text-text">
                          {s.device_name}
                          {s.is_current && (
                            <span className="ml-2 rounded bg-accent/15 px-1.5 py-0.5 text-meta font-medium text-accent">
                              {t("settings.thisDevice")}
                            </span>
                          )}
                        </p>
                        <p className="truncate text-meta text-muted">
                          {`${s.platform} · ${t("settings.lastActive", { time: fmtAgo(s.last_seen_at) })}`}
                        </p>
                      </div>
                      <Button
                        type="button"
                        size="sm"
                        variant="danger"
                        disabled={revoking === s.id}
                        onClick={() => void revoke(s)}
                        className="shrink-0"
                      >
                        {t("common.signOut")}
                      </Button>
                    </li>
                  ))}
                </ul>
              </section>
            </div>
          )}
        </div>
      </div>

      <footer className="flex shrink-0 items-center gap-3 border-t border-border bg-panel px-4 py-2.5 sm:px-6">
        <span className="flex items-center gap-2 text-meta text-muted">
          <span
            className={`inline-block h-2 w-2 rounded-full ${
              conn.phase === "online"
                ? "bg-success"
                : conn.phase === "connecting"
                  ? "bg-warning animate-pulse"
                  : "bg-danger"
            }`}
          />
          <span className="hidden min-[400px]:inline">{t("settings.connection", { phase: conn.phase })}</span>
        </span>
        <Button variant="danger" onClick={logout} className="ml-auto">
          <I.LogoutIcon className="h-4 w-4" /> {t("common.signOut")}
        </Button>
      </footer>
      {foldersOpen && <FoldersManager onClose={() => setFoldersOpen(false)} />}
      {botsOpen && <BotsManager onClose={() => setBotsOpen(false)} />}
    </section>
  )
}