import { useEffect, useState } from "react"
import type { User } from "@morse/shared"
import * as realtime from "./realtime"
import { chats, chatsStore, session, sessionStore, useStore } from "./stores"
import { ChatList } from "./ui/ChatList"
import { Conversation } from "./ui/Conversation"
import { Login } from "./ui/Login"
import { SettingsModal } from "./ui/Settings"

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
    void chats.load()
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

function Shell({ user }: { user: User }) {
  const [activeId, setActiveId] = useState<string>()
  const [settingsOpen, setSettingsOpen] = useState(false)
  const chatStore = useStore(chatsStore)
  const active = chatStore.items.find((i) => i.id === activeId)

  function logout(): void {
    session.logout()
  }

  return (
    <div className="relative flex h-screen w-full overflow-hidden bg-bg text-text">
      <div className="w-72 shrink-0 border-r border-border md:w-80">
        <ChatList
          activeId={activeId}
          user={user}
          onSelect={setActiveId}
          onLogout={logout}
          onOpenSettings={() => setSettingsOpen(true)}
        />
      </div>

      {active ? (
        <Conversation
          key={active.id}
          chat={active}
          user={user}
          onBack={() => setActiveId(undefined)}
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

      {settingsOpen && (
        <SettingsModal
          user={user}
          onClose={() => setSettingsOpen(false)}
          onLogout={logout}
        />
      )}
    </div>
  )
}