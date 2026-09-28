/** Small formatters shared by the bubble family. */
import i18n from "../../i18n"

export function fmtCoordinate(v: number): string {
  return v.toFixed(6)
}

/** HH:MM:SS-friendly elapsed for voice bubbles. */
export function fmtDuration(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000))
  const m = Math.floor(s / 60)
  const r = s % 60
  return `${m}:${r.toString().padStart(2, "0")}`
}

/** Day-divider label: "Today", "Yesterday", else a short locale date. */
export function fmtDayLabel(date: number): string {
  const d = new Date(date)
  const now = new Date()
  if (d.toDateString() === now.toDateString()) return i18n.t("conv.dayToday")
  const yesterday = new Date(now)
  yesterday.setDate(now.getDate() - 1)
  if (d.toDateString() === yesterday.toDateString()) return i18n.t("conv.dayYesterday")
  return d.toLocaleDateString(undefined, { day: "numeric", month: "short" })
}
