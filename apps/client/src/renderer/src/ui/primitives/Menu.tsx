/**
 * Menu, for a trigger that opens a small list of actions.
 *
 * The `absolute right-0 top-full min-w-44` popover appeared in six or more
 * places. Each copy opened on a click and closed on a click somewhere else, but
 * none of them closed on Escape, none moved focus into the list, and none
 * offered arrow-key navigation -- so the whole list was unreachable by keyboard
 * in practice, even where the trigger itself was focusable.
 *
 * Behaviour follows the menu pattern: Escape closes and returns focus to the
 * trigger, arrows move between items, Home/End jump to the ends, and a click
 * outside dismisses. `role="menu"`/`menuitem` rather than a listbox, since the
 * items are commands rather than values.
 */
import * as React from "react"
import { useDismissOnOutside, useEscape, focusableWithin } from "./focus"

/** Lets `Menu.Item` dismiss the menu it belongs to without prop drilling. */
const MenuClose = React.createContext<() => void>(() => {})

export function Menu({
  trigger,
  children,
  align = "end",
  side = "bottom",
  className = "",
}: {
  /** Receives the ref and the open-state props it needs to spread onto a button. */
  trigger: (props: {
    ref: React.Ref<HTMLButtonElement>
    onClick: () => void
    "aria-expanded": boolean
    "aria-haspopup": "menu"
  }) => React.ReactNode
  children: React.ReactNode
  align?: "start" | "end"
  /** Which way the panel opens. Composers sit at the bottom, so `top` there. */
  side?: "top" | "bottom"
  className?: string
}) {
  const [open, setOpen] = React.useState(false)
  const triggerRef = React.useRef<HTMLButtonElement>(null)
  const list = React.useRef<HTMLDivElement>(null)
  const rootRef = React.useRef<HTMLDivElement>(null)

  const close = React.useCallback(() => setOpen(false), [])
  useEscape(open, close)
  // Scoped to the wrapper, NOT to `triggerRef`. The panel is a sibling of the
  // trigger button, not a descendant, so passing the button made every press on
  // a menu item read as an outside press. Dismissal happened on `mousedown`,
  // which unmounted the item before the `click` of that same gesture could
  // bubble to the React root -- so `onClick` never ran and no item did anything.
  // Scoping to the wrapper treats the open panel as inside, and the item closes
  // the menu itself once its action runs.
  useDismissOnOutside(rootRef, open, close)

  React.useEffect(() => {
    if (open) focusableWithin(list.current)[0]?.focus()
  }, [open])

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (!open) return
    const items = focusableWithin(list.current)
    if (items.length === 0) return
    const at = items.indexOf(document.activeElement as HTMLElement)
    const step = e.key === "ArrowDown" ? 1 : e.key === "ArrowUp" ? -1 : 0

    if (step !== 0) {
      e.preventDefault()
      const next = (at + step + items.length) % items.length
      items[next]?.focus()
      return
    }
    if (e.key === "Home" || e.key === "End") {
      e.preventDefault()
      ;(e.key === "Home" ? items[0] : items[items.length - 1])?.focus()
    }
  }

  return (
    <div
      ref={rootRef}
      className="relative"
      // Escape from the trigger itself also closes, so a keyboard user can back
      // out without first tabbing into the list.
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
        onClick: () => setOpen((v) => !v),
        "aria-expanded": open,
        "aria-haspopup": "menu",
      })}
      {open && (
        <MenuClose.Provider value={close}>
        <div
          ref={list}
          role="menu"
          onKeyDown={onKeyDown}
          className={`animate-pop-in absolute z-30 min-w-44 rounded-card border border-border bg-elevated p-1 shadow-md ${
            side === "top" ? "bottom-full mb-1" : "top-full mt-1"
          } ${align === "end" ? "right-0" : "left-0"} ${className}`}
          // Scale from the corner it hangs off, not from its centre, so the pop
          // reads as growing out of the trigger.
          style={{
            transformOrigin:
              side === "top" ? (align === "end" ? "bottom right" : "bottom left") : align === "end" ? "top right" : "top left",
          }}
        >
          {children}
        </div>
        </MenuClose.Provider>
      )}
    </div>
  )
}

Menu.Item = function MenuItem({
  onClick,
  danger = false,
  disabled = false,
  children,
}: {
  onClick: () => void
  danger?: boolean
  disabled?: boolean
  children: React.ReactNode
}) {
  const close = React.useContext(MenuClose)
  return (
    <button
      type="button"
      role="menuitem"
      disabled={disabled}
      // Dismiss, then run the action. The action may mount a dialog, and a menu
      // left mounted underneath one sits above the scrim as dead, unclickable
      // chrome. This is the item's own close, not the outside-press listener --
      // by the time a click arrives the press that selected the item was
      // already inside the menu and dismissed nothing.
      onClick={() => {
        close()
        onClick()
      }}
      className={`flex w-full items-center gap-2 rounded-control px-2 py-2 text-left text-body transition-colors duration-(--duration-fast) disabled:pointer-events-none disabled:opacity-40 ${
        danger
          ? "text-danger hover:bg-danger/10 active:bg-danger/10"
          : "text-text hover:bg-panel active:bg-panel"
      }`}
    >
      {children}
    </button>
  )
}
