import { useState } from "react"
import { ApiError, requestCode } from "../api"
import { session } from "../stores"

type Step = "email" | "code"

export function Login({ onDone }: { onDone: () => void }) {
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
      setHint("A 6-digit code was emailed to you. It is also printed to the server log.")
      setStep("code")
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "failed to request code")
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
      setError(err instanceof ApiError ? err.message : "verification failed")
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
            <p className="text-sm text-muted">Sign in with your email</p>
          </div>
        </div>

        <div className="rounded-2xl border border-border bg-panel p-6">
          {step === "email" ? (
            <form onSubmit={sendCode} className="grid gap-4">
              <label className="grid gap-1.5 text-sm text-muted">
                Email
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
                {busy ? "Sending…" : "Request code"}
              </button>
            </form>
          ) : (
            <form onSubmit={verify} className="grid gap-4">
              <p className="text-sm text-muted">
                Code sent to <span className="text-text">{email}</span>
              </p>
              <label className="grid gap-1.5 text-sm text-muted">
                Verification code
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
                  Back
                </button>
                <button
                  type="submit"
                  disabled={busy || code.length < 4}
                  className="ml-auto rounded-lg bg-accent px-4 py-2.5 font-semibold text-accent-ink transition hover:brightness-110 disabled:opacity-50"
                >
                  {busy ? "Verifying…" : "Sign in"}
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