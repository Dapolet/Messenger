/**
 * Bot management: create, inspect, rotate, webhook, invite, delete.
 *
 * This is the only place a bot's credentials are ever visible. The server holds
 * a sha256 of the token and a sha256 of the webhook secret and has no endpoint
 * that can return either again — by design, so a leaked token cannot be
 * recovered by anyone who reaches this screen later. That makes the reveal
 * below a one-shot obligation rather than a view: once it is dismissed the
 * credential is gone and the only way forward is to rotate, which immediately
 * breaks whatever was using the old one. So the reveal is unmissable, says so,
 * and offers to copy before it can be closed.
 *
 * The chat picker deliberately does not pre-filter by permission. The rule that
 * decides who may place a bot — membership in a direct chat, `can_manage_members`
 * in a group or channel — is a server authority question with three branches, and
 * a client copy of it would be a second implementation that silently drifts from
 * the one that matters. Offering the attempt and reporting the refusal keeps a
 * single source of truth; the cost is one round trip on the chats the user is not
 * allowed to place into.
 */
import { useCallback, useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import {
  addBotToChat,
  createBot,
  deleteBot,
  listBots,
  rotateBotToken,
  setBotWebhook,
  type BotDTO,
} from "../api"
import { chatsStore, useStore } from "../stores"
import i18n from "../i18n"
import { displayName } from "./helpers"
import { Button, Dialog, IconButton, TextField } from "./primitives"
import * as I from "./icons"

/** A credential that exists exactly once and must be copied before dismissal. */
interface OneShot {
  botId: string
  label: string
  value: string
  /** Shown under the value when the credential is not the token itself. */
  note?: string
}

function chatName(chat: { kind: string; title?: string; peer?: unknown }): string {
  // Saved Messages is peerless and untitled, so it has no name to derive -- the
  // localized label is the whole of it. Returning the raw kind would put the
  // word "saved" in the list.
  if (chat.kind === "saved") return i18n.t("chats.savedMessages")
  return chat.title ?? displayName(chat.peer as never)
}

export function BotsManager({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation()
  const { items: chats } = useStore(chatsStore)
  const [bots, setBots] = useState<BotDTO[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState<string>()
  const [oneShot, setOneShot] = useState<OneShot>()

  const [name, setName] = useState("")
  const [handle, setHandle] = useState("")
  const [creating, setCreating] = useState(false)

  const [webhookDraft, setWebhookDraft] = useState<Record<string, string>>({})
  const [inviteFor, setInviteFor] = useState<string>()
  // The bot whose deletion is being confirmed, rather than deleted outright.
  const [deletingFor, setDeletingFor] = useState<string>()

  const reload = useCallback(async () => {
    setLoading(true)
    try {
      setBots(await listBots())
      setError(undefined)
    } catch {
      setError(t("bots.errors.load"))
    } finally {
      setLoading(false)
    }
  }, [t])

  useEffect(() => {
    void reload()
  }, [reload])

  async function guard(key: string, fn: () => Promise<void>): Promise<void> {
    setBusy(key)
    setError(undefined)
    try {
      await fn()
    } catch (e) {
      // The server's own message, not a generic string. ApiError already carries
      // whatever the route put in its `error` field, and discarding it here is
      // what turns a diagnosable failure into a guessing game: a delete refused
      // by a foreign key has a specific cause, and "that didn't work" points at
      // the client instead of at the row that could not be deleted.
      setError(e instanceof Error && e.message ? e.message : t("bots.errors.action"))
    } finally {
      setBusy(undefined)
    }
  }

  function submitCreate(): void {
    const username = handle.trim()
    if (!username) return
    void guard("create", async () => {
      const made = await createBot(username, name.trim() || username)
      setName("")
      setHandle("")
      setCreating(false)
      setOneShot({
        botId: made.bot.user_id,
        label: t("bots.token"),
        value: made.token,
        note: t("bots.tokenOnceHint"),
      })
      await reload()
    })
  }

  function rotate(bot: BotDTO): void {
    void guard(`rotate:${bot.user_id}`, async () => {
      const token = await rotateBotToken(bot.user_id)
      setOneShot({
        botId: bot.user_id,
        label: t("bots.token"),
        value: token,
        note: t("bots.rotateInvalidates"),
      })
    })
  }

  function saveWebhook(bot: BotDTO): void {
    const url = (webhookDraft[bot.user_id] ?? "").trim()
    if (!url) return
    void guard(`hook:${bot.user_id}`, async () => {
      const res = await setBotWebhook(bot.user_id, url)
      setWebhookDraft((d) => ({ ...d, [bot.user_id]: "" }))
      if ("secret" in res) {
        setOneShot({
          botId: bot.user_id,
          label: t("bots.webhookSecret"),
          value: res.webhook_path,
          note: res.secret,
        })
      }
      await reload()
    })
  }

  function clearWebhook(bot: BotDTO): void {
    void guard(`hook:${bot.user_id}`, async () => {
      await setBotWebhook(bot.user_id, "")
      setWebhookDraft((d) => ({ ...d, [bot.user_id]: "" }))
      await reload()
    })
  }

  function invite(bot: BotDTO, chatId: string): void {
    void guard(`invite:${bot.user_id}`, async () => {
      await addBotToChat(chatId, bot.user_id)
      setInviteFor(undefined)
      await reload()
    })
  }

  function remove(bot: BotDTO): void {
    void guard(`del:${bot.user_id}`, async () => {
      await deleteBot(bot.user_id)
      setDeletingFor(undefined)
      await reload()
    })
  }

  async function copy(value: string): Promise<void> {
    try {
      await navigator.clipboard?.writeText(value)
    } catch {
      /* clipboard unavailable; the value stays selectable on screen */
    }
  }

  // Deleting a bot is not a single-row edit: it removes the account everywhere
  // and takes every message the bot sent with it, in every chat. That is
  // irreversible and it is not obvious from a trash icon, so it is confirmed.
  if (deletingFor) {
    const bot = bots.find((b) => b.user_id === deletingFor)
    return (
      <Dialog onClose={() => setDeletingFor(undefined)} label={t("bots.delete")} size="sm">
        <Dialog.Header title={t("bots.deleteConfirm")} onClose={() => setDeletingFor(undefined)} />
        <Dialog.Body>
          <div className="grid gap-3">
            <p className="break-all text-body text-text">
              @{bot?.username}
            </p>
            <p className="text-meta leading-snug text-muted">{t("bots.deleteWarning")}</p>
            <div className="flex justify-end gap-1.5">
              <Button type="button" variant="ghost" onClick={() => setDeletingFor(undefined)}>
                {t("bots.cancel")}
              </Button>
              <Button
                type="button"
                variant="dangerSolid"
                disabled={busy === `del:${deletingFor}`}
                onClick={() => bot && remove(bot)}
              >
                {t("bots.delete")}
              </Button>
            </div>
          </div>
        </Dialog.Body>
      </Dialog>
    )
  }

  // The reveal takes over the dialog. It is modal by accident: the credentials
  // behind it are unrecoverable, so navigating away mid-copy would lose them.
  if (oneShot) {
    return (
      <Dialog onClose={() => setOneShot(undefined)} label={oneShot.label} size="sm">
        <Dialog.Header title={oneShot.label} onClose={() => setOneShot(undefined)} />
        <Dialog.Body>
          <div className="grid gap-3">
            <p className="text-body text-danger">{t("bots.onlyOnce")}</p>
            <div className="rounded-xl border border-border bg-elevated p-3">
              <div className="break-all font-mono text-meta text-text">{oneShot.value}</div>
              {oneShot.note && (
                <div className="mt-1 break-all text-micro text-muted">{oneShot.note}</div>
              )}
            </div>
            <div className="flex gap-2">
              <Button type="button" variant="secondary" onClick={() => void copy(oneShot.value)}>
                {t("bots.copy")}
              </Button>
              <Button type="button" onClick={() => setOneShot(undefined)}>
                {t("bots.done")}
              </Button>
            </div>
          </div>
        </Dialog.Body>
      </Dialog>
    )
  }

  return (
    <Dialog onClose={onClose} label={t("bots.section")} size="md">
      <Dialog.Header title={t("bots.section")} onClose={onClose} />
      <Dialog.Body>
        <div className="grid gap-3">
          <p className="text-body text-muted">{t("bots.hint")}</p>

          {loading && <p className="text-body text-muted">{t("common.loading")}</p>}
          {!loading && bots.length === 0 && (
            <p className="text-body text-muted">{t("bots.none")}</p>
          )}

          {bots.map((b) => (
            <section key={b.user_id} className="grid gap-2 rounded-xl border border-border bg-elevated p-3">
              <div className="flex items-center gap-2">
                <div className="min-w-0 flex-1">
                  <div className="truncate text-body font-medium text-text">
                    {b.display_name || b.username}
                  </div>
                  <div className="truncate text-meta text-muted">@{b.username}</div>
                </div>
                <IconButton
                  onClick={() => setDeletingFor(b.user_id)}
                  disabled={busy === `del:${b.user_id}`}
                  label={t("bots.delete")}
                  size="sm"
                  variant="danger"
                  className="hover:bg-panel active:bg-panel"
                >
                  <I.TrashIcon className="h-4 w-4" />
                </IconButton>
              </div>

              <div className="flex flex-wrap items-center gap-1.5">
                <Button
                  type="button"
                  variant="secondary"
                  disabled={busy === `rotate:${b.user_id}`}
                  onClick={() => rotate(b)}
                >
                  {t("bots.rotate")}
                </Button>
                <Button
                  type="button"
                  variant="secondary"
                  onClick={() => setInviteFor(inviteFor === b.user_id ? undefined : b.user_id)}
                >
                  {t("bots.addToChat")}
                </Button>
              </div>

              <div className="flex items-end gap-1.5">
                <TextField
                  value={webhookDraft[b.user_id] ?? ""}
                  onChange={(v) => setWebhookDraft((d) => ({ ...d, [b.user_id]: v }))}
                  label={t("bots.webhookUrl")}
                  placeholder={t("bots.webhookPlaceholder")}
                  className="min-w-0 flex-1"
                />
                <Button
                  type="button"
                  disabled={busy === `hook:${b.user_id}` || !(webhookDraft[b.user_id] ?? "").trim()}
                  onClick={() => saveWebhook(b)}
                >
                  {t("common.save")}
                </Button>
                {b.webhook_url && (
                  <Button
                    type="button"
                    variant="secondary"
                    disabled={busy === `hook:${b.user_id}`}
                    onClick={() => clearWebhook(b)}
                  >
                    {t("bots.clearWebhook")}
                  </Button>
                )}
              </div>
              {b.webhook_url && (
                <div className="truncate text-micro text-muted">{b.webhook_url}</div>
              )}

              {inviteFor === b.user_id && (
                <div className="max-h-48 overflow-y-auto rounded-lg border border-border">
                  {chats
                    .filter((c) => !c.isArchived)
                    .map((c) => (
                      <button
                        key={c.id}
                        type="button"
                        disabled={busy === `invite:${b.user_id}`}
                        onClick={() => invite(b, c.id)}
                        className="block w-full truncate border-b border-border px-2 py-1.5 text-left text-meta text-text transition last:border-b-0 hover:bg-panel active:bg-panel"
                      >
                        {chatName(c) || c.id}
                      </button>
                    ))}
                </div>
              )}
            </section>
          ))}

          {creating ? (
            <section className="grid gap-2 rounded-xl border border-border p-3">
              <TextField
                value={handle}
                onChange={setHandle}
                label={t("bots.username")}
                placeholder={t("bots.usernamePlaceholder")}
              />
              <TextField
                value={name}
                onChange={setName}
                label={t("bots.displayName")}
                placeholder={t("bots.displayNamePlaceholder")}
              />
              <div className="flex gap-2">
                <Button type="button" onClick={submitCreate} disabled={!handle.trim() || busy === "create"}>
                  {t("bots.create")}
                </Button>
                <Button type="button" variant="secondary" onClick={() => setCreating(false)}>
                  {t("common.cancel")}
                </Button>
              </div>
            </section>
          ) : (
            <button
              onClick={() => setCreating(true)}
              className="flex items-center justify-center gap-2 rounded-xl border border-dashed border-border px-3 py-2.5 text-body font-medium text-muted transition hover:border-accent active:border-accent hover:text-text active:text-text"
            >
              <I.PlusIcon className="h-4 w-4" /> {t("bots.create")}
            </button>
          )}

          {error && <p className="text-body text-danger">{error}</p>}
        </div>
      </Dialog.Body>
    </Dialog>
  )
}
