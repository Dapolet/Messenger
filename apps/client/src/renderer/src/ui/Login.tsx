import { useState } from "react"
import { useTranslation } from "react-i18next"
import { ApiError, requestCode } from "../api"
import { session } from "../stores"

type Step = "email" | "code"

export function Login({ onDone }: { onDone: () => void }) {
  const { t } = useTranslation()
  const [step, setStep] = useState<Step>("email")
  const [email, setEmail] = useState("")
  const [code, setCode] = useState("")
  const [hint, setHint] = useState<string>()
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState(false)

  async function sendCode(e: React.FormEvent): Promise<void> {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError(undefined)
    try {
      await requestCode(email.trim())
      setHint(t("login.hint"))
      setStep("code")
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t("login.errors.requestCode"))
    } finally {
      setBusy(false)
    }
  }

  async function verify(e: React.FormEvent): Promise<void> {
    e.preventDefault()
    if (busy || code.length < 4) return
    setBusy(true)
    setError(undefined)
    try {
      await session.login(email.trim(), code.trim())
      onDone()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t("login.errors.verify"))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex min-h-full items-center justify-center bg-bg px-4">
      <div className="w-full max-w-sm">
        <div className="mb-8 flex items-center gap-3">
          <div className="flex h-11 w-11 items-center justify-center rounded-2xl bg-accent text-xl font-bold text-accent-ink">
            M
          </div>
          <div>
            <h1 className="text-2xl font-semibold tracking-tight text-text">Morse</h1>
            <p className="text-sm text-muted">{t("login.subtitle")}</p>
          </div>
        </div>

        <div className="rounded-2xl border border-border bg-panel p-6">
          {step === "email" ? (
            <form onSubmit={sendCode} className="grid gap-4">
              <label className="grid gap-1.5 text-sm text-muted">
                {t("login.email")}
                <input
                  type="email"
                  required
                  autoFocus
                  autoComplete="username"
                  placeholder="you@example.com"
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                  className="rounded-lg border border-border bg-bg px-3 py-2.5 text-text outline-none placeholder:text-muted/60 focus:border-accent"
                />
              </label>
              <button
                type="submit"
                disabled={busy}
                className="rounded-lg bg-accent px-4 py-2.5 font-semibold text-accent-ink transition hover:brightness-110 disabled:opacity-50"
              >
                {busy ? t("login.sending") : t("login.requestCode")}
              </button>
            </form>
          ) : (
            <form onSubmit={verify} className="grid gap-4">
              <p className="text-sm text-muted">
                {t("login.codeSentTo")} <span className="text-text">{email}</span>
              </p>
              <label className="grid gap-1.5 text-sm text-muted">
                {t("login.verificationCode")}
                <input
                  required
                  autoFocus
                  autoComplete="one-time-code"
                  inputMode="numeric"
                  placeholder="••••••"
                  value={code}
                  onChange={(e) => setCode(e.target.value.replace(/\D/g, "").slice(0, 6))}
                  className="rounded-lg border border-border bg-bg px-3 py-2.5 font-mono text-lg tracking-[0.4em] text-text outline-none placeholder:text-muted/60 focus:border-accent"
                />
              </label>
              {hint && <p className="text-xs text-teal">{hint}</p>}
              <div className="flex items-center gap-3">
                <button
                  type="button"
                  onClick={() => setStep("email")}
                  className="text-sm text-muted transition hover:text-text"
                >
                  {t("login.back")}
                </button>
                <button
                  type="submit"
                  disabled={busy || code.length < 4}
                  className="ml-auto rounded-lg bg-accent px-4 py-2.5 font-semibold text-accent-ink transition hover:brightness-110 disabled:opacity-50"
                >
                  {busy ? t("login.verifying") : t("login.signIn")}
                </button>
              </div>
            </form>
          )}

          {error && (
            <p className="mt-4 rounded-lg border border-danger/40 bg-danger/10 px-3 py-2 text-sm text-danger">
              {error}
            </p>
          )}
        </div>
      </div>
    </div>
  )
}