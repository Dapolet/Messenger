import { useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
import { userGet } from "../api"
import { presenceStore, useStore } from "../stores"
import * as realtime from "../realtime"
import { displayName, fmtLastSeen } from "./helpers"
import { Avatar } from "./Avatar"
import { Button, Dialog } from "./primitives"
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
    <Dialog onClose={onClose} label={t("profile.title")} size="sm">
      <Dialog.Header title={t("profile.title")} onClose={onClose} />
      <Dialog.Body className="flex flex-col gap-5 p-0">
        <div className="flex flex-col items-center gap-3 px-6 pt-6 text-center">
          <Avatar name={displayName(profile)} online={presence?.online} size="lg" />
          <div>
            <div className="text-title-sm font-semibold text-text">{displayName(profile)}</div>
            <div className="text-body text-muted">@{profile.username}</div>
          </div>
          <div className="text-meta text-muted">{status}</div>
        </div>
        <div className="border-t border-border px-6 py-4">
          <div className="mb-1 text-meta font-semibold tracking-wide text-muted uppercase">
            {t("profile.bio")}
          </div>
          <p className="text-body break-words whitespace-pre-wrap text-text">
            {profile.bio ? profile.bio : t("profile.noBio")}
          </p>
        </div>
      </Dialog.Body>
      <Dialog.Footer>
        <Button variant="ghost" onClick={onClose}>
          {t("common.close")}
        </Button>
        <Button variant="primary" onClick={() => onMessage(peer.id)}>
          <I.SendIcon className="h-4 w-4" /> {t("common.message")}
        </Button>
      </Dialog.Footer>
    </Dialog>
  )
}