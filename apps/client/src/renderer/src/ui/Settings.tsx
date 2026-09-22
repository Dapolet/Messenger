import { useState } from "react"
import type { User } from "@morse/shared"
import { ApiError, patchMe } from "../api"
import { connStore, session, sessionStore, useStore } from "../stores"
import { displayName } from "./helpers"
import * as I from "./icons"

export function SettingsModal({
  user,
  onClose,
  onLogout,
}: {
  user: User
  onClose: () => void
  onLogout: () => void
}) {
  const conn = useStore(connStore)
  const [displayNameVal, setDisplayName] = useState(user.displayName ?? "")
  const [username, setUsername] = useState(user.username ?? "")
  const [bio, setBio] = useState(user.bio ?? "")
  const [saving, setSaving] = useState(false)
  const [saved, setSaved] = useState(false)
  const [error, setError] = useState<string>()

  async function save(e: React.FormEvent): Promise<void> {
    e.preventDefault()
    if (saving) return
    setSaving(true)
    setError(undefined)
    setSaved(false)
    try {
      const updated = await patchMe({
        display_name: displayNameVal.trim() || undefined,
        username: username.trim() || undefined,
        bio: bio.trim() || undefined,
      })
      session.patch(updated)
      setSaved(true)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "save failed")
    } finally {
      setSaving(false)
    }
  }

  function logout(): void {
    onLogout()
  }

  return (
    <div
      className="absolute inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div className="w-full max-w-md rounded-2xl border border-border bg-panel p-6 shadow-2xl">
        <div className="mb-5 flex items-start justify-between">
          <div>
            <h2 className="text-lg font-semibold text-text">Profile</h2>
            <p className="text-sm text-muted">Signed in as {displayName(user)}</p>
          </div>
          <button
            onClick={onClose}
            className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
            aria-label="Close"
          >
            <I.CloseIcon />
          </button>
        </div>

        <form onSubmit={save} className="grid gap-4">
          <label className="grid gap-1.5 text-sm text-muted">
            Display name
            <input
              value={displayNameVal}
              onChange={(e) => setDisplayName(e.target.value)}
              className="rounded-lg border border-border bg-bg px-3 py-2 text-text outline-none focus:border-accent"
            />
          </label>
          <label className="grid gap-1.5 text-sm text-muted">
            Username
            <input
              value={username}
              onChange={(e) => setUsername(e.target.value.replace(/\s/g, ""))}
              className="rounded-lg border border-border bg-bg px-3 py-2 text-text outline-none focus:border-accent"
            />
          </label>
          <label className="grid gap-1.5 text-sm text-muted">
            Bio
            <textarea
              rows={3}
              value={bio}
              onChange={(e) => setBio(e.target.value.slice(0, 160))}
              className="resize-none rounded-lg border border-border bg-bg px-3 py-2 text-text outline-none focus:border-accent"
            />
          </label>

          <div className="flex items-center gap-2 text-sm text-muted">
            <span
              className={`inline-block h-2 w-2 rounded-full ${
                conn.phase === "online"
                  ? "bg-emerald-500"
                  : conn.phase === "connecting"
                    ? "bg-amber-400 animate-pulse"
                    : "bg-danger"
              }`}
            />
            Connection: {conn.phase}
          </div>

          {saved && <p className="text-sm text-teal">Saved.</p>}
          {error && (
            <p className="rounded-lg border border-danger/40 bg-danger/10 px-3 py-2 text-sm text-danger">
              {error}
            </p>
          )}

          <div className="flex items-center gap-3 border-t border-border pt-4">
            <button
              type="button"
              onClick={logout}
              className="flex items-center gap-2 rounded-lg px-3 py-2 text-sm text-danger transition hover:bg-danger/10"
            >
              <I.LogoutIcon className="h-4 w-4" /> Sign out
            </button>
            <button
              type="submit"
              disabled={saving}
              className="ml-auto rounded-lg bg-accent px-4 py-2 font-semibold text-accent-ink transition hover:brightness-110 disabled:opacity-50"
            >
              {saving ? "Saving…" : "Save"}
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}