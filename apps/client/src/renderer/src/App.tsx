import { useEffect, useState } from "react"
import type { User } from "@morse/shared"
import * as realtime from "./realtime"
import { chats, chatsStore, session, sessionStore, useStore } from "./stores"
import { ChatList } from "./ui/ChatList"
import { ContactsView } from "./ui/Contacts"
import { Conversation } from "./ui/Conversation"
import { Login } from "./ui/Login"
import { ProfileModal } from "./ui/Profile"
import { SettingsView } from "./ui/Settings"

export function App() {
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
    realtime.startRealtime()
  }, [ready])

  useEffect(() => () => realtime.stopRealtime(), [])

  if (phase === "loading") {
    return (
      <div className="flex h-screen items-center justify-center bg-bg text-muted">
        <p className="text-sm">Starting Morse…</p>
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
  const [activeId, setActiveId] = useState<string>()
  const [view, setView] = useState<MainView>("chat")
  const [profilePeer, setProfilePeer] = useState<User>()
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

  return (
    <div className="relative flex h-screen w-full overflow-hidden bg-bg text-text">
      <div className="w-72 shrink-0 border-r border-border md:w-80">
        <ChatList
          activeId={view === "chat" ? activeId : undefined}
          user={user}
          view={view}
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
            <div className="mx-auto mb-3 flex h-16 w-16 items-center justify-center rounded-3xl bg-panel text-3xl font-bold text-accent">
              M
            </div>
            <p className="text-sm font-medium text-text">Morse</p>
            <p className="text-sm text-muted">Pick a chat or search for someone to talk to.</p>
          </div>
        </main>
      )}

      {profilePeer && (
        <ProfileModal peer={profilePeer} onClose={() => setProfilePeer(undefined)} onMessage={openChat} />
      )}
    </div>
  )
}