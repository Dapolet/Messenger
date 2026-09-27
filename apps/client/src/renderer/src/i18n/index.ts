import i18n from "i18next"
import { initReactI18next } from "react-i18next"
import { DEFAULT_LOCALE, LOCALES, resources, type LocaleMeta } from "./resources"

export type { LocaleMeta }
export { LOCALES, DEFAULT_LOCALE }

// i18next singleton for the renderer. Initialized inline (no network backend)
// with `initImmediate: false` so `t()` resolves synchronously everywhere —
// including unit tests that import helpers directly. Locale + dir persist in
// localStorage and default to the browser language when available.

const STORAGE_KEY = "bloom.locale"
// The pre-rename key. Existing installs already hold their language choice
// under it, so it is read as a fallback and moved forward on first load —
// without this the rename silently resets everyone's language to the browser
// default.
const LEGACY_STORAGE_KEY = "morse.locale"

function hasStorage(): boolean {
  return typeof localStorage !== "undefined"
}

function detectLocale(): string {
  try {
    const saved = hasStorage() ? localStorage.getItem(STORAGE_KEY) : null
    if (saved && LOCALES.some((l) => l.code === saved)) return saved
    const legacy = hasStorage() ? localStorage.getItem(LEGACY_STORAGE_KEY) : null
    if (legacy && LOCALES.some((l) => l.code === legacy)) {
      localStorage.setItem(STORAGE_KEY, legacy)
      return legacy
    }
  } catch {
    /* storage unavailable */
  }
  if (typeof navigator !== "undefined") {
    const nav = navigator.language?.split("-")[0]
    if (nav && LOCALES.some((l) => l.code === nav)) return nav
  }
  return DEFAULT_LOCALE
}

export function currentLocale(code = i18n.language ?? DEFAULT_LOCALE): LocaleMeta {
  return LOCALES.find((l) => l.code === code) ?? LOCALES[0]!
}

/** Reflects the active locale's reading direction on <html dir>. */
export function applyDir(code = i18n.language ?? DEFAULT_LOCALE): void {
  if (typeof document === "undefined") return
  document.documentElement.dir = currentLocale(code).dir
}

export function changeLocale(code: string): void {
  if (!LOCALES.some((l) => l.code === code)) return
  void i18n.changeLanguage(code)
  try {
    hasStorage() && localStorage.setItem(STORAGE_KEY, code)
  } catch {
    /* storage unavailable */
  }
  applyDir(code)
}

void i18n.use(initReactI18next).init({
  resources: Object.fromEntries(
    Object.entries(resources).map(([lng, ns]) => [lng, { translation: ns }]),
  ),
  lng: detectLocale(),
  fallbackLng: DEFAULT_LOCALE,
  interpolation: { escapeValue: false },
  react: { useSuspense: false },
})

applyDir()

export default i18n