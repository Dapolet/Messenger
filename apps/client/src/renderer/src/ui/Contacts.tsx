import { useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
import { listContacts } from "../api"
import { presenceStore, useStore } from "../stores"
import { useAvatarUrl } from "../hooks"
import { displayName } from "./helpers"
import { Avatar } from "./Avatar"
import { IconButton } from "./primitives"
import * as I from "./icons"

function ContactRow({
  contact,
  onMessage,
}: {
  contact: User
  onMessage: (peerId: string) => void
}) {
  const { t } = useTranslation()
  const avatar = useAvatarUrl(contact.avatarFileId)
  const { map: presenceMap } = useStore(presenceStore)
  const online = presenceMap[contact.id]?.online ?? false
  return (
    <button
      onClick={() => onMessage(contact.id)}
      className="flex w-full items-center gap-3 border-b border-border/60 px-4 py-3 text-left transition hover:bg-elevated/60 active:bg-elevated/60"
      aria-label={`${displayName(contact)} — ${online ? t("common.online") : t("common.offline")}`}
    >
      <Avatar name={displayName(contact)} online={online} src={avatar} />
      <div className="min-w-0 flex-1">
        <div className="truncate text-body font-medium text-text">{displayName(contact)}</div>
        <div className="truncate text-meta text-muted">@{contact.username}</div>
      </div>
      <span className="shrink-0 text-muted">
        <I.ChatIcon className="h-4 w-4" />
      </span>
    </button>
  )
}

export function ContactsView({
  onBack,
  onMessage,
}: {
  /** Supplied only on narrow; undefined on desktop, where the list stays
   * visible and the arrow would have nowhere to go. */
  onBack?: () => void
  onMessage: (peerId: string) => void
}) {
  const { t } = useTranslation()
  const [contacts, setContacts] = useState<User[]>()
  const [error, setError] = useState<string>()

  useEffect(() => {
    let alive = true
    setContacts(undefined)
    setError(undefined)
    listContacts()
      .then((c) => alive && setContacts(c))
      .catch(() => alive && setError(t("contacts.loadFailed")))
    return () => {
      alive = false
    }
  }, [])

  return (
    <section className="animate-rise-in flex h-full min-w-0 flex-1 flex-col bg-bg">
      {/* calc for the same reason as the conversation header: on a phone this
          pane is the whole screen, so the header has to clear the notch, and
          `py-3` would compete with a `pt-safe` class for padding-top. */}
      <header className="flex items-center gap-3 border-b border-border px-4 pb-3 pt-[calc(0.75rem+env(safe-area-inset-top,0px))]">
        {onBack && (
          <IconButton
            onClick={onBack}
            label={t("common.backToChats")}
            className="-ml-1"
          >
            <I.BackIcon />
          </IconButton>
        )}
        <div>
          <h2 className="text-title-sm font-semibold text-text">{t("contacts.title")}</h2>
          <p className="text-body text-muted">{t("contacts.subtitle")}</p>
        </div>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        {error && <p className="px-4 py-6 text-body text-danger">{error}</p>}
        {!contacts && !error && (
          <p className="px-4 py-6 text-body text-muted">{t("contacts.loading")}</p>
        )}
        {contacts && contacts.length === 0 && (
          <div className="px-4 py-6 text-body text-muted">{t("contacts.empty")}</div>
        )}
        {contacts?.map((c) => <ContactRow key={c.id} contact={c} onMessage={onMessage} />)}
      </div>
    </section>
  )
}