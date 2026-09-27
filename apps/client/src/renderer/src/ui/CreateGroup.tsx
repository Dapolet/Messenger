import { useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
import * as api from "../api"
import { chats } from "../stores"
import { Avatar } from "./Avatar"
import * as I from "./icons"

/**
 * Creates a group or a channel.
 *
 * The two are the same endpoint with a different `kind`, and the one behavioural
 * difference is worth stating here: a channel is a broadcast, so its members
 * read and comment without being able to post, while a group is a conversation
 * everyone in can post to. The server decides that per member — this only picks
 * which kind to ask for.
 */
export function CreateGroupDialog({
  onClose,
  onCreated,
}: {
  onClose: () => void
  onCreated: (chatId: string) => void
}) {
  const { t } = useTranslation()
  const [kind, setKind] = useState<"group" | "channel">("group")
  const [title, setTitle] = useState("")
  const [contacts, setContacts] = useState<User[]>([])
  const [picked, setPicked] = useState<string[]>([])
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string>()

  useEffect(() => {
    let live = true
    void api
      .listContacts()
      .then((cs) => {
        if (live) setContacts(cs)
      })
      .catch(() => {
        if (live) setContacts([])
      })
      .finally(() => {
        if (live) setLoading(false)
      })
    return () => {
      live = false
    }
  }, [])

  async function submit(): Promise<void> {
    const name = title.trim()
    if (!name || saving) return
    setSaving(true)
    setError(undefined)
    try {
      const chat = await api.createGroup({ title: name, kind, memberIds: picked })
      // The server broadcasts to everyone added, but this device needs its own
      // list updated or the new chat would not appear until the next reload.
      chats.upsert(chat)
      onCreated(chat.id)
    } catch (err) {
      setError(err instanceof Error ? err.message : t("group.create"))
    } finally {
      setSaving(false)
    }
  }

  return (
    <div
      className="fixed inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div
        className="flex max-h-[85vh] w-full max-w-sm flex-col overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl"
        role="dialog"
        aria-label={t("group.createGroup")}
      >
        <div className="flex items-center justify-between border-b border-border px-5 py-4">
          <h2 className="text-lg font-semibold text-text">{t("group.createGroup")}</h2>
          <button
            onClick={onClose}
            className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
            aria-label={t("common.close")}
          >
            <I.CloseIcon />
          </button>
        </div>

        <div className="grid gap-3 overflow-y-auto p-4">
          <div className="flex gap-1 rounded-xl bg-elevated p-1">
            {(["group", "channel"] as const).map((k) => (
              <button
                key={k}
                onClick={() => setKind(k)}
                className={`flex-1 rounded-lg px-3 py-1.5 text-sm font-medium transition ${
                  kind === k ? "bg-panel text-text shadow-sm" : "text-muted hover:text-text"
                }`}
              >
                {k === "group" ? t("group.createTitle") : t("group.createChannel")}
              </button>
            ))}
          </div>

          <label className="grid gap-1">
            <span className="text-xs font-medium text-muted">{t("group.titleLabel")}</span>
            <input
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void submit()
              }}
              autoFocus
              className="rounded-lg border border-border bg-elevated px-3 py-2 text-sm text-text"
            />
          </label>

          <div className="grid gap-1">
            <span className="text-xs font-medium text-muted">{t("group.createMembers")}</span>
            {loading && <p className="text-xs text-muted">{t("common.loading")}</p>}
            {!loading && contacts.length === 0 && (
              <p className="text-xs text-muted">{t("group.noContacts")}</p>
            )}
            <div className="grid max-h-48 gap-1 overflow-y-auto">
              {contacts.map((c) => {
                const on = picked.includes(c.id)
                return (
                  <label
                    key={c.id}
                    className="flex cursor-pointer items-center gap-2 rounded-lg px-1 py-1 text-sm text-text"
                  >
                    <input
                      type="checkbox"
                      checked={on}
                      onChange={() =>
                        setPicked((p) => (on ? p.filter((x) => x !== c.id) : [...p, c.id]))
                      }
                    />
                    <Avatar name={c.displayName || c.username || c.id} size="sm" />
                    <span className="truncate">{c.displayName || c.username || c.id}</span>
                  </label>
                )
              })}
            </div>
          </div>

          {error && <p className="text-sm text-danger">{error}</p>}

          <div className="flex gap-2">
            <button
              onClick={() => void submit()}
              disabled={saving || !title.trim()}
              className="flex-1 rounded-lg bg-accent px-3 py-2 text-sm font-medium text-accent-ink transition disabled:opacity-40"
            >
              {t("group.create")}
            </button>
            <button
              onClick={onClose}
              className="rounded-lg px-3 py-2 text-sm text-muted transition hover:text-text"
            >
              {t("chats.cancel")}
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}
