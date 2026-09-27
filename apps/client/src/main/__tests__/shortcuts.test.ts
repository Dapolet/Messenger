import { afterEach, beforeEach, describe, expect, it } from "vitest"
import type { NavigationCommand } from "../../preload/api"
import { attachShortcuts } from "../shortcuts"

// shortcuts.ts maps raw key events onto renderer commands. The two things that
// matter: the right chord produces exactly one command, and nothing else
// produces anything at all. A shortcut that fires on the wrong chord steals
// focus mid-sentence; one that does not preventDefault also lets the character
// reach the renderer as text, so ⌘K would both open the switcher and type a "k".

type Input = {
  type: string
  key: string
  meta?: boolean
  control?: boolean
  shift?: boolean
  alt?: boolean
  isAutoRepeat?: boolean
  isComposing?: boolean
}

function fakeWindow(): {
  win: Parameters<typeof attachShortcuts>[0]
  sent: NavigationCommand[]
  preventDefaultCalls: number
  press: (input: Input) => void
} {
  const sent: NavigationCommand[] = []
  let preventDefaultCalls = 0
  let handler: ((event: unknown, input: Input) => void) | undefined

  const win = {
    webContents: {
      on(event: string, cb: (event: unknown, input: Input) => void) {
        if (event === "before-input-event") handler = cb
      },
      send(channel: string, payload: NavigationCommand) {
        if (channel === "bloom:command") sent.push(payload)
      },
    },
  } as unknown as Parameters<typeof attachShortcuts>[0]

  return {
    win,
    sent,
    get preventDefaultCalls() {
      return preventDefaultCalls
    },
    press(input: Input) {
      const event = {
        preventDefault() {
          preventDefaultCalls++
        },
      }
      handler?.(event, input)
    },
  }
}

let platform: string
beforeEach(() => {
  platform = process.platform
  // The cases below are written in ⌘ terms, which only work out on a Mac, so
  // the suite pins the platform rather than inheriting the runner's. Without
  // this the whole file passes on a laptop and fails on Linux CI, where
  // shortcuts.ts reads input.control instead of input.meta. The platform cases
  // further down override this with asPlatform().
  asPlatform("darwin")
})
afterEach(() => {
  Object.defineProperty(process, "platform", { value: platform, configurable: true })
})

function asPlatform(name: string): void {
  Object.defineProperty(process, "platform", { value: name, configurable: true })
}

describe("attachShortcuts", () => {
  it("maps the switcher chord to focus-switcher", () => {
    const w = fakeWindow()
    attachShortcuts(w.win)
    w.press({ type: "keyDown", key: "k", meta: true })

    expect(w.sent).toEqual([{ type: "focus-switcher" }])
    expect(w.preventDefaultCalls).toBe(1)
  })

  it("maps the search chord to search", () => {
    const w = fakeWindow()
    attachShortcuts(w.win)
    w.press({ type: "keyDown", key: "f", meta: true })

    expect(w.sent).toEqual([{ type: "search" }])
  })

  it("is case-insensitive about the letter", () => {
    // ⌘⇧K is a different chord, but ⌘K with caps lock on still arrives as "K",
    // and treating that as unknown would make the switcher feel broken.
    const w = fakeWindow()
    attachShortcuts(w.win)
    w.press({ type: "keyDown", key: "K", meta: true })

    expect(w.sent).toEqual([{ type: "focus-switcher" }])
  })

  it("maps alt+arrow to chat navigation", () => {
    const w = fakeWindow()
    attachShortcuts(w.win)
    w.press({ type: "keyDown", key: "ArrowUp", alt: true })
    w.press({ type: "keyDown", key: "ArrowDown", alt: true })

    expect(w.sent).toEqual([
      { type: "nav", dir: "prev" },
      { type: "nav", dir: "next" },
    ])
    // Arrow keys scroll; the default has to be suppressed or the conversation
    // jumps as well as changing chat.
    expect(w.preventDefaultCalls).toBe(2)
  })

  it("registers on before-input-event so it only fires while the window is focused", () => {
    // The alternative — a global shortcut — would steal the chord from every
    // other app on the machine while Bloom sat in the background.
    const w = fakeWindow()
    attachShortcuts(w.win)
    // A window with no handler at all would make press() a no-op, so reaching
    // the assertions above at all proves the channel was subscribed to.
    w.press({ type: "keyDown", key: "k", meta: true })
    expect(w.sent).toHaveLength(1)
  })
})

describe("attachShortcuts ignores everything else", () => {
  // The failure mode being guarded is a shortcut that fires when it should not:
  // an auto-repeat would fire the switcher on every key-repeat tick, and an IME
  // composition would steal keys mid-word in a non-Latin keyboard layout.
  const ignored: Array<[string, Input]> = [
    ["keyUp of the switcher chord", { type: "keyUp", key: "k", meta: true }],
    ["an auto-repeated k", { type: "keyDown", key: "k", meta: true, isAutoRepeat: true }],
    ["a k held down", { type: "keyDown", key: "k", meta: true, isAutoRepeat: true, isComposing: true }],
    ["k with no modifier", { type: "keyDown", key: "k" }],
    ["shift+cmd+k", { type: "keyDown", key: "k", meta: true, shift: true }],
    ["alt+cmd+k", { type: "keyDown", key: "k", meta: true, alt: true }],
    ["shift+alt+arrow", { type: "keyDown", key: "ArrowUp", alt: true, shift: true }],
    ["ctrl+alt+arrow", { type: "keyDown", key: "ArrowUp", alt: true, control: true }],
    ["cmd+alt+arrow", { type: "keyDown", key: "ArrowUp", alt: true, meta: true }],
    ["alt with an unrelated key", { type: "keyDown", key: "x", alt: true }],
    ["alt+shift+k", { type: "keyDown", key: "k", alt: true, shift: true }],
    ["cmd+j", { type: "keyDown", key: "j", meta: true }],
  ]

  for (const [name, input] of ignored) {
    it(`ignores ${name}`, () => {
      const w = fakeWindow()
      attachShortcuts(w.win)
      w.press(input)

      expect(w.sent).toEqual([])
      // And crucially the default is not suppressed, so the key still reaches
      // the renderer normally.
      expect(w.preventDefaultCalls).toBe(0)
    })
  }
})

describe("attachShortcuts across platforms", () => {
  it("uses the meta key on macOS", () => {
    asPlatform("darwin")
    const w = fakeWindow()
    attachShortcuts(w.win)

    w.press({ type: "keyDown", key: "k", meta: true })
    w.press({ type: "keyDown", key: "k", control: true })

    // Cmd works, Ctrl does not — on macOS Ctrl+K is a readline binding that
    // should keep working elsewhere in the UI.
    expect(w.sent).toEqual([{ type: "focus-switcher" }])
  })

  it("uses the control key on Windows and Linux", () => {
    const w = fakeWindow()
    for (const name of ["win32", "linux"]) {
      asPlatform(name)
      attachShortcuts(w.win)
      w.press({ type: "keyDown", key: "f", control: true })
      w.press({ type: "keyDown", key: "f", meta: true })
    }
    // Ctrl+F fires on both platforms; the meta press fires on neither.
    expect(w.sent).toEqual([
      { type: "search" },
      { type: "search" },
    ])
  })

  it("maps alt+arrow identically on every platform", () => {
    const w = fakeWindow()
    for (const name of ["darwin", "win32", "linux"]) {
      asPlatform(name)
      attachShortcuts(w.win)
      w.press({ type: "keyDown", key: "ArrowDown", alt: true })
    }
    expect(w.sent).toEqual([
      { type: "nav", dir: "next" },
      { type: "nav", dir: "next" },
      { type: "nav", dir: "next" },
    ])
  })
})
