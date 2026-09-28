/**
 * Segmented control, for choosing one value from a small fixed set.
 *
 * The theme picker, the chat quick-filters, the language chips and the
 * group/channel switch were all hand-rolled radio rows that carried
 * `aria-pressed` on a set of independent buttons. `aria-pressed` describes a
 * toggle, not a value in a set, so a screen reader announced four separate
 * on/off switches rather than "theme, light, selected, 2 of 3".
 *
 * This is a real radiogroup: one tab stop, arrow keys to move between options,
 * and exactly one of them selected. Each option keeps its own visible label, so
 * there is no separate accessible-name problem to solve.
 */
import * as React from "react"

export type SegmentedOption<T extends string> = {
  value: T
  label: string
  icon?: React.ReactNode
}

export function Segmented<T extends string>({
  value,
  options,
  onChange,
  label,
  className = "",
}: {
  value: T
  options: readonly SegmentedOption<T>[]
  onChange: (value: T) => void
  /** Names the group, e.g. "Appearance". */
  label: string
  className?: string
}) {
  const ref = React.useRef<HTMLDivElement>(null)

  // Roving focus: arrows move selection directly, which is what a radiogroup
  // does. Tab moves out of the whole group, not between options.
  const onKeyDown = (e: React.KeyboardEvent) => {
    const delta = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0
    if (delta === 0) return
    e.preventDefault()
    const i = options.findIndex((o) => o.value === value)
    if (i < 0) return
    const next = options[(i + delta + options.length) % options.length]
    if (!next) return
    onChange(next.value)
    const buttons = ref.current?.querySelectorAll<HTMLButtonElement>('[role="radio"]')
    buttons?.[options.indexOf(next)]?.focus()
  }

  return (
    <div
      ref={ref}
      role="radiogroup"
      aria-label={label}
      onKeyDown={onKeyDown}
      className={`flex items-center gap-1 rounded-card border border-border bg-bg p-1 ${className}`}
    >
      {options.map((o) => {
        const selected = o.value === value
        return (
          <button
            key={o.value}
            type="button"
            role="radio"
            aria-checked={selected}
            // Only the selected option is in the tab order; Tab then leaves the
            // group entirely instead of walking four buttons.
            tabIndex={selected ? 0 : -1}
            onClick={() => onChange(o.value)}
            className={`flex h-8 flex-1 items-center justify-center gap-2 rounded-control px-3 text-body font-medium transition-colors duration-(--duration-fast) ${
              selected
                ? "bg-accent text-accent-ink"
                : "text-muted hover:bg-elevated hover:text-text active:bg-elevated active:text-text"
            }`}
          >
            {o.icon}
            {o.label}
          </button>
        )
      })}
    </div>
  )
}
