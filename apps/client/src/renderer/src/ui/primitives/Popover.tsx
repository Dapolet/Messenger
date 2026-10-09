/**
 * Popover, for a panel anchored to a trigger that is not a list of commands.
 *
 * Distinct from `Menu` on purpose. The emoji/sticker picker contains a tab list
 * and a grid of buttons; wrapping that in `role="menu"` would be a lie -- menu
 * children must be `menuitem`, and arrow keys are expected to move between them
 * linearly, which is not how a 2-D emoji grid behaves. So this is a plain
 * container that gets the behaviour a popover needs and no semantics it does not.
 *
 * What it does give, which the hand-rolled versions did not:
 *   - dismiss on a press outside
 *   - Escape closes and returns focus to the trigger
 *   - a dismiss affordance announced as such
 *
 * The `contents` wrapper exists so the panel can be a positioned child of the
 * trigger while the outside-press listener still resolves the trigger node.
 */
import * as React from "react"
import { useDismissOnOutside, useEscape } from "./focus"

export function Popover({
  open,
  onOpenChange,
  trigger,
  label,
  align = "start",
  className = "",
  children,
}: {
  open: boolean
  /** Called with the intended next state. The parent owns `open`. */
  onOpenChange: (open: boolean) => void
  /** Receives the ref and open-state props to spread onto the trigger element. */
  trigger: (props: {
    ref: React.Ref<HTMLButtonElement>
    onClick: () => void
    "aria-expanded": boolean
    "aria-haspopup": "dialog"
  }) => React.ReactNode
  /** Names the panel. */
  label: string
  align?: "start" | "end"
  className?: string
  children: React.ReactNode
}) {
  const triggerRef = React.useRef<HTMLButtonElement>(null)
  const panelRef = React.useRef<HTMLDivElement>(null)
  const rootRef = React.useRef<HTMLDivElement>(null)

  const close = React.useCallback(() => onOpenChange(false), [onOpenChange])
  useEscape(open, close)
  // The wrapper, not the trigger: the panel is a sibling of the trigger button,
  // so scoping this to `triggerRef` classified every press inside the panel --
  // picking an emoji, switching a tab -- as an outside press, and the popover
  // closed on `mousedown` before the `click` of that same gesture landed.
  useDismissOnOutside(rootRef, open, close)

  return (
    <div
      ref={rootRef}
      className="relative"
      onKeyDown={(e) => {
        if (e.key === "Escape" && open) {
          e.stopPropagation()
          close()
          triggerRef.current?.focus()
        }
      }}
    >
      {trigger({
        ref: triggerRef,
        onClick: () => onOpenChange(!open),
        "aria-expanded": open,
        "aria-haspopup": "dialog",
      })}
      {open && (
        <div
          ref={panelRef}
          role="dialog"
          aria-label={label}
          className={`absolute bottom-full z-40 mb-2 overflow-hidden rounded-card border border-border bg-panel p-1 shadow-lg ${
            align === "start" ? "left-0" : "right-0"
          } ${className}`}
        >
          {children}
        </div>
      )}
    </div>
  )
}
