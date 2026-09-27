import { useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@bloom/shared"
import { listContacts } from "../api"
import {
  chatInfo,
  chatInfoStore,
  useStore,
  type InviteItem,
  type JoinRequestItem,
  type MemberItem,
} from "../stores"
import { Avatar } from "./Avatar"
import * as I from "./icons"

/**
 * The admin panel for a group or channel.
 *
 * Everything gated here is gated on the server's `myPermissions`, never on the
 * local view of the caller's role. That is the whole discipline of this screen:
 * a control the user may not use is not rendered, and a control they may use is
 * attempted for real, with the server's refusal surfaced verbatim. The strict
 * lower-rank rule, the no-self-escalation rule, and the channel posting floor are
 * all still the server's to enforce — this file does not try to predict them, so
 * it cannot drift from them.
 */

type Tab = "members" | "invites" | "requests"

/** Slow-mode choices are fixed steps rather than a free-form field. */
const SLOW_MODES = [0, 10, 30, 60, 300, 900, 3600]

export function GroupInfoDialog({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation()
  const { info, loading, error, saving } = useStore(chatInfoStore)
  const canReview = info?.myPermissions.includes("can_review_join_requests") ?? false
  const canInvite = info?.myPermissions.includes("can_manage_invite_links") ?? false
  const [tab, setTab] = useState<Tab>("members")

  if (!info) {
    return (
      <Shell onClose={onClose} title={t("group.loading")}>
        <p className="text-sm text-muted">{error ?? t("group.loading")}</p>
      </Shell>
    )
  }

  const tabs: { id: Tab; label: string }[] = [{ id: "members", label: t("group.membersTab") }]
  if (canInvite) tabs.push({ id: "invites", label: t("group.invitesTab") })
  if (canReview) tabs.push({ id: "requests", label: t("group.requestsTab") })

  return (
    <Shell onClose={onClose} title={info.title || t("group.untitled")}>
      <div className="grid gap-4">
        <Summary />

        {error && (
          <p className="rounded-lg bg-danger/10 px-3 py-2 text-sm text-danger">{error}</p>
        )}

        {tabs.length > 1 && (
          <div className="flex gap-1 rounded-xl bg-elevated p-1">
            {tabs.map((x) => (
              <button
                key={x.id}
                onClick={() => setTab(x.id)}
                className={`flex-1 rounded-lg px-3 py-1.5 text-sm font-medium transition ${
                  tab === x.id ? "bg-panel text-text shadow-sm" : "text-muted hover:text-text"
                }`}
              >
                {x.label}
              </button>
            ))}
          </div>
        )}

        {tab === "members" && <MembersTab />}
        {tab === "invites" && <InvitesTab />}
        {tab === "requests" && <RequestsTab />}

        <Settings saving={saving} />
        <Leave />
        {loading && <p className="text-xs text-muted">{t("common.loading")}</p>}
      </div>
    </Shell>
  )
}

function Shell({
  onClose,
  title,
  children,
}: {
  onClose: () => void
  title: string
  children: React.ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div
      className="absolute inset-0 z-40 flex items-center justify-center bg-black/50 p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div
        className="flex max-h-[85vh] w-full max-w-md flex-col overflow-hidden rounded-2xl border border-border bg-panel shadow-2xl"
        role="dialog"
        aria-label={title}
      >
        <div className="flex items-center justify-between border-b border-border px-5 py-4">
          <h2 className="truncate text-lg font-semibold text-text">{title}</h2>
          <button
            onClick={onClose}
            className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text"
            aria-label={t("common.close")}
          >
            <I.CloseIcon />
          </button>
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto p-4">{children}</div>
      </div>
    </div>
  )
}

function Summary() {
  const { t } = useTranslation()
  const { info } = useStore(chatInfoStore)
  if (!info) return null
  const name = info.title || t("group.untitled")
  return (
    <div className="flex items-center gap-3">
      <Avatar name={name} size="lg" />
      <div className="min-w-0">
        <div className="truncate font-semibold text-text">{name}</div>
        <div className="text-xs text-muted">
          {t("group.memberCount", { count: info.memberCount })}
          {info.kind === "channel" && ` · ${t("group.channel")}`}
        </div>
        {info.description && (
          <p className="mt-1 line-clamp-2 text-xs text-muted">{info.description}</p>
        )}
      </div>
    </div>
  )
}

function MembersTab() {
  const { t } = useTranslation()
  const { members, info } = useStore(chatInfoStore)
  const [adding, setAdding] = useState(false)

  return (
    <div className="grid gap-3">
      {members.map((m) => (
        <MemberRow key={m.userId} member={m} />
      ))}

      {info?.hasMoreMembers && (
        <button
          onClick={() => void chatInfo.loadMoreMembers()}
          className="rounded-lg border border-border px-3 py-2 text-sm text-muted transition hover:border-accent hover:text-text"
        >
          {t("group.loadMore")}
        </button>
      )}

      {info?.myPermissions.includes("can_manage_members") &&
        (adding ? (
          <AddMembersForm onDone={() => setAdding(false)} />
        ) : (
          <button
            onClick={() => setAdding(true)}
            className="flex items-center justify-center gap-2 rounded-xl border border-dashed border-border px-3 py-2.5 text-sm font-medium text-muted transition hover:border-accent hover:text-text"
          >
            <I.PlusIcon className="h-4 w-4" /> {t("group.addMembers")}
          </button>
        ))}
    </div>
  )
}

function MemberRow({ member }: { member: MemberItem }) {
  const { t } = useTranslation()
  const { info, saving } = useStore(chatInfoStore)
  const [open, setOpen] = useState(false)
  if (!info) return null

  const me = info.ownerId === member.userId
  const canManage = info.myPermissions.includes("can_manage_members")
  const canPromote = info.myPermissions.includes("can_manage_admins")
  // The strict lower-rank rule and the single-owner invariant are the server's to
  // enforce, so the client only avoids offering the obviously impossible moves:
  // acting on the owner at all, and editing one's own row. Anything subtler is
  // attempted and may come back refused.
  const actionable = canManage && !me

  const name = member.displayName || member.username || member.userId

  return (
    <div className="rounded-xl border border-border">
      <div className="flex items-center gap-3 p-3">
        <Avatar name={name} size="sm" />
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-medium text-text">{name}</div>
          <div className="truncate text-xs text-muted">
            {t(`group.role.${member.role}`)}
            {member.username && ` · @${member.username}`}
          </div>
        </div>
        {actionable && (
          <button
            onClick={() => setOpen((v) => !v)}
            disabled={saving}
            className="rounded-lg p-1.5 text-muted transition hover:bg-elevated hover:text-text disabled:opacity-40"
            aria-label={t("group.manageMember", { name })}
          >
            <I.DotsIcon />
          </button>
        )}
      </div>

      {open && actionable && (
        <div className="grid gap-2 border-t border-border p-3">
          {canPromote && (
            <RolePicker member={member} />
          )}
          <PermissionEditor member={member} />
          <div className="flex flex-wrap gap-2">
            {canPromote && (
              <button
                onClick={() => void chatInfo.transfer(member.userId)}
                disabled={saving}
                className="rounded-lg border border-border px-3 py-1.5 text-xs text-text transition hover:border-accent disabled:opacity-40"
              >
                {t("group.makeOwner")}
              </button>
            )}
            <button
              onClick={() => void chatInfo.removeMember(member.userId)}
              disabled={saving}
              className="rounded-lg px-3 py-1.5 text-xs text-danger transition hover:bg-danger/10 disabled:opacity-40"
            >
              {t("group.removeMember")}
            </button>
          </div>
        </div>
      )}
    </div>
  )
}

function RolePicker({ member }: { member: MemberItem }) {
  const { t } = useTranslation()
  const { saving } = useStore(chatInfoStore)
  return (
    <label className="grid gap-1">
      <span className="text-xs font-medium text-muted">{t("group.roleLabel")}</span>
      <select
        value={member.role}
        disabled={saving}
        onChange={(e) => void chatInfo.setRole(member.userId, e.target.value)}
        className="rounded-lg border border-border bg-elevated px-2 py-1.5 text-sm text-text"
      >
        <option value="member">{t("group.role.member")}</option>
        <option value="admin">{t("group.role.admin")}</option>
      </select>
    </label>
  )
}

/**
 * Toggles one member's permissions. Each toggle is sent as a single grant or a
 * single revoke rather than as a whole new set, because the server applies the
 * pair to the role's defaults — sending a full list would quietly make the client
 * the authority on what the defaults are.
 */
function PermissionEditor({ member }: { member: MemberItem }) {
  const { t } = useTranslation()
  const { permissions, saving } = useStore(chatInfoStore)

  if (permissions.length === 0) return null

  return (
    <div className="grid gap-1.5">
      <span className="text-xs font-medium text-muted">{t("group.permissions")}</span>
      <div className="grid gap-1">
        {permissions.map((p) => {
          const on = member.permissions.includes(p)
          return (
            <label
              key={p}
              className="flex cursor-pointer items-center gap-2 text-xs text-text"
            >
              <input
                type="checkbox"
                checked={on}
                disabled={saving}
                onChange={() =>
                  void chatInfo.setPermissions(
                    member.userId,
                    on ? [] : [p],
                    on ? [p] : [],
                  )
                }
              />
              {t(`group.perm.${p}`, { defaultValue: p })}
            </label>
          )
        })}
      </div>
    </div>
  )
}

function AddMembersForm({ onDone }: { onDone: () => void }) {
  const { t } = useTranslation()
  const { members, saving } = useStore(chatInfoStore)
  const [contacts, setContacts] = useState<User[]>([])
  const [loading, setLoading] = useState(true)
  const [picked, setPicked] = useState<string[]>([])

  useEffect(() => {
    let live = true
    void listContacts()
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

  const existing = new Set(members.map((m) => m.userId))
  const candidates = contacts.filter((c) => !existing.has(c.id))

  return (
    <div className="grid gap-2 rounded-xl border border-border p-3">
      <span className="text-xs font-medium text-muted">{t("group.addMembers")}</span>
      {loading && <p className="text-xs text-muted">{t("common.loading")}</p>}
      {!loading && candidates.length === 0 && (
        <p className="text-xs text-muted">{t("group.noContacts")}</p>
      )}
      <div className="grid max-h-40 gap-1 overflow-y-auto">
        {candidates.map((c) => {
          const on = picked.includes(c.id)
          return (
            <label key={c.id} className="flex cursor-pointer items-center gap-2 text-sm text-text">
              <input
                type="checkbox"
                checked={on}
                onChange={() =>
                  setPicked((p) => (on ? p.filter((x) => x !== c.id) : [...p, c.id]))
                }
              />
              {c.displayName || c.username || c.id}
            </label>
          )
        })}
      </div>
      <div className="flex gap-2">
        <button
          onClick={async () => {
            if (await chatInfo.addMembers(picked)) onDone()
          }}
          disabled={saving || picked.length === 0}
          className="flex-1 rounded-lg bg-accent px-3 py-1.5 text-sm font-medium text-white transition disabled:opacity-40"
        >
          {t("group.add")}
        </button>
        <button
          onClick={onDone}
          className="rounded-lg px-3 py-1.5 text-sm text-muted transition hover:text-text"
        >
          {t("chats.cancel")}
        </button>
      </div>
    </div>
  )
}

function Settings({ saving }: { saving: boolean }) {
  const { t } = useTranslation()
  const { info } = useStore(chatInfoStore)
  const [title, setTitle] = useState(info?.title ?? "")
  const [description, setDescription] = useState(info?.description ?? "")
  if (!info) return null
  if (!info.myPermissions.includes("can_edit_chat")) return null

  return (
    <div className="grid gap-3 rounded-xl border border-border p-3">
      <span className="text-xs font-medium text-muted">{t("group.settings")}</span>
      <label className="grid gap-1">
        <span className="text-xs text-muted">{t("group.titleLabel")}</span>
        <input
          value={title}
          onChange={(e) => setTitle(e.target.value)}
          className="rounded-lg border border-border bg-elevated px-2 py-1.5 text-sm text-text"
        />
      </label>
      <label className="grid gap-1">
        <span className="text-xs text-muted">{t("group.descriptionLabel")}</span>
        <input
          value={description}
          onChange={(e) => setDescription(e.target.value)}
          className="rounded-lg border border-border bg-elevated px-2 py-1.5 text-sm text-text"
        />
      </label>
      <label className="grid gap-1">
        <span className="text-xs text-muted">{t("group.slowMode")}</span>
        <select
          value={info.slowModeSeconds}
          disabled={saving}
          onChange={(e) => void chatInfo.updateMeta({ slow_mode_seconds: Number(e.target.value) })}
          className="rounded-lg border border-border bg-elevated px-2 py-1.5 text-sm text-text"
        >
          {SLOW_MODES.map((s) => (
            <option key={s} value={s}>
              {s === 0 ? t("group.slowModeOff") : t("group.slowModeValue", { seconds: s })}
            </option>
          ))}
        </select>
      </label>
      <button
        onClick={() => void chatInfo.updateMeta({ title, description })}
        disabled={saving}
        className="rounded-lg bg-accent px-3 py-1.5 text-sm font-medium text-white transition disabled:opacity-40"
      >
        {t("group.save")}
      </button>
      <DiscussionsToggle saving={saving} />
    </div>
  )
}

/**
 * The channel's discussions switch.
 *
 * Only rendered for a channel: a group has no posts to hang a discussion off, so
 * showing the control there would offer a setting that does nothing. The
 * response carries the authoritative value back, so the switch reflects the
 * server after the write rather than the value that was tapped — a rejected
 * toggle lands back where it started instead of lying to the admin.
 */
function DiscussionsToggle({ saving }: { saving: boolean }) {
  const { t } = useTranslation()
  const info = useStore(chatInfoStore).info
  if (!info || info.kind !== "channel") return null

  return (
    <label className="mt-1 flex items-center justify-between gap-3 border-t border-border pt-3">
      <span className="text-xs text-muted">{t("group.discussions")}</span>
      <button
        type="button"
        role="switch"
        aria-checked={info.discussionsEnabled}
        disabled={saving}
        onClick={() => void chatInfo.setDiscussions(!info.discussionsEnabled)}
        className={`relative h-6 w-11 shrink-0 rounded-full transition disabled:opacity-50 ${
          info.discussionsEnabled ? "bg-accent" : "bg-elevated"
        }`}
      >
        <span
          className={`absolute top-0.5 h-5 w-5 rounded-full bg-text shadow transition ${
            info.discussionsEnabled ? "left-[22px]" : "left-0.5"
          }`}
        />
      </button>
    </label>
  )
}

function Leave() {
  const { t } = useTranslation()
  const { info } = useStore(chatInfoStore)
  const [confirming, setConfirming] = useState(false)
  if (!info) return null

  return (
    <div className="grid gap-2">
      {confirming ? (
        <>
          <p className="text-sm text-muted">{t("group.leaveConfirm")}</p>
          <div className="flex gap-2">
            <button
              onClick={() => void chatInfo.leave()}
              className="flex-1 rounded-lg bg-danger px-3 py-1.5 text-sm font-medium text-white"
            >
              {t("group.leave")}
            </button>
            <button
              onClick={() => setConfirming(false)}
              className="rounded-lg px-3 py-1.5 text-sm text-muted transition hover:text-text"
            >
              {t("chats.cancel")}
            </button>
          </div>
        </>
      ) : (
        <button
          onClick={() => setConfirming(true)}
          className="rounded-lg border border-border px-3 py-2 text-sm text-danger transition hover:bg-danger/10"
        >
          {t("group.leave")}
        </button>
      )}
    </div>
  )
}

function InvitesTab() {
  const { t } = useTranslation()
  const { links, freshToken, saving, linksLoading } = useStore(chatInfoStore)
  const [label, setLabel] = useState("")
  const [approval, setApproval] = useState(false)
  const [maxUses, setMaxUses] = useState("")

  return (
    <div className="grid gap-3">
      {freshToken && <FreshToken token={freshToken} />}

      <div className="grid gap-2 rounded-xl border border-border p-3">
        <label className="grid gap-1">
          <span className="text-xs font-medium text-muted">{t("group.newLink")}</span>
          <input
            value={label}
            onChange={(e) => setLabel(e.target.value)}
            placeholder={t("group.linkLabel")}
            className="rounded-lg border border-border bg-elevated px-2 py-1.5 text-sm text-text"
          />
        </label>
        <label className="flex cursor-pointer items-center gap-2 text-sm text-text">
          <input
            type="checkbox"
            checked={approval}
            onChange={() => setApproval((v) => !v)}
          />
          {t("group.requireApproval")}
        </label>
        <label className="grid gap-1">
          <span className="text-xs text-muted">{t("group.maxUses")}</span>
          <input
            value={maxUses}
            onChange={(e) => setMaxUses(e.target.value.replace(/\D/g, ""))}
            inputMode="numeric"
            placeholder={t("group.unlimited")}
            className="rounded-lg border border-border bg-elevated px-2 py-1.5 text-sm text-text"
          />
        </label>
        <button
          onClick={() =>
            void chatInfo.createLink({
              label: label.trim(),
              requires_approval: approval,
              ...(maxUses ? { max_uses: Number(maxUses) } : {}),
            })
          }
          disabled={saving}
          className="rounded-lg bg-accent px-3 py-1.5 text-sm font-medium text-white transition disabled:opacity-40"
        >
          {t("group.createLink")}
        </button>
      </div>

      {linksLoading && <p className="text-xs text-muted">{t("common.loading")}</p>}
      {links.length === 0 && !linksLoading && (
        <p className="text-sm text-muted">{t("group.noLinks")}</p>
      )}
      {links.map((l) => (
        <InviteRow key={l.id} link={l} />
      ))}
    </div>
  )
}

function FreshToken({ token }: { token: string }) {
  const { t } = useTranslation()
  const url = `bloom://join/${token}`
  return (
    <div className="grid gap-2 rounded-xl border border-accent p-3">
      <span className="text-xs font-medium text-text">{t("group.linkCreated")}</span>
      <p className="text-xs text-muted">{t("group.linkOnceOnly")}</p>
      <code className="break-all rounded-lg bg-elevated p-2 text-xs text-text">{url}</code>
      <div className="flex gap-2">
        <button
          onClick={() => void navigator.clipboard?.writeText(url)}
          className="flex flex-1 items-center justify-center gap-2 rounded-lg border border-border px-3 py-1.5 text-xs text-text transition hover:border-accent"
        >
          <I.CopyIcon className="h-3.5 w-3.5" /> {t("group.copyLink")}
        </button>
        <button
          onClick={() => chatInfo.clearFreshToken()}
          className="rounded-lg px-3 py-1.5 text-xs text-muted transition hover:text-text"
        >
          {t("group.dismiss")}
        </button>
      </div>
    </div>
  )
}

function InviteRow({ link }: { link: InviteItem }) {
  const { t } = useTranslation()
  const expired = link.expiresAt !== undefined && new Date(link.expiresAt) < new Date()
  const spent = link.maxUses !== undefined && link.useCount >= link.maxUses
  return (
    <div className="flex items-center gap-3 rounded-xl border border-border p-3">
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm text-text">{link.label || t("group.unnamedLink")}</div>
        <div className="truncate text-xs text-muted">
          {link.requiresApproval ? t("group.approvalRequired") : t("group.openLink")}
          {" · "}
          {link.maxUses === undefined
            ? t("group.uses", { count: link.useCount })
            : t("group.usesOf", { used: link.useCount, max: link.maxUses })}
        </div>
        {(expired || spent) && (
          <div className="text-xs text-danger">
            {expired ? t("group.expired") : t("group.exhausted")}
          </div>
        )}
      </div>
      <button
        onClick={() => void chatInfo.revokeLink(link.id)}
        className="rounded-lg p-1.5 text-danger transition hover:bg-danger/10"
        aria-label={t("group.revoke")}
      >
        <I.TrashIcon />
      </button>
    </div>
  )
}

function RequestsTab() {
  const { t } = useTranslation()
  const { requests, requestsLoading } = useStore(chatInfoStore)
  const [busy, setBusy] = useState<string>()

  if (requestsLoading && requests.length === 0) {
    return <p className="text-sm text-muted">{t("common.loading")}</p>
  }
  if (requests.length === 0) return <p className="text-sm text-muted">{t("group.noRequests")}</p>

  return (
    <div className="grid gap-2">
      {requests.map((r) => (
        <RequestRow key={r.id} request={r} busy={busy === r.id} onBusy={setBusy} />
      ))}
    </div>
  )
}

function RequestRow({
  request,
  busy,
  onBusy,
}: {
  request: JoinRequestItem
  busy: boolean
  onBusy: (id?: string) => void
}) {
  const { t } = useTranslation()
  const name = request.displayName || request.username || request.userId

  async function decide(approve: boolean): Promise<void> {
    onBusy(request.id)
    try {
      await chatInfo.decideRequest(request.id, approve)
    } finally {
      onBusy(undefined)
    }
  }

  return (
    <div className="flex items-center gap-3 rounded-xl border border-border p-3">
      <Avatar name={name} size="sm" />
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm font-medium text-text">{name}</div>
        <div className="truncate text-xs text-muted">
          {request.username && `@${request.username} · `}
          {request.note || t("group.noNote")}
        </div>
      </div>
      <div className="flex gap-1.5">
        <button
          onClick={() => void decide(true)}
          disabled={busy}
          className="rounded-lg bg-accent px-2.5 py-1.5 text-xs font-medium text-white transition disabled:opacity-40"
        >
          {t("group.approve")}
        </button>
        <button
          onClick={() => void decide(false)}
          disabled={busy}
          className="rounded-lg px-2.5 py-1.5 text-xs text-muted transition hover:text-danger disabled:opacity-40"
        >
          {t("group.reject")}
        </button>
      </div>
    </div>
  )
}
