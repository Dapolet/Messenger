/**
 * TextField.
 *
 * Consolidates the nine inputs that each carried their own `outline-none` and,
 * at most, a `focus:border-accent`. Two things were missing across all of them:
 *
 * - A programmatic label. Most of these fields are identified by a placeholder
 *   alone, which vanishes the moment there is a value in them -- leaving a
 *   screen reader with an unnamed edit box and a sighted user with no way to
 *   recover the field's purpose. The label is optional here only so that a
 *   field which genuinely has a visible external heading can omit it, not
 *   because placeholder is an acceptable substitute.
 * - A visible boundary. `--color-border` on an input is 1.49:1 in dark and
 *   1.30:1 in light, and the fill against its container is worse, so the edge of
 *   the control is not perceivable. This uses `--color-border-strong`, which
 *   clears 3:1 in both themes.
 *
 * Focus is left to the global `:focus-visible` rule in style.css rather than an
 * `outline-none` plus a replacement. That rule is written to out-specify the
 * utility so the two can coexist during a migration.
 */
import * as React from "react"

export function TextField({
  label,
  hint,
  error,
  value,
  onChange,
  className = "",
  ...rest
}: {
  /** Visible label. Rendered above the field; not a placeholder substitute. */
  label?: string
  /** Supplementary text. Announced with the field. */
  hint?: string
  /** Error text. Announced with the field and marks it invalid. */
  error?: string
  value: string
  onChange: (value: string) => void
  className?: string
} & Omit<React.InputHTMLAttributes<HTMLInputElement>, "value" | "onChange" | "className">) {
  const id = React.useId()
  const hintId = hint ? `${id}-hint` : undefined
  const errorId = error ? `${id}-error` : undefined
  // Only describe by the error when there is one: a field with both a hint and
  // an error should read the error, not the stale hint.
  const describedBy = errorId ?? hintId

  return (
    <div className={`grid gap-1.5 ${className}`}>
      {label && (
        <label htmlFor={id} className="text-meta font-medium text-muted">
          {label}
        </label>
      )}
      <input
        id={id}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-describedby={describedBy}
        aria-invalid={error ? true : undefined}
        className={`w-full rounded-control border bg-bg px-3 text-body text-text transition-colors duration-(--duration-fast) placeholder:text-placeholder ${
          error ? "border-danger" : "border-border-strong"
        }`}
        {...rest}
      />
      {error ? (
        <p id={errorId} className="text-meta text-danger">
          {error}
        </p>
      ) : hint ? (
        <p id={hintId} className="text-meta text-muted">
          {hint}
        </p>
      ) : null}
    </div>
  )
}

/**
 * Multi-line variant.
 *
 * Split from TextField rather than added as a prop because the row layout, the
 * autoresize behaviour and the Enter-to-send handling in the composer are all
 * specific to it; a boolean prop would invite the wrong one in each case.
 */
export function TextArea({
  label,
  hint,
  error,
  value,
  onChange,
  className = "",
  ...rest
}: {
  label?: string
  hint?: string
  error?: string
  value: string
  onChange: (value: string) => void
  className?: string
} & Omit<React.TextareaHTMLAttributes<HTMLTextAreaElement>, "value" | "onChange" | "className">) {
  const id = React.useId()
  const hintId = hint ? `${id}-hint` : undefined
  const errorId = error ? `${id}-error` : undefined

  return (
    <div className={`grid gap-1.5 ${className}`}>
      {label && (
        <label htmlFor={id} className="text-meta font-medium text-muted">
          {label}
        </label>
      )}
      <textarea
        id={id}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-describedby={errorId ?? hintId}
        aria-invalid={error ? true : undefined}
        className={`w-full resize-none rounded-control border bg-bg px-3 py-2 text-body text-text transition-colors duration-(--duration-fast) placeholder:text-placeholder ${
          error ? "border-danger" : "border-border-strong"
        }`}
        {...rest}
      />
      {error ? (
        <p id={errorId} className="text-meta text-danger">
          {error}
        </p>
      ) : hint ? (
        <p id={hintId} className="text-meta text-muted">
          {hint}
        </p>
      ) : null}
    </div>
  )
}
