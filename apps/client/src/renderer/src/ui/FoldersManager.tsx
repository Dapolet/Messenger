import { useMemo, useState } from "react"
import { useTranslation } from "react-i18next"
import { chatsStore, emptyFolderFilter, folders, foldersStore, useStore, type FolderFilter } from "../stores"
import { displayName } from "./helpers"
import { Avatar } from "./Avatar"
import * as I from "./icons"

interface Draft {
  name: string
  filter: FolderFilter
}

function draftFrom(
  name: string,
  filter: FolderFilter,
): Draft {
  return {
    name,
    filter: {
      include_chat_ids: [...filter.include_chat_ids],
      exclude_chat_ids: [...filter.exclude_chat_ids],
      unread_only: filter.unread_only,
    },
  }
}

function FolderEditor({
  initial,
  onCancel,
  submitLabel,
  saving,
  onSubmit,
}: {
  initial: Draft
  onCancel: () => void
  submitLabel: string
  saving: boolean
  onSubmit: (draft: Draft) => void
}) {
  const { t } = useTranslation()
  const { items: chats } = useStore(chatsStore)
  const [draft, setDraft] = useState<Draft>(initial)

  const selectable = useMemo(() => chats.filter((c) => !c.isArchived), [chats])
  const include = draft.filter.include_chat_ids

  function toggleChat(id: string): void {
    setDraft((d) => ({
      ...d,
      filter: {
        ...d.filter,
        include_chat_ids: include.includes(id)
          ? include.filter((x) => x !== id)
          : [...include, id],
      },
    }))
  }

  return (
    <div className="grid gap-3 rounded-xl border border-border bg-elevated p-3">
      <input
        autoFocus
        value={draft.name}
        onChange={(e) => setDraft((d) => ({ ...d, name: e.target.value }))}
        placeholder={t("folders.namePlaceholder")}
        aria-label={t("folders.name")}
        className="w-full rounded-lg border border-border bg-bg px-3 py-2 text-sm text-text outline-none placeholder:text-muted/60 focus:border-accent"
      />

      <label className="flex items-center gap-2 text-sm text-text">
        <input
          type="checkbox"
          checked={draft.filter.unread_only}
          onChange={(e) =>
            setDraft((d) => ({ ...d, filter: { ...d.filter, unread_only: e.target.checked } }))
          }
          className="h-4 w-4 accent-[var(--color-accent)]"
        />
        {t("folders.unreadOnly")}
      </label>

      <div className="grid gap-1.5">
        <span className="text-xs font-semibold uppercase tracking-wide text-muted">
          {t("folders.chats")}
        </span>
        {selectable.length === 0 && (
          <p className="text-xs text-muted">{t("folders.noChats")}</p>
        )}
        {selectable.map((c) => (
          <label key={c.id} className="flex items-center gap-2 rounded-lg px-1 py-1 text-sm text-text">
            <input
              type="checkbox"
              checked={include.includes(c.id)}
              onChange={() => toggleChat(c.id)}
              className="h-4 w-4 accent-[var(--color-accent)]"
            />
            <Avatar name={displayName(c.peer) || c.title || "?"} size="sm" />
            <span className="min-w-0 truncate">{c.title ?? displayName(c.peer)}</span>
          </label>
        ))}
        {selectable.length > 0 && include.length === 0 && (
          <p className="text-xs text-muted">{t("folders.includeHint")}</p>
        )}
      </div>

      <div className="flex justify-end gap-2">
        <button
          type="button"
          onClick={onCancel}
          className="rounded-lg px-3 py-1.5 text-sm text-muted transition hover:bg-panel hover:text-text"
        >
          {t("common.cancel")}
        </button>
        <button
          type="button"
          disabled={saving || draft.name.trim() === ""}
          onClick={() => onSubmit({ ...draft, name: draft.name.trim() })}
          className="rounded-lg bg-accent px-3 py-1.5 text-sm font-semibold text-accent-ink transition hover:brightness-110 disabled:opacity-50"
        >
          {submitLabel}
        </button>
      </div>
    </div>
  )
}

export function FoldersManager({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation()
  const { items, saving } = useStore(foldersStore)
  const [editingId, setEditingId] = useState<string | undefined>(undefined)
  const [creating, setCreating] = useState(false)
  const [error, setError] = useState<string | undefined>(undefined)

  async function handleCreate(draft: Draft): Promise<void> {
    setError(undefined)
    const made = await folders.create(draft.name, draft.filter)
    if (!made) setError(t("folders.errors.save"))
    else setCreating(false)
  }

  async function handleUpdate(id: string, draft: Draft): Promise<void> {
    setError(undefined)
    const ok = await folders.update(id, { name: draft.name, filter: draft.filter })
    if (!ok) setError(t("folders.errors.save"))
    else setEditingId(undefined)
  }

  async function handleDelete(id: string): Promise<void> {
    setError(undefined)
    const ok = await folders.removeRemote(id)
    if (!ok) setError(t("folders.errors.delete"))
  }

  async function move(index: number, delta: number): Promise<void> {
    const next = index + delta
    if (next < 0 || next >= items.length) return
    const ids = items.map((f) => f.id)
    const a = ids[index]
    const b = ids[next]
    if (a === undefined || b === undefined) return
    ids[index] = b
    ids[next] = a
    await folders.reorder(ids)
  }

  return (
    <div
      className="absolute inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div
        className="flex max-h-[80vh] w-full max-w-sm flex-col overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl"
        role="dialog"
        aria-label={t("folders.manage")}
      >
        <div className="flex items-center justify-between border-b border-border px-5 py-4">
          <h2 className="text-lg font-semibold text-text">{t("folders.manage")}</h2>
          <button
            onClick={onClose}
            className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
            aria-label={t("common.close")}
          >
            <I.CloseIcon />
          </button>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto p-4">
          <div className="grid gap-3">
            {items.length === 0 && !creating && (
              <p className="text-sm text-muted">{t("folders.none")}</p>
            )}

            {items.map((f, i) =>
              editingId === f.id ? (
                <FolderEditor
                  key={f.id}
                  initial={draftFrom(f.name, f.filter)}
                  saving={saving}
                  submitLabel={t("folders.save")}
                  onSubmit={(d) => void handleUpdate(f.id, d)}
                  onCancel={() => setEditingId(undefined)}
                />
              ) : (
                <div key={f.id} className="flex items-center gap-2 rounded-xl border border-border bg-elevated p-3">
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium text-text">{f.name}</div>
                    <div className="text-xs text-muted">
                      {f.filter.unread_only ? t("folders.unreadOnly") : t("folders.allChats")}
                      {f.filter.include_chat_ids.length > 0
                        ? ` · ${t("folders.chatCount", { count: f.filter.include_chat_ids.length })}`
                        : ""}
                    </div>
                  </div>
                  <button
                    onClick={() => void move(i, -1)}
                    disabled={i === 0}
                    aria-label={t("folders.moveUp")}
                    className="rounded-lg p-1.5 text-muted transition hover:bg-panel hover:text-text disabled:opacity-30"
                  >
                    ↑
                  </button>
                  <button
                    onClick={() => void move(i, 1)}
                    disabled={i === items.length - 1}
                    aria-label={t("folders.moveDown")}
                    className="rounded-lg p-1.5 text-muted transition hover:bg-panel hover:text-text disabled:opacity-30"
                  >
                    ↓
                  </button>
                  <button
                    onClick={() => setEditingId(f.id)}
                    aria-label={t("folders.edit")}
                    className="rounded-lg p-1.5 text-muted transition hover:bg-panel hover:text-text"
                  >
                    <I.EditIcon className="h-4 w-4" />
                  </button>
                  <button
                    onClick={() => void handleDelete(f.id)}
                    aria-label={t("folders.delete")}
                    className="rounded-lg p-1.5 text-danger transition hover:bg-panel"
                  >
                    <I.TrashIcon className="h-4 w-4" />
                  </button>
                </div>
              ),
            )}

            {creating ? (
              <FolderEditor
                initial={{ name: "", filter: emptyFolderFilter() }}
                saving={saving}
                submitLabel={t("folders.create")}
                onSubmit={(d) => void handleCreate(d)}
                onCancel={() => setCreating(false)}
              />
            ) : (
              <button
                onClick={() => setCreating(true)}
                className="flex items-center justify-center gap-2 rounded-xl border border-dashed border-border px-3 py-2.5 text-sm font-medium text-muted transition hover:border-accent hover:text-text"
              >
                <I.PlusIcon className="h-4 w-4" /> {t("folders.create")}
              </button>
            )}

            {error && <p className="text-sm text-danger">{error}</p>}
          </div>
        </div>
      </div>
    </div>
  )
}
