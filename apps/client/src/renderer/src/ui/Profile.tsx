import { useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
import { userGet } from "../api"
import { presenceStore, useStore } from "../stores"
import * as realtime from "../realtime"
import { displayName, fmtLastSeen } from "./helpers"
import { Avatar } from "./Avatar"
import * as I from "./icons"

export function ProfileModal({
  peer,
  onClose,
  onMessage,
}: {
  peer: User
  onClose: () => void
  onMessage: (userId: string) => void
}) {
  const { t } = useTranslation()
  const { map: presenceMap } = useStore(presenceStore)
  const [profile, setProfile] = useState<User>(peer)

  useEffect(() => {
    let alive = true
    realtime.subscribePresence([peer.id])
    userGet(peer.id)
      .then((u) => alive && setProfile(u))
      .catch(() => undefined)
    return () => {
      alive = false
    }
  }, [peer.id])

  const presence = presenceMap[peer.id]
  const online = presence?.online === true || profile.presence?.online === true
  const status = online ? t("common.online") : fmtLastSeen(presence?.lastSeenAt ?? 0n)

  return (
    <div
      className="absolute inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div className="w-full max-w-sm overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl" role="dialog" aria-label={t("profile.title")}>
        <div className="flex items-start justify-between border-b border-border px-5 py-4">
          <h2 className="text-lg font-semibold text-text">{t("profile.title")}</h2>
          <button
            onClick={onClose}
            className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
            aria-label={t("common.close")}
          >
            <I.CloseIcon />
          </button>
        </div>

        <div className="flex flex-col items-center gap-3 px-6 py-6 text-center">
          <Avatar name={displayName(profile)} online={presence?.online} size="lg" />
          <div>
            <div className="text-lg font-semibold text-text">{displayName(profile)}</div>
            <div className="text-sm text-muted">@{profile.username}</div>
          </div>
          <div className="text-xs text-muted">{status}</div>
        </div>

        <div className="border-t border-border px-6 py-4">
          <div className="mb-1 text-xs font-semibold uppercase tracking-wide text-muted">{t("profile.bio")}</div>
          <p className="whitespace-pre-wrap break-words text-sm text-text">
            {profile.bio ? profile.bio : t("profile.noBio")}
          </p>
        </div>

        <div className="flex justify-end gap-2 border-t border-border px-6 py-4">
          <button
            onClick={onClose}
            className="rounded-lg px-4 py-2 text-sm text-muted transition hover:bg-elevated hover:text-text"
          >
            {t("common.close")}
          </button>
          <button
            onClick={() => onMessage(peer.id)}
            className="flex items-center gap-2 rounded-lg bg-accent px-4 py-2 text-sm font-semibold text-accent-ink transition hover:brightness-110"
          >
            <I.SendIcon className="h-4 w-4" /> {t("common.message")}
          </button>
        </div>
      </div>
    </div>
  )
}