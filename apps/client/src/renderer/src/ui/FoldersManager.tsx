import { useMemo, useState } from "react"
import { useTranslation } from "react-i18next"
import { chatsStore, emptyFolderFilter, folders, foldersStore, quickFilters, quickFiltersStore, useStore, type FolderFilter } from "../stores"
import { displayName, QUICK_FILTERS } from "./helpers"
import { Avatar } from "./Avatar"
import { Button, Dialog, IconButton, TextField } from "./primitives"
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
      <TextField
        autoFocus
        label={t("folders.name")}
        placeholder={t("folders.namePlaceholder")}
        value={draft.name}
        onChange={(v) => setDraft((d) => ({ ...d, name: v }))}
      />

      <label className="flex items-center gap-2 text-body text-text">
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
        <span className="text-meta font-semibold uppercase tracking-wide text-muted">
          {t("folders.chats")}
        </span>
        {selectable.length === 0 && (
          <p className="text-meta text-muted">{t("folders.noChats")}</p>
        )}
        {selectable.map((c) => (
          <label key={c.id} className="flex items-center gap-2 rounded-lg px-1 py-1 text-body text-text">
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
          <p className="text-meta text-muted">{t("folders.includeHint")}</p>
        )}
      </div>

      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" onClick={onCancel}>
          {t("common.cancel")}
        </Button>
        <Button
          type="button"
          variant="primary"
          disabled={saving || draft.name.trim() === ""}
          onClick={() => onSubmit({ ...draft, name: draft.name.trim() })}
        >
          {submitLabel}
        </Button>
      </div>
    </div>
  )
}

export function FoldersManager({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation()
  const { items, saving } = useStore(foldersStore)
  const { hidden } = useStore(quickFiltersStore)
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
    <Dialog onClose={onClose} label={t("folders.manage")} size="sm">
      <Dialog.Header title={t("folders.manage")} onClose={onClose} />
      <Dialog.Body>
          <div className="grid gap-3">
            <section className="grid gap-2 rounded-xl border border-border bg-elevated p-3">
              <span className="text-meta font-semibold uppercase tracking-wide text-muted">
                {t("folders.sidebarChips")}
              </span>
              <p className="text-meta text-muted">{t("folders.sidebarChipsHint")}</p>
              <div className="flex flex-wrap gap-1.5">
                {QUICK_FILTERS.map((f) => {
                  const isHidden = hidden.includes(f.key)
                  return (
                    <button
                      key={f.key}
                      type="button"
                      onClick={() => quickFilters.toggle(f.key)}
                      aria-pressed={!isHidden}
                      className={`shrink-0 rounded-full px-3 py-1 text-meta font-medium transition ${
                        isHidden
                          ? "line-through bg-panel text-muted hover:text-text active:text-text"
                          : "bg-accent text-accent-ink"
                      }`}
                    >
                      {t(f.labelKey)}
                    </button>
                  )
                })}
              </div>
            </section>

            {items.length === 0 && !creating && (
              <p className="text-body text-muted">{t("folders.none")}</p>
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
                    <div className="truncate text-body font-medium text-text">{f.name}</div>
                    <div className="text-meta text-muted">
                      {f.filter.unread_only ? t("folders.unreadOnly") : t("folders.allChats")}
                      {f.filter.include_chat_ids.length > 0
                        ? ` · ${t("folders.chatCount", { count: f.filter.include_chat_ids.length })}`
                        : ""}
                    </div>
                  </div>
                  <IconButton
                    onClick={() => void move(i, -1)}
                    disabled={i === 0}
                    label={t("folders.moveUp")}
                    size="sm"
                    className="hover:bg-panel active:bg-panel hover:text-text active:text-text"
                  >
                    <I.ArrowUpIcon className="h-4 w-4" />
                  </IconButton>
                  <IconButton
                    onClick={() => void move(i, 1)}
                    disabled={i === items.length - 1}
                    label={t("folders.moveDown")}
                    size="sm"
                    className="hover:bg-panel active:bg-panel hover:text-text active:text-text"
                  >
                    <I.ArrowDownIcon className="h-4 w-4" />
                  </IconButton>
                  <IconButton
                    onClick={() => setEditingId(f.id)}
                    label={t("folders.edit")}
                    size="sm"
                    className="hover:bg-panel active:bg-panel hover:text-text active:text-text"
                  >
                    <I.EditIcon className="h-4 w-4" />
                  </IconButton>
                  <IconButton
                    onClick={() => void handleDelete(f.id)}
                    label={t("folders.delete")}
                    size="sm"
                    variant="danger"
                    className="hover:bg-panel active:bg-panel"
                  >
                    <I.TrashIcon className="h-4 w-4" />
                  </IconButton>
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
                className="flex items-center justify-center gap-2 rounded-xl border border-dashed border-border px-3 py-2.5 text-body font-medium text-muted transition hover:border-accent active:border-accent hover:text-text active:text-text"
              >
                <I.PlusIcon className="h-4 w-4" /> {t("folders.create")}
              </button>
            )}

            {error && <p className="text-body text-danger">{error}</p>}
          </div>
      </Dialog.Body>
    </Dialog>
  )
}
