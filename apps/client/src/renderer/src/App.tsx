import { useEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { User } from "@morse/shared"
import * as desktop from "./desktop"
import * as push from "./push"
import * as realtime from "./realtime"
import { chats, chatsStore, folders, session, sessionStore, useStore } from "./stores"
import { ChatList } from "./ui/ChatList"
import { ContactsView } from "./ui/Contacts"
import { Conversation } from "./ui/Conversation"
import { Login } from "./ui/Login"
import { ProfileModal } from "./ui/Profile"
import { SettingsView } from "./ui/Settings"
import { Switcher } from "./ui/Switcher"
import { SakuraBonsaiLogo } from "./ui/icons"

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

  if (phase === "loading") {
    return (
      <div className="flex h-screen items-center justify-center bg-bg text-muted">
        <p className="text-sm">{t("app.starting")}</p>
      </div>
    )
  }
  if (phase === "anon") {
    return <Login onDone={() => undefined} />
  }
  return <Shell key={user!.id} user={user!} />
}

type MainView = "chat" | "contacts" | "settings"

function Shell({ user }: { user: User }) {
  const { t } = useTranslation()
  const [activeId, setActiveId] = useState<string>()
  const [view, setView] = useState<MainView>("chat")
  const [profilePeer, setProfilePeer] = useState<User>()
  const [focusToken, setFocusToken] = useState(0)
  const [switcherOpen, setSwitcherOpen] = useState(false)
  const chatStore = useStore(chatsStore)
  const active = chatStore.items.find((i) => i.id === activeId)

  function logout(): void {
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

  // morse://chat/<id> deep links (single-instance + open-url).
  useEffect(() => {
    return desktop.onDeepLink?.(({ chatId }) => {
      if (chatId) openChatRef.current(chatId)
    })
  }, [])

  useEffect(() => {
    return push.onServiceWorkerMessage((chatId) => {
      if (chatId) openChatRef.current(chatId)
    })
  }, [])

  return (
    <div className="relative flex h-screen w-full overflow-hidden bg-bg text-text">
      <div className="w-72 shrink-0 border-r border-border md:w-80">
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
          onSettings={() => setView("settings")}
        />
      </div>

      {view === "settings" ? (
        <SettingsView user={user} onBack={() => setView("chat")} onLogout={logout} />
      ) : view === "contacts" ? (
        <ContactsView onBack={() => setView("chat")} onMessage={openChat} />
      ) : active ? (
        <Conversation
          key={active.id}
          chat={active}
          user={user}
          onBack={() => setActiveId(undefined)}
          onOpenProfile={setProfilePeer}
        />
      ) : (
        <main className="flex flex-1 items-center justify-center bg-bg">
          <div className="text-center">
            <SakuraBonsaiLogo className="mx-auto mb-3 h-16 w-16" />
            <p className="text-sm font-medium text-text">Bloom</p>
            <p className="text-sm text-muted">{t("app.pickPrompt")}</p>
          </div>
        </main>
      )}

      {switcherOpen && (
        <Switcher
          onPick={(id) => {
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
    </div>
  )
}