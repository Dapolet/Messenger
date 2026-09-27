import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { FakeNotification, calls, resetElectron } from "../../test/electron"
import type { BloomNotificationRequest } from "../../preload/api"
import { showNotification } from "../notifications"

// notifications.ts is the OS notification surface. Two behaviours carry real
// weight: a chat must never stack a tile per message, and a reply typed into a
// native notification must reach the right conversation with the text intact.

type Sent = { channel: string; payload: unknown }

function fakeWindow(): {
  win: Parameters<typeof showNotification>[0]
  sent: Sent[]
  minimized: { value: boolean }
  restored: number
  shown: number
  focused: number
} {
  const sent: Sent[] = []
  const minimized = { value: false }
  const state = { restored: 0, shown: 0, focused: 0 }
  const win = {
    isMinimized: () => minimized.value,
    restore() {
      state.restored++
      minimized.value = false
    },
    show() {
      state.shown++
    },
    focus() {
      state.focused++
    },
    webContents: {
      send(channel: string, payload: unknown) {
        sent.push({ channel, payload })
      },
    },
  } as unknown as Parameters<typeof showNotification>[0]
  return {
    win,
    sent,
    minimized,
    // Getters, not a spread of `state`: a spread would snapshot the counters at
    // 0 and every assertion after the click would silently read zero.
    get restored() {
      return state.restored
    },
    get shown() {
      return state.shown
    },
    get focused() {
      return state.focused
    },
  }
}

// notifications.ts keeps a module-level map of tag -> live notification, and
// that map is not reachable from here. Importing the module once and giving
// every test a unique tag sidesteps the leak without a fresh module instance:
// vi.resetModules() would also hand back a *different* electron module, leaving
// the `calls` registry this file asserts on attached to the wrong copy.
const show = showNotification

let platform: string
beforeEach(() => {
  resetElectron()
  platform = process.platform
})
afterEach(() => {
  Object.defineProperty(process, "platform", { value: platform, configurable: true })
})

// A plain index access is `T | undefined` under noUncheckedIndexedAccess, and
// these assertions are about the notification that was just created, so the
// failure mode to guard is "no notification was created at all".
function nth(index: number): FakeNotification {
  const n = calls.notifications[index]
  if (!n) throw new Error(`no notification at index ${index}`)
  return n
}

function only(): FakeNotification {
  return nth(0)
}

function asPlatform(name: string): void {
  Object.defineProperty(process, "platform", { value: name, configurable: true })
}

const base: BloomNotificationRequest = { title: "Ada", body: "see you at 6", chatId: "chat-1" }

describe("showNotification", () => {
  it("shows a notification and reports success", () => {
    const w = fakeWindow()

    expect(show(w.win, base)).toBe(true)
    expect(calls.notifications).toHaveLength(1)
    expect(only().shown).toBe(1)
  })

  it("carries the title and body through", () => {
    show(fakeWindow().win, base)

    expect(only().options).toMatchObject({
      title: "Ada",
      body: "see you at 6",
    })
  })

  it("defaults a missing body to empty and silent to false", () => {
    // An undefined body would render as the literal string "undefined" on some
    // macOS versions, so the empty string is deliberate.
    show(fakeWindow().win, { title: "No body" })

    expect(only().options.body).toBe("")
    expect(only().options.silent).toBe(false)
  })

  it("honours an explicit silent flag", () => {
    show(fakeWindow().win, { ...base, silent: true })

    expect(only().options.silent).toBe(true)
  })

  it("does nothing without a window", () => {
    // The window can be closed while a push notification is in flight; a
    // notification with no way to focus the app on click is worse than none.

    expect(show(null, base)).toBe(false)
    expect(calls.notifications).toHaveLength(0)
  })

  it("does nothing when the OS does not support notifications", () => {
    FakeNotification.supported = false

    expect(show(fakeWindow().win, base)).toBe(false)
    expect(calls.notifications).toHaveLength(0)
  })
})

describe("one tile per conversation", () => {
  // The Notification Center keeps every notification it is handed. Without a
  // tag, a chat receiving fifty messages overnight leaves fifty tiles, and the
  // real message is the oldest one at the bottom.

  it("replaces the previous notification carrying the same tag", () => {
    const w = fakeWindow()

    show(w.win, { ...base, tag: "replace-a", body: "first" })
    show(w.win, { ...base, tag: "replace-a", body: "second" })
    show(w.win, { ...base, tag: "replace-a", body: "third" })

    expect(calls.notifications).toHaveLength(3)
    // The first two were closed, the newest is still open.
    expect(calls.notifications.map((n) => n.closed)).toEqual([1, 1, 0])
    expect(nth(2).shown).toBe(1)
    expect(nth(2).options.body).toBe("third")
  })

  it("keeps different conversations independent", () => {
    const w = fakeWindow()

    // Tags are unique per test because the byTag map outlives each test: reusing
    // a tag would close a previous test's leftover tile instead of this test's,
    // making the assertion below pass or fail for the wrong reason.
    show(w.win, { ...base, tag: "indep-a" })
    show(w.win, { ...base, tag: "indep-b" })
    show(w.win, { ...base, tag: "indep-a" })

    // The third call retires the *older* "indep-a" tile, leaving the newest one
    // live, and never touches the unrelated conversation.
    expect(calls.notifications.map((n) => n.closed)).toEqual([1, 0, 0])
    expect(nth(2).closed).toBe(0)
  })

  it("does not close anything for an untagged notification", () => {
    const w = fakeWindow()

    show(w.win, { ...base })
    show(w.win, { ...base })

    expect(calls.notifications.map((n) => n.closed)).toEqual([0, 0])
  })
})

describe("inline reply", () => {
  it("offers a reply box on macOS for a chat notification", () => {
    asPlatform("darwin")
    show(fakeWindow().win, base)

    expect(only().options).toMatchObject({
      hasReply: true,
      replyPlaceholder: "Reply",
    })
  })

  it("omits the reply box off macOS", () => {
    // Electron only supports hasReply on macOS; setting it elsewhere is either
    // ignored or renders a broken empty input. The same module instance serves
    // every platform here because process.platform is read per call.
    for (const name of ["win32", "linux"]) {
      asPlatform(name)
      show(fakeWindow().win, { ...base, tag: `reply-off-${name}` })

      expect(only().options.hasReply).toBeUndefined()
      expect(only().options.replyPlaceholder).toBeUndefined()
    }
  })

  it("omits the reply box when there is no chat to reply into", () => {
    // A one-way notification (a password reset, an invite) has no conversation,
    // so a reply box would collect text that has nowhere to go.
    asPlatform("darwin")
    show(fakeWindow().win, { title: "Security", body: "new sign-in" })

    expect(only().options.hasReply).toBeUndefined()
  })

  it("forwards a reply to the right conversation", () => {
    asPlatform("darwin")
    const w = fakeWindow()
    show(w.win, base)

    only().emit("reply", {}, "on my way")

    expect(w.sent).toEqual([
      { channel: "bloom:notification-reply", payload: { chatId: "chat-1", text: "on my way" } },
    ])
  })

  it("trims a reply before forwarding it", () => {
    // macOS hands over whatever was in the field, including the trailing space
    // left by a keyboard shortcut.
    asPlatform("darwin")
    const w = fakeWindow()
    show(w.win, base)

    only().emit("reply", {}, "  on my way \n")

    expect(w.sent).toEqual([
      { channel: "bloom:notification-reply", payload: { chatId: "chat-1", text: "on my way" } },
    ])
  })

  it("drops an empty or whitespace-only reply", () => {
    // The reply field is focusable and starts empty; macOS fires the event
    // anyway when the user hits return on it. Forwarding "" would send a blank
    // message into the conversation.
    asPlatform("darwin")
    const w = fakeWindow()
    show(w.win, base)

    only().emit("reply", {}, "")
    only().emit("reply", {}, "   ")
    only().emit("reply", {}, "\n\t ")

    expect(w.sent).toEqual([])
  })

  it("does not register a reply handler when there is no chat", () => {
    const w = fakeWindow()
    show(w.win, { title: "Security", body: "new sign-in" })

    // Emitting must be inert rather than throwing on a missing listener.
    expect(() => only().emit("reply", {}, "text")).not.toThrow()
    expect(w.sent).toEqual([])
  })
})

describe("clicking a notification", () => {
  it("focuses the window and opens the conversation", () => {
    const w = fakeWindow()
    show(w.win, base)

    only().emit("click")

    expect(w.sent).toEqual([
      { channel: "bloom:command", payload: { type: "open-chat", chatId: "chat-1" } },
    ])
  })

  it("restores a minimized window before showing it", () => {
    // show() on a minimized window does not bring it forward on macOS, so
    // clicking a notification would appear to do nothing.
    const w = fakeWindow()
    w.minimized.value = true
    show(w.win, base)

    only().emit("click")

    expect(w.restored).toBe(1)
    expect(w.shown).toBe(1)
    expect(w.focused).toBe(1)
  })

  it("does not call restore on a window that is already visible", () => {
    const w = fakeWindow()
    w.minimized.value = false
    show(w.win, base)

    only().emit("click")

    expect(w.restored).toBe(0)
    expect(w.shown).toBe(1)
  })

  it("does not register a click handler when there is no chat", () => {
    const w = fakeWindow()
    show(w.win, { title: "Security", body: "new sign-in" })

    only().emit("click")
    expect(w.sent).toEqual([])
  })
})
