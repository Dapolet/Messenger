/**
 * The slide-in pane.
 *
 * A sibling to Dialog for surfaces that sit *beside* the content rather than over
 * it. The distinction is not cosmetic and it is carried in three separate places,
 * because getting it wrong in any one of them produces a pane that looks right
 * and behaves like a modal:
 *
 *  1. `role="complementary"` with no `aria-modal`. The conversation behind the
 *     pane stays interactive, and that is the entire reason this surface exists
 *     — you are meant to read the members list and keep typing. A screen reader
 *     told `aria-modal` would hide the chat the user is trying to work in.
 *  2. No scrim, so a click outside lands on the conversation instead of
 *     dismissing anything. Dismissal is Escape, outside click, or the close
 *     button — see `useDismissOnOutside`.
 *  3. The focus trap is *pane-local*. `useFocusTrap` constrains Tab to the
 *     pane's own controls, which is the part that keeps the keyboard usable; it
 *     does not make the rest of the document inert, so clicking into the
 *     conversation and typing still works.
 *
 * Because there is no scrim, the height is the caller's business rather than a
 * max-height on a centred card: the pane is a flex sibling of the conversation
 * and stretches to the row by default. Pass `className` to add or override.
 *
 * Structure is `<Pane><Header/><Body/><Footer/></Pane>`; compose the pieces
 * directly when the header or footer does not apply.
 */
import * as React from "react"
import { useTranslation } from "react-i18next"
import * as I from "../icons"
import { IconButton } from "./IconButton"
import { useDismissOnOutside, useEscape, useFocusTrap } from "./focus"

export function Sheet({
  onClose,
  label,
  className = "",
  children,
}: {
  onClose: () => void
  /** Accessible name. Use the pane's own heading, verbatim. */
  label: string
  className?: string
  children: React.ReactNode
}) {
  const pane = React.useRef<HTMLDivElement>(null)
  useFocusTrap(pane, true)
  useEscape(true, onClose)
  // Scoped to the pane rather than the window, so a press that starts inside and
  // ends outside — dragging a scrollbar, say — does not dismiss it.
  useDismissOnOutside(pane, true, onClose)

  return (
    <div
      ref={pane}
      role="complementary"
      aria-label={label}
      className={`animate-slide-in-right flex min-h-0 w-80 shrink-0 flex-col border-l border-border bg-panel ${className}`}
    >
      {children}
    </div>
  )
}

Sheet.Header = function SheetHeader({
  title,
  onClose,
  children,
}: {
  title: string
  onClose: () => void
  /** Rendered left of the title -- usually an avatar. */
  children?: React.ReactNode
}) {
  return (
    <div className="flex items-center justify-between gap-3 border-b border-border px-5 py-4">
      <div className="flex min-w-0 items-center gap-3">
        {children}
        <h2 className="truncate text-title-sm font-semibold text-text">{title}</h2>
      </div>
      <Sheet.Close onClose={onClose} />
    </div>
  )
}

Sheet.Close = function SheetClose({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation()
  return (
    <IconButton onClick={onClose} label={t("common.close")} size="md" className="shrink-0">
      <I.CloseIcon className="h-5 w-5" />
    </IconButton>
  )
}

/** Scrollable middle. The `min-h-0` is load-bearing for the same reason as
 * `Dialog.Body`: without it a flex child refuses to shrink and the pane's
 * content overflows the row instead of scrolling inside it. */
Sheet.Body = function SheetBody({
  children,
  className = "p-4",
}: {
  children: React.ReactNode
  className?: string
}) {
  return <div className={`min-h-0 flex-1 overflow-y-auto ${className}`}>{children}</div>
}

Sheet.Footer = function SheetFooter({
  children,
  className = "",
}: {
  children: React.ReactNode
  className?: string
}) {
  return (
    <div className={`flex items-center justify-end gap-2 border-t border-border px-5 py-4 ${className}`}>
      {children}
    </div>
  )
}