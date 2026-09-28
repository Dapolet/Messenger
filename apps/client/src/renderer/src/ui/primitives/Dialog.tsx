/**
 * The dialog shell.
 *
 * Seven copies of this markup existed across the app, all of them identical
 * apart from the scrim being `absolute` in one and `fixed` in the rest. None of
 * them trapped focus, handled Escape, or restored focus on close. This is the
 * single implementation, and it fixes all three problems at the source rather
 * than seven times over.
 *
 * Structure is `<Scrim><Card><Header/><Body/><Footer/></Card></Scrim>`. Compose
 * the pieces directly when the header or footer does not apply:
 *
 *   <Dialog onClose={x} label={t("group.info")} size="md">
 *     <Dialog.Body>…</Dialog.Body>
 *   </Dialog>
 */
import * as React from "react"
import { useTranslation } from "react-i18next"
import * as I from "../icons"
import { IconButton } from "./IconButton"
import { useEscape, useFocusTrap } from "./focus"

type Size = "sm" | "md" | "lg"

const SIZES: Record<Size, string> = {
  sm: "max-w-sm",
  md: "max-w-md",
  lg: "max-w-lg",
}

export function Dialog({
  onClose,
  label,
  size = "md",
  className = "",
  children,
}: {
  onClose: () => void
  /** Accessible name. Use the dialog's own heading, verbatim. */
  label: string
  size?: Size
  className?: string
  children: React.ReactNode
}) {
  const card = React.useRef<HTMLDivElement>(null)
  useFocusTrap(card, true)
  useEscape(true, onClose)

  return (
    <Scrim onClose={onClose}>
      <div
        ref={card}
        role="dialog"
        aria-modal="true"
        aria-label={label}
        className={`animate-pop-in flex max-h-[85dvh] w-full ${SIZES[size]} flex-col overflow-hidden rounded-dialog border border-border bg-panel shadow-lg ${className}`}
      >
        {children}
      </div>
    </Scrim>
  )
}

Dialog.Header = function DialogHeader({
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
      <Dialog.Close onClose={onClose} />
    </div>
  )
}

Dialog.Close = function DialogClose({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation()
  return (
    <IconButton
      onClick={onClose}
      label={t("common.close")}
      size="md"
      className="shrink-0"
    >
      <I.CloseIcon className="h-5 w-5" />
    </IconButton>
  )
}

/** Scrollable middle. The `min-h-0` is load-bearing: without it a flex child
 * refuses to shrink and the card grows past its max height instead of
 * scrolling. */
Dialog.Body = function DialogBody({
  children,
  className = "p-4",
}: {
  children: React.ReactNode
  className?: string
}) {
  return <div className={`min-h-0 flex-1 overflow-y-auto ${className}`}>{children}</div>
}

Dialog.Footer = function DialogFooter({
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

/**
 * The dimmed backdrop.
 *
 * Exported on its own because the photo gallery is a full-bleed lightbox
 * rather than a card and needs the same dismiss behaviour without the panel.
 */
export function Scrim({
  onClose,
  children,
  className = "",
  label,
}: {
  onClose: () => void
  children: React.ReactNode
  className?: string
  label?: string
}) {
  return (
    <div
      className={`animate-fade-in fixed inset-0 z-40 flex items-center justify-center bg-black/50 p-4 ${className}`}
      onMouseDown={(e) => {
        // `e.target === e.currentTarget` rather than a stopPropagation: it only
        // dismisses on the scrim itself, never on a press that started inside
        // the card and drifted out.
        if (e.target === e.currentTarget) onClose()
      }}
      {...(label ? { "aria-label": label } : {})}
    >
      {children}
    </div>
  )
}
