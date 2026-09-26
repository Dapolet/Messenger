import { useEffect } from "react"
import { useTranslation } from "react-i18next"
import * as I from "./icons"

/**
 * A transient message about something the app did on the user's behalf, such as
 * following an invite link. It reports an outcome rather than blocking on it —
 * the resulting chat, if there is one, is opened behind it.
 *
 * Errors stay until dismissed; successes clear themselves, because they are
 * confirmation of something already visible on screen and a leftover toast
 * would only compete with the chat it just opened.
 */
export function JoinNotice({
  notice,
  onClose,
}: {
  notice: { kind: "ok" | "info" | "err"; text: string }
  onClose: () => void
}) {
  const { t } = useTranslation()

  useEffect(() => {
    if (notice.kind === "err") return
    const timer = window.setTimeout(onClose, 4000)
    return () => window.clearTimeout(timer)
  }, [notice.kind, onClose])

  const tone =
    notice.kind === "err"
      ? "border-danger/40 bg-danger/10 text-danger"
      : notice.kind === "info"
        ? "border-border bg-elevated text-text"
        : "border-success/40 bg-success/10 text-success"

  return (
    <div className="pointer-events-none fixed inset-x-0 top-4 z-50 flex justify-center px-4">
      <div
        role="status"
        className={`pointer-events-auto flex max-w-md items-center gap-3 rounded-xl border px-4 py-3 text-sm shadow-xl ${tone}`}
      >
        <span className="min-w-0 flex-1">{notice.text}</span>
        <button
          onClick={onClose}
          className="shrink-0 rounded-lg p-1 opacity-70 transition hover:opacity-100"
          aria-label={t("common.close")}
        >
          <I.CloseIcon className="h-4 w-4" />
        </button>
      </div>
    </div>
  )
}
