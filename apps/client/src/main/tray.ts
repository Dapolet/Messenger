import { app, Menu, Tray, nativeImage } from "electron"

/**
 * The tray mark is the app's pink, drawn here rather than shipped as an asset.
 *
 * A base64 blob cannot be reviewed in a diff, so the colour that ships is
 * whatever colour was current when someone pasted it. Keeping the pixels in code
 * makes this a one-line change, and removes a binary from the repository.
 *
 * #e8558f is the same hue as the app's --color-accent (#f09ab8), darkened until
 * it holds at least a 3:1 contrast ratio against both a light and a dark menu
 * bar. The accent itself does not: at 2.1:1 on white it is a 16px dot that
 * nearly disappears, which is the same reason the previous amber (1.8:1) was
 * hard to see.
 */
const TRAY_PINK = { r: 0xe8, g: 0x55, b: 0x8f }

/** Built at 2x and tagged with a scale factor, so the dot stays crisp on retina. */
const TRAY_ICON_PX = 44
const TRAY_ICON_SCALE = 2

/**
 * Circle radius as a fraction of the icon box. A little under half leaves the
 * padding macOS expects around a menu bar item, and matches the coverage of the
 * icon this replaces (about 43% of the box).
 */
const TRAY_RADIUS_RATIO = 0.37

/**
 * A filled circle as raw premultiplied BGRA, which is what
 * nativeImage.createFromBitmap consumes.
 *
 * The edge is antialiased by supersampling: each pixel's coverage is the
 * fraction of a 4x4 subgrid that falls inside the circle. A hard-edged circle at
 * this size is visibly jagged against the menu bar, and macOS does not smooth
 * the boundary for us.
 */
function trayDot(): Buffer {
  const size = TRAY_ICON_PX
  const samples = 4
  const cx = size / 2
  const cy = size / 2
  const r = size * TRAY_RADIUS_RATIO
  const buf = Buffer.alloc(size * size * 4)

  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      let hits = 0
      for (let sy = 0; sy < samples; sy++) {
        for (let sx = 0; sx < samples; sx++) {
          const px = x + (sx + 0.5) / samples
          const py = y + (sy + 0.5) / samples
          if ((px - cx) ** 2 + (py - cy) ** 2 <= r * r) hits++
        }
      }
      const alpha = Math.round((hits / (samples * samples)) * 255)
      const i = (y * size + x) * 4
      // BGRA, and the colour channels are premultiplied by alpha. Skipping that
      // is what makes a hand-built bitmap pick up dark fringes where the
      // antialiased edge is, which reads as a muddy ring on a light menu bar.
      buf[i] = Math.round((TRAY_PINK.b * alpha) / 255)
      buf[i + 1] = Math.round((TRAY_PINK.g * alpha) / 255)
      buf[i + 2] = Math.round((TRAY_PINK.r * alpha) / 255)
      buf[i + 3] = alpha
    }
  }
  return buf
}

function trayIcon(): Electron.NativeImage {
  return nativeImage.createFromBitmap(trayDot(), {
    width: TRAY_ICON_PX,
    height: TRAY_ICON_PX,
    scaleFactor: TRAY_ICON_SCALE,
  })
}

let tray: Tray | null = null
let unread = 0
let onShow: () => void = () => {}

function rebuild(): void {
  if (!tray) return
  tray.setToolTip(unread > 0 ? `Bloom — ${unread} unread` : "Bloom")
  tray.setContextMenu(
    Menu.buildFromTemplate([
      {
        label: unread > 0 ? `${unread} unread message${unread === 1 ? "" : "s"}` : "No unread messages",
        enabled: false,
      },
      { type: "separator" },
      { label: "Show Bloom", click: () => onShow() },
      { type: "separator" },
      { label: "Quit", click: () => app.quit() },
    ]),
  )
}

export function createTray(showWindow: () => void): Tray | null {
  onShow = showWindow
  try {
    tray = new Tray(trayIcon())
  } catch {
    tray = null
  }
  rebuild()
  return tray
}

/**
 * Reflects the total unread count on the tray tooltip/menu and the macOS dock
 * badge. Zero clears both. Nothing is cached app-side; the renderer owns the
 * source of truth and pushes every change.
 */
export function setUnreadCount(count: number): void {
  // A non-finite count has to be rejected, not clamped. The old clamp was
  // Math.max(0, Math.round(count)), and Math.round(NaN) is NaN while
  // Math.max(0, NaN) is NaN, so NaN passed through untouched: every consumer
  // guards on `unread > 0`, NaN > 0 is false, and the badge cleared and the menu
  // bar went back to "Bloom" -- the app looked caught up. A NaN total is a
  // renderer bug (reachable from a 0/0 in a sum), and silently reporting it as
  // zero hides it. The count the user cannot read is the count they rely on to
  // know whether they missed something, so refuse it and say so.
  if (!Number.isFinite(count)) {
    throw new TypeError(`setUnreadCount: count must be finite, got ${count}`)
  }
  const n = Math.max(0, Math.round(count))
  if (unread === n) return
  unread = n
  rebuild()
  if (process.platform === "darwin" && app.dock) {
    app.dock.setBadge(n > 0 ? (n > 99 ? "99+" : String(n)) : "")
  }
}

export function disposeTray(): void {
  tray?.destroy()
  tray = null
}