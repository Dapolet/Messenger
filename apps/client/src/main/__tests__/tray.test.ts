import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { calls, resetElectron } from "../../test/electron"
import { createTray, disposeTray, setUnreadCount } from "../tray"

// tray.ts draws the menu bar dot in code and mirrors unread onto the dock. Two
// things worth pinning: the bitmap really is premultiplied BGRA (a wrong channel
// order shows up as a muddy ring, not an error), and the count is clamped and
// rounded before it reaches the OS, since it arrives over IPC from the renderer.
//
// tray.ts keeps module-level state, so the module is loaded once for the file and
// each test drives the state it needs rather than reloading (reloading would
// orphan the electron fake this file asserts on).

// noUncheckedIndexedAccess makes every index access `T | undefined`. These
// helpers turn a missing record into a clear message instead of a type error, so
// a broken expectation reports what it looked for.
function bitmap(): { buffer: Buffer; options: unknown } {
  const b = calls.bitmaps[0]
  if (!b) throw new Error("no tray icon was drawn")
  return b
}

function menu(): Array<Record<string, unknown>> {
  const m = calls.menuTemplates.at(-1)
  if (!m) throw new Error("no tray menu was built")
  return m as Array<Record<string, unknown>>
}

/** A menu row by index, failing loudly if the template is shorter than expected. */
function row(index: number): Record<string, unknown> {
  const r = menu()[index]
  if (!r) throw new Error(`no menu row at ${index}`)
  return r
}

function label(index: number): unknown {
  return row(index).label
}

function click(index: number): void {
  const fn = row(index).click
  if (typeof fn !== "function") throw new Error(`menu row ${index} has no click handler`)
  ;(fn as () => void)()
}

/** The alpha byte of the pixel at linear index `i` (i.e. pixel i/4). */
function alphaAt(buffer: Buffer, i: number): number {
  return buffer[i] ?? -1
}

function tip(): string {
  return calls.trayToolTips.at(-1) ?? ""
}

function badge(): string {
  return calls.dockBadges.at(-1) ?? ""
}

let shown = 0

beforeEach(() => {
  // tray.ts keeps `unread` in module state, and setUnreadCount returns early when
  // the value has not changed — so a leftover count from the previous test would
  // make this one's first call a no-op and record nothing. Driving the count to 0
  // through the clamp (-1 rounds and clamps to 0) normalises it, then
  // resetElectron() empties the recordings, leaving unread === 0 and a clean slate.
  setUnreadCount(-1)
  resetElectron()
  shown = 0
})

afterEach(() => {
  disposeTray()
  resetElectron()
})

/**
 * Creates a tray with a fresh show-callback, so a test can drive "Show Bloom"
 * and count the invocations.
 */
function create(): void {
  shown = 0
  expect(createTray(() => {
    shown++
  })).not.toBeNull()
}

describe("the tray dot", () => {
  // A base64 blob pasted into a source file cannot be reviewed in a diff, so the
  // icon is generated. That makes the pixel format a correctness question rather
  // than an asset question.
  it("hands Tray a 44x44 bitmap at 2x", () => {
    create()

    expect(calls.bitmaps).toHaveLength(1)
    const { buffer, options } = bitmap()
    expect(buffer.length).toBe(44 * 44 * 4)
    expect(options).toEqual({ width: 44, height: 44, scaleFactor: 2 })
  })

  it("stores premultiplied BGRA", () => {
    // Electron's createFromBitmap reads BGRA. Getting the order wrong does not
    // throw; it silently renders the accent's red and blue channels swapped,
    // which is most visible as a dark fringe on the antialiased edge.
    create()
    const { buffer } = bitmap()
    const at = (x: number, y: number) => {
      const i = (y * 44 + x) * 4
      return {
        b: buffer[i],
        g: buffer[i + 1],
        r: buffer[i + 2],
        a: buffer[i + 3],
      }
    }

    // Dead centre is fully covered, so the colour is unpremultiplied: the app's
    // pink, #e8558f.
    const centre = at(22, 22)
    expect(centre).toEqual({ b: 0x8f, g: 0x55, r: 0xe8, a: 255 })
  })

  it("leaves the corners fully transparent", () => {
    create()
    const { buffer } = bitmap()

    for (const [x, y] of [[0, 0], [43, 0], [0, 43], [43, 43]] as const) {
      expect(alphaAt(buffer, (y * 44 + x) * 4 + 3)).toBe(0)
    }
  })

  it("premultiplies the colour by alpha, so no edge pixel is brighter than its alpha allows", () => {
    // The check that catches the dark-fringe bug directly: for every pixel, the
    // stored colour must never exceed the alpha, because an unpremultiplied
    // channel is interpreted as a brighter colour than intended.
    create()
    const { buffer } = bitmap()

    for (let i = 0; i < buffer.length; i += 4) {
      const b = buffer[i] ?? -1
      const g = buffer[i + 1] ?? -1
      const r = buffer[i + 2] ?? -1
      const a = alphaAt(buffer, i + 3)
      if (a === 0) {
        expect({ b, g, r }).toEqual({ b: 0, g: 0, r: 0 })
        continue
      }
      expect(b).toBeLessThanOrEqual(a)
      expect(g).toBeLessThanOrEqual(a)
      expect(r).toBeLessThanOrEqual(a)
    }
  })

  it("antialiases the edge instead of drawing a hard circle", () => {
    // 4x4 supersampling means the ring of pixels around the circle has
    // intermediate alpha. A hard-edged circle at 44px is visibly jagged against
    // the menu bar, and macOS does not smooth the boundary for us.
    create()
    const { buffer } = bitmap()

    // Each alpha is round(hits * 255 / 16) for some hits in 0..16, so it must be
    // one of exactly 17 values. Anything else would mean the coverage fraction is
    // not being quantised to the subgrid.
    const reachable = new Set(
      Array.from({ length: 17 }, (_, hits) => Math.round((hits / 16) * 255)),
    )

    const partial: number[] = []
    for (let i = 3; i < buffer.length; i += 4) {
      const a = alphaAt(buffer, i)
      if (a > 0 && a < 255) partial.push(a)
    }

    // A real antialiased circle needs a ring of intermediate values, and needs
    // more than one of them to be a ramp rather than a single hard step.
    expect(new Set(partial).size).toBeGreaterThan(3)
    for (const a of partial) expect(reachable.has(a)).toBe(true)
  })

  it("covers about 43% of the icon box", () => {
    create()
    const { buffer } = bitmap()

    let covered = 0
    for (let i = 3; i < buffer.length; i += 4) if (alphaAt(buffer, i) > 0) covered++

    const ratio = covered / (44 * 44)
    // pi * 0.37^2 = 0.43. The bounds are loose because supersampling counts
    // partially covered pixels as covered.
    expect(ratio).toBeGreaterThan(0.40)
    expect(ratio).toBeLessThan(0.47)
  })
})

describe("createTray", () => {
  it("returns a tray", () => {
    expect(createTray(() => {})).not.toBeNull()
    expect(calls.trayCreated).toBe(1)
  })

  it("builds the menu immediately", () => {
    // Otherwise the icon appears with no menu and the first right-click shows
    // nothing until some other event triggers a rebuild.
    createTray(() => {})

    expect(calls.trayMenus).toHaveLength(1)
  })

  it("returns null and survives when the tray cannot be created", () => {
    // A tray can genuinely fail to construct (no menu bar available on some
    // Linux desktops). That must not stop the app from starting.
    calls.trayShouldFail = true

    expect(createTray(() => {})).toBeNull()
    expect(calls.trayCreated).toBe(0)
  })

  it("does not throw when the unread count changes with no tray", () => {
    calls.trayShouldFail = true
    createTray(() => {})

    expect(() => setUnreadCount(4)).not.toThrow()
  })
})

describe("the tray menu", () => {
  it("shows the unread count and wires up Show and Quit", () => {
    setUnreadCount(7)
    create()

    expect(row(0)).toMatchObject({ label: "7 unread messages", enabled: false })
    expect(row(2)).toMatchObject({ label: "Show Bloom" })
    expect(row(4)).toMatchObject({ label: "Quit" })
  })

  it("invokes the window callback from Show Bloom", () => {
    setUnreadCount(1)
    create()

    click(2)
    expect(shown).toBe(1)
  })

  it("quits the app from Quit", () => {
    create()

    click(4)
    expect(calls.quitCalls).toBe(1)
  })

  it("separates the status row from the actions", () => {
    // A disabled status row directly above a separator reads as a heading
    // rather than a clickable item, which is the intent.
    create()

    expect(row(1)).toEqual({ type: "separator" })
    expect(row(3)).toEqual({ type: "separator" })
  })
})

describe("setUnreadCount", () => {
  it("puts the count in the tooltip", () => {
    create()
    setUnreadCount(5)
    expect(tip()).toBe("Bloom — 5 unread")
  })

  it("drops the count from the tooltip at zero", () => {
    create()
    setUnreadCount(5)
    setUnreadCount(0)
    expect(tip()).toBe("Bloom")
  })

  it("uses the singular for exactly one", () => {
    create()
    setUnreadCount(1)
    expect(label(0)).toBe("1 unread message")
  })

  it("uses the plural for zero and for many", () => {
    create()
    setUnreadCount(0)
    expect(label(0)).toBe("No unread messages")

    setUnreadCount(2)
    expect(label(0)).toBe("2 unread messages")
  })

  it("rounds a fractional count", () => {
    // The count reaches here from a renderer division or an animation frame, so
    // 4.6 unread messages would otherwise be a new branch in the plural check.
    create()
    setUnreadCount(4.6)
    expect(label(0)).toBe("5 unread messages")
  })

  it("clamps a negative count to zero", () => {
    // A renderer bug that goes negative should read as "nothing unread", not
    // "Bloom — -1 unread".
    create()
    setUnreadCount(-3)
    expect(tip()).toBe("Bloom")
  })

  it("does nothing when the count has not changed", () => {
    // The renderer pushes on every change event, which can repeat the same
    // total; rebuilding the menu each time is wasted work on the main thread.
    setUnreadCount(9)
    create()
    const menusBefore = calls.trayMenus.length

    setUnreadCount(9)
    expect(calls.trayMenus.length).toBe(menusBefore)
  })

  it("rebuilds when the count does change", () => {
    setUnreadCount(9)
    create()
    const menusBefore = calls.trayMenus.length

    setUnreadCount(10)
    expect(calls.trayMenus.length).toBe(menusBefore + 1)
  })

  it("rejects a NaN count instead of reporting zero unread", () => {
    // The old clamp was Math.max(0, Math.round(count)). Math.round(NaN) is NaN
    // and Math.max(0, NaN) is NaN, so NaN passed the clamp untouched: every
    // consumer guards on `unread > 0`, NaN > 0 is false, and the badge cleared
    // and the menu bar went back to "Bloom" -- the app looked caught up.
    //
    // A NaN total is a renderer bug (reachable from a 0/0 in a sum), and masking
    // it as "nothing unread" hides it. The count the user cannot read is the
    // count they rely on to know whether they missed something.
    create()
    setUnreadCount(7)
    expect(tip()).toBe("Bloom — 7 unread")

    expect(() => setUnreadCount(Number.NaN)).toThrow(TypeError)

    // The last good count stands rather than being replaced by a lie.
    expect(tip()).toBe("Bloom — 7 unread")
    expect(label(0)).not.toBe("No unread messages")
  })

  it("rejects the other non-finite counts too", () => {
    create()
    for (const bad of [Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY]) {
      expect(() => setUnreadCount(bad)).toThrow(TypeError)
    }
  })

  it("still caps a merely large count at the badge maximum", () => {
    // The cap is still doing its job for a finite value that is merely absurd;
    // only the non-finite cases are refused now. A renderer summing an
    // implausible number of unread messages is a different bug from one that
    // produced NaN, and the badge has a sensible answer for it.
    create()
    setUnreadCount(0)
    setUnreadCount(5000)

    expect(tip()).toBe("Bloom — 5000 unread")
    if (process.platform === "darwin") expect(badge()).toBe("99+")
  })
})

describe("the dock badge", () => {
  // Only macOS has a dock badge, and the tray menu is the fallback everywhere
  // else, so the platform guard is load-bearing rather than incidental.
  const onDarwin = process.platform === "darwin"

  it("shows the count", () => {
    if (!onDarwin) return
    setUnreadCount(3)
    create()
    expect(badge()).toBe("3")
  })

  it("clears at zero", () => {
    if (!onDarwin) return
    setUnreadCount(3)
    create()
    setUnreadCount(0)
    expect(badge()).toBe("")
  })

  it("caps at 99+ because a longer badge does not fit the icon", () => {
    if (!onDarwin) return
    setUnreadCount(250)
    create()
    expect(badge()).toBe("99+")
  })

  it("shows 99+ but not 100, so the cap is a real threshold", () => {
    if (!onDarwin) return
    setUnreadCount(99)
    create()
    expect(badge()).toBe("99")

    setUnreadCount(100)
    expect(badge()).toBe("99+")
  })
})

describe("disposeTray", () => {
  it("destroys the tray", () => {
    const created = createTray(() => {})
    expect(created).not.toBeNull()

    disposeTray()
    expect(calls.trayDestroyed).toBe(1)
  })

  it("is safe to call with no tray", () => {
    // Called on quit, and on macOS the tray may already be gone if the user
    // dragged it out of the menu bar.
    expect(() => disposeTray()).not.toThrow()
  })

  it("is idempotent", () => {
    createTray(() => {})
    disposeTray()
    disposeTray()

    expect(calls.trayDestroyed).toBe(1)
  })
})
