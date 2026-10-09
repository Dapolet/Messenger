import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { DeepLinkPayload } from "../../preload/api"
import type { User } from "@bloom/shared"
import * as api from "./api"
import * as desktop from "./desktop"
import * as push from "./push"
import * as realtime from "./realtime"
import { chats, chatsStore, folders, session, sessionStore, useStore } from "./stores"
import { useMediaQuery, WIDE_QUERY } from "./hooks"
import { ChatList } from "./ui/ChatList"
import { ContactsView } from "./ui/Contacts"
import { Conversation } from "./ui/Conversation"
import { GroupInfoPanel } from "./ui/GroupInfo"
import { JoinNotice } from "./ui/JoinNotice"
import { Login } from "./ui/Login"
import { ProfileModal } from "./ui/Profile"
import { SettingsView } from "./ui/Settings"
import { Switcher } from "./ui/Switcher"
import { SakuraLogo } from "./ui/icons"

/**
 * Whether the docked group panel belongs on screen right now.
 *
 * Exported to be tested directly. Every term is load-bearing and they are not
 * obvious from the call site:
 *
 *  - `wide`: on a phone the same panel is a modal the conversation renders, so
 *    mounting it here too would give the phone a column it has no room for.
 *  - `conversationOpen`: leaving to settings or contacts must take the pane with
 *    it. It is not keyed on `activeId` alone, which is still set while the user
 *    is elsewhere in the shell.
 *  - `chatId === activeId`: the panel's contents come from one global store, so
 *    a pane that outlived a chat switch shows the previous group's members and
 *    invite links under the new group's name. This term is what prevents that
 *    during the frame *before* the reset effect runs, since effects run after
 *    paint.
 */
export function shouldMountInfoPane({
  wide,
  conversationOpen,
  infoOpen,
  chatId,
  activeId,
}: {
  wide: boolean
  conversationOpen: boolean
  infoOpen: boolean
  chatId: string | undefined
  activeId: string | undefined
}): boolean {
  return wide && conversationOpen && infoOpen && !!chatId && chatId === activeId
}

export function App() {
  const { t } = useTranslation()
  const { phase, user } = useStore(sessionStore)

  useEffect(() => {
    void session.restore()
  }, [])

  const ready = phase === "ready" && !!user

  useEffect(() => {
    if (!ready) {
      realtime.stopRealtime()
      return
    }
    chats.load().then(() => realtime.subscribePeerPresence())
    void folders.load()
    realtime.startRealtime()
  }, [ready])

  useEffect(() => () => realtime.stopRealtime(), [])

  // Keep one subscriber across login/loading so cold-start links survive until
  // the signed-in shell can consume them.
  useEffect(() => desktop.onDeepLink((link) => {
    if (dispatchDeepLink) dispatchDeepLink(link)
    else {
      pendingDeepLinks.push(link)
      if (pendingDeepLinks.length > 32) pendingDeepLinks.shift()
    }
  }), [])

  if (phase === "unavailable") {
    return <div className="flex h-dvh flex-col items-center justify-center gap-4 bg-bg text-text">
      <p>{t("app.connectionUnavailable")}</p>
      <button onClick={() => { sessionStore.set({ phase: "loading" }); void session.restore() }}>{t("app.retry")}</button>
    </div>
  }
  if (phase === "loading") {
    return (
      <div className="flex h-dvh items-center justify-center bg-bg text-muted">
        <p className="text-body">{t("app.starting")}</p>
      </div>
    )
  }
  if (phase === "anon") {
    return <Login onDone={() => undefined} />
  }
  return <Shell key={user!.id} user={user!} />
}

type MainView = "chat" | "contacts" | "settings"

/**
 * A `bloom://join/...` link can arrive before there is a session: the main
 * process holds no credentials, so it can only focus the window. The token waits
 * here until sign-in produces one, instead of being dropped on the floor — a
 * link clicked in a mail client and then a deliberate sign-in is the normal path.
 */
let pendingDeepLinks: DeepLinkPayload[] = []
let dispatchDeepLink: ((link: DeepLinkPayload) => void) | undefined

function Shell({ user }: { user: User }) {
  const { t } = useTranslation()
  const [activeId, setActiveId] = useState<string>()
  const [view, setView] = useState<MainView>("chat")
  const [profilePeer, setProfilePeer] = useState<User>()
  const [focusToken, setFocusToken] = useState(0)
  const [switcherOpen, setSwitcherOpen] = useState(false)
  const [notice, setNotice] = useState<{ kind: "ok" | "info" | "err"; text: string }>()
  const chatStore = useStore(chatsStore)
  const active = chatStore.items.find((i) => i.id === activeId)
  // The phone layout is a single pane: the list, or an open chat, or the
  // settings/contacts/settings views — never two at once. `WIDE_QUERY` is the
  // `md` Tailwind breakpoint the desktop shell keys off, so the two-pane layout
  // and this mode agree with the rest of the app.
  const wide = useMediaQuery(WIDE_QUERY)
  const conversationOpen = view === "chat" && !!active
  // Any pane (chat, contacts or settings) claims the whole phone screen; only
  // the bare chat list shares it with nothing next to it.
  const paneOpen = conversationOpen || view !== "chat"
  // Which group the docked admin panel belongs to. It lives here rather than in
  // Conversation because on desktop the panel is a sibling column, not something
  // mounted inside the conversation — and because a panel that outlived its
  // conversation would keep showing the previous group's members and invites.
  const [infoOpen, setInfoOpen] = useState(false)
  const [infoChatId, setInfoChatId] = useState<string | undefined>(undefined)
  // Closing is also the reset: dropping the id is what stops the panel from
  // reappearing on the next render with stale contents.
  const closeInfo = () => {
    setInfoOpen(false)
    setInfoChatId(undefined)
  }

  // Leaving the conversation closes the panel. `GroupInfoPanel` reads a single
  // global store, so leaving it mounted across a switch would show the previous
  // group's member list, invite links and join queue under the new group's name —
  // and every control in it acts on the group it was loaded for.
  //
  // The `infoChatId === active?.id` guard on the mount below is what actually
  // hides it: effects run after paint, so without the guard the frame between
  // the click and the effect showed the stale panel. This effect is what stops
  // the flag from being set again later.
  useEffect(() => {
    if (!conversationOpen) closeInfo()
  }, [conversationOpen, activeId])

  function logout(): void {
    realtime.stopRealtime()
    session.logout()
  }

  function openChat(peerId: string): void {
    setView("chat")
    setProfilePeer(undefined)
    const existing = chatStore.items.find((i) => i.peer?.id === peerId)
    if (existing) {
      setActiveId(existing.id)
      return
    }
    void chats.startDirect(peerId).then((dto) => {
      if (dto) {
        realtime.subscribePresence([peerId])
        setActiveId(dto.id)
      }
    })
  }
  // Keep a stable handle to the latest openChat for one-shot bridge effects.
  const openChatRef = useRef(openChat)
  useEffect(() => {
    openChatRef.current = openChat
  })

  // Dock/tray unread badge — the desktop main process has no state of its own.
  useEffect(() => {
    const total = chatStore.items.reduce(
      (sum, c) => (c.isArchived ? sum : sum + Number(c.unreadCount)),
      0,
    )
    desktop.setUnreadCount(total)
  }, [chatStore.items])

  // App-scoped shortcuts from the main process.
  useEffect(() => {
    return desktop.onCommand?.((cmd) => {
      switch (cmd.type) {
        case "focus-switcher":
          setSwitcherOpen((v) => !v)
          break
        case "search":
          setSwitcherOpen(false)
          setFocusToken((t) => t + 1)
          break
        case "nav": {
          setView("chat")
          setSwitcherOpen(false)
          setActiveId((curId) => {
            const items = chatsStore.get().items.filter((c) => !c.isArchived)
            if (items.length === 0) return curId
            const idx = curId ? items.findIndex((c) => c.id === curId) : -1
            const step = cmd.dir === "next" ? 1 : -1
            const next = items[((idx < 0 ? 0 : idx + step) + items.length) % items.length]
            return next?.id ?? curId
          })
          break
        }
        case "open-chat":
          openChatRef.current(cmd.chatId)
          break
      }
    })
  }, [])

  useEffect(() => {
    const handler = ({ chatId, joinToken }: DeepLinkPayload): void => {
      if (chatId) openChatRef.current(chatId)
      if (joinToken) void redeemJoin(joinToken)
    }
    dispatchDeepLink = handler
    const links = pendingDeepLinks
    pendingDeepLinks = []
    for (const link of links) handler(link)
    return () => { if (dispatchDeepLink === handler) dispatchDeepLink = undefined }
  }, [])

  /**
   * Follows an invite link and lands the user where it leads.
   *
   * A redeemed link may join outright, or leave a request pending when the
   * link is approval-gated. Those are genuinely different outcomes, and the
   * pending one has no chat to open yet — so it is reported rather than
   * navigated to, and the request list is where the user can watch it.
   */
  async function redeemJoin(token: string): Promise<void> {
    try {
      const res = await api.redeemInvite(token)
      if (res.alreadyMember) {
        setNotice({ kind: "info", text: t("group.joinAlready") })
      }
      if (res.pending) {
        setNotice({ kind: "ok", text: t("group.joinPending") })
        return
      }
      if (res.chat) {
        // The server broadcasts to this user's other devices; upserting keeps
        // this one from waiting for that round trip before showing the chat.
        chats.upsert(res.chat)
        setView("chat")
        setProfilePeer(undefined)
        setActiveId(res.chatId)
      }
    } catch {
      // The server returns the same error for a dead link as for one the user
      // was never eligible for, so the message is deliberately non-specific.
      setNotice({ kind: "err", text: t("group.joinFailed") })
    }
  }

  useEffect(() => {
    return push.onServiceWorkerMessage((chatId) => {
      if (chatId) openChatRef.current(chatId)
    })
  }, [])

  // h-dvh, not h-screen: iOS Safari collapses the URL bar as the user scrolls,
  // and `100vh` is the height the viewport had *before* it collapsed, which
  // leaves the composer under the browser chrome.
  return (
    <div className="relative flex h-dvh w-full flex-col overflow-hidden bg-bg text-text">
      <div className="flex min-h-0 flex-1">
        {/* On phones the sidebar hides behind an open chat or a non-chat view
            but stays mounted, so a chat-selection search or filter survives a
            round trip; on desktop it is always beside the main pane. */}
        <div
          className={
            wide ? "w-72 shrink-0 border-r border-border md:w-80" : paneOpen ? "hidden" : "w-full shrink-0"
          }
        >
          <ChatList
            activeId={view === "chat" ? activeId : undefined}
            user={user}
            view={view}
            focusToken={focusToken}
            onSelect={(id) => {
              setView("chat")
              setActiveId(id)
            }}
            onNav={setView}
            onLogout={logout}
            onOpenSearch={() => setSwitcherOpen(true)}
          />
        </div>

        {view === "settings" ? (
          // `onBack` is deliberately undefined on desktop, where the chat list
          // is always visible and the arrow would have nowhere to go. On narrow
          // it is the only way out of the pane.
          <SettingsView
            user={user}
            onBack={wide ? undefined : () => setView("chat")}
            onLogout={logout}
          />
        ) : view === "contacts" ? (
          <ContactsView onBack={wide ? undefined : () => setView("chat")} onMessage={openChat} />
        ) : active ? (
          <Conversation
            key={active.id}
            chat={active}
            user={user}
            // Also resets the view, so backing out of a conversation reached
            // from Contacts lands on the chat list rather than a stale view.
            onBack={
              wide
                ? undefined
                : () => {
                    setView("chat")
                    setActiveId(undefined)
                  }
            }
            onOpenProfile={setProfilePeer}
            infoOpen={infoOpen}
            onOpenInfo={() => {
              setInfoChatId(active.id)
              setInfoOpen(true)
            }}
            onCloseInfo={closeInfo}
          />
        ) : wide ? (
          <main className="animate-fade-in flex flex-1 items-center justify-center bg-bg">
            <div className="text-center">
              <SakuraLogo className="mx-auto mb-3 h-16 w-16" />
              <p className="text-body font-medium text-text">Bloom</p>
              <p className="text-body text-muted">{t("app.pickPrompt")}</p>
            </div>
          </main>
        ) : null}

        {/* The docked admin panel, a third column beside the conversation.
            Desktop only: on a phone the same panel is a modal rendered by the
            conversation itself, and mounting it here as well would give a phone
            a column it has no room for. `infoChatId` is the group the panel was
            opened for — it is only here to key the panel, since the contents come
            from the store `openInfo` loaded. */}
        {shouldMountInfoPane({
          wide,
          conversationOpen,
          infoOpen,
          chatId: infoChatId,
          activeId: active?.id,
        }) && (
          <GroupInfoPanel key={infoChatId} onClose={closeInfo} />
        )}
      </div>

      {switcherOpen && (
        <Switcher
          onPick={(id) => {
            setView("chat")
            setProfilePeer(undefined)
            setActiveId(id)
          }}
          // A message hit opens the same chat view; the jump request the palette
          // queued is what scrolls to the message once it mounts.
          onPickMessage={(id) => {
            setView("chat")
            setProfilePeer(undefined)
            setActiveId(id)
          }}
          onClose={() => setSwitcherOpen(false)}
        />
      )}

      {profilePeer && (
        <ProfileModal peer={profilePeer} onClose={() => setProfilePeer(undefined)} onMessage={openChat} />
      )}

      {notice && <JoinNotice notice={notice} onClose={() => setNotice(undefined)} />}
    </div>
  )
}