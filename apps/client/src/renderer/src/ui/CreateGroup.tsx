import { useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
import * as api from "../api"
import { chats } from "../stores"
import { Avatar } from "./Avatar"
import { Button, Dialog, Segmented, TextField } from "./primitives"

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
    <Dialog onClose={onClose} label={t("group.createGroup")} size="sm">
      <Dialog.Header title={t("group.createGroup")} onClose={onClose} />
      <Dialog.Body className="grid gap-4">
        <Segmented
          label={t("group.createGroup")}
          value={kind}
          onChange={setKind}
          options={[
            { value: "group", label: t("group.createTitle") },
            { value: "channel", label: t("group.createChannel") },
          ]}
        />

        <TextField
          label={t("group.titleLabel")}
          value={title}
          onChange={setTitle}
          onKeyDown={(e) => {
            if (e.key === "Enter") void submit()
          }}
          autoFocus
        />

        <div className="grid gap-1">
          <span className="text-meta font-medium text-muted">{t("group.createMembers")}</span>
          {loading && <p className="text-meta text-muted">{t("common.loading")}</p>}
          {!loading && contacts.length === 0 && (
            <p className="text-meta text-muted">{t("group.noContacts")}</p>
          )}
          <div className="grid max-h-48 gap-1 overflow-y-auto">
            {contacts.map((c) => {
              const on = picked.includes(c.id)
              return (
                <label
                  key={c.id}
                  className="flex cursor-pointer items-center gap-2 rounded-control px-1 py-1 text-body text-text"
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

        {error && <p className="text-body text-danger">{error}</p>}
      </Dialog.Body>
      <Dialog.Footer>
        <Button variant="ghost" onClick={onClose}>
          {t("chats.cancel")}
        </Button>
        <Button
          variant="primary"
          onClick={() => void submit()}
          disabled={saving || !title.trim()}
        >
          {t("group.create")}
        </Button>
      </Dialog.Footer>
    </Dialog>
  )
}
