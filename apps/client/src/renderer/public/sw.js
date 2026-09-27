self.addEventListener("push", (event) => {
  let payload = {}
  try {
    payload = event.data ? event.data.json() : {}
  } catch {
    payload = {}
  }
  const title = payload.senderName || "Bloom"
  const options = {
    body: payload.preview || "New message",
    tag: payload.chatId || "bloom",
    renotify: false,
    data: { chatId: payload.chatId || null },
  }
  event.waitUntil(self.registration.showNotification(title, options))
})

self.addEventListener("notificationclick", (event) => {
  event.notification.close()
  const chatId = event.notification.data && event.notification.data.chatId
  event.waitUntil(
    (async () => {
      const windowClients = await self.clients.matchAll({
        type: "window",
        includeUncontrolled: true,
      })
      for (const client of windowClients) {
        if ("focus" in client) {
          await client.focus()
          client.postMessage({ type: "bloom:open-chat", chatId })
          return
        }
      }
      await self.clients.openWindow("/")
    })(),
  )
})
