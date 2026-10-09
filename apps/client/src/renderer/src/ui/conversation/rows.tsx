import type { ViewMessage } from "../../stores"
import * as I from "../icons"

/**
 * Row construction and the send-status ticks in the bubble footer.
 *
 * `buildRows` is pure and separately unit-tested, so it has no business living
 * inside a component module.
 */
export type ViewRow =
  | { type: "divider" }
  | { type: "day"; date: number }
  | { type: "msg"; view: ViewMessage }

export function buildRows(items: ViewMessage[], unreadIndex: number): ViewRow[] {
  const rows: ViewRow[] = []
  let lastDay: string | undefined
  items.forEach((view, idx) => {
    const msgDate = Number(view.msg.createdAt ?? 0n)
    const day = msgDate > 0 ? new Date(msgDate).toDateString() : undefined
    if (day && day !== lastDay) {
      rows.push({ type: "day", date: msgDate })
      lastDay = day
    }
    if (unreadIndex === idx) rows.push({ type: "divider" })
    rows.push({ type: "msg", view })
  })
  return rows
}

export function StatusTicks({ view }: { view: ViewMessage }) {
  if (view.optimistic && view.sendStatus === "sending") {
    return <span className="text-meta leading-none">◌</span>
  }
  if (view.optimistic && view.sendStatus === "failed") {
    return <span className="text-danger">!</span>
  }
  if (view.msg.seq === 0n) return null
  if (view.read) {
    return <I.DoubleCheckIcon className="h-3.5 w-3.5 text-teal" />
  }
  if (view.delivered) {
    return <I.DoubleCheckIcon className="h-3.5 w-3.5" />
  }
  return <I.CheckIcon className="h-3.5 w-3.5" />
}
