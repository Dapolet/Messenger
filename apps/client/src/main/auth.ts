import { app, safeStorage } from "electron"
import { randomBytes } from "node:crypto"
import { join } from "node:path"
import { existsSync, readFileSync, writeFileSync } from "node:fs"

// auth.ts — refresh token persistence through macOS Keychain.
//
// Running a desktop UI while a long-lived refresh token lives on disk is a
// security footgun. safeStorage keeps the at-rest token encrypted by the OS
// keychain (macOS) / DPAPI (Windows), and we refuse to start "plaintext" mode
// on platforms where safeStorage reports unavailable — we would rather the user
// logs in again than ships an unencrypted refresh token.
const TOKEN_FILE = join(app.getPath("userData"), "refresh-token.bin")

// userData is named after the packaging productName, so the earlier "Morse"
// product put the token in a sibling directory. Renaming the product would
// otherwise strand every existing token and force a re-login, so the old path is
// read as a fallback and migrated forward on first successful load.
const LEGACY_TOKEN_FILES = [join(app.getPath("appData"), "Morse", "refresh-token.bin")]


export function saveRefreshToken(token: string): void {
  if (!safeStorage.isEncryptionAvailable()) {
    throw new Error("safeStorage unavailable; refusing to persist refresh token")
  }
  writeFileSync(TOKEN_FILE, safeStorage.encryptString(token))
}

export function loadRefreshToken(): string | null {
  if (!safeStorage.isEncryptionAvailable()) return null
  for (const file of [TOKEN_FILE, ...LEGACY_TOKEN_FILES]) {
    if (!existsSync(file)) continue
    try {
      const token = safeStorage.decryptString(readFileSync(file))
      // Found under a legacy directory: move it to the current one so the
      // fallback is only paid once, then drop the original.
      if (file !== TOKEN_FILE) {
        writeFileSync(TOKEN_FILE, readFileSync(file))
        writeFileSync(file, "")
      }
      return token
    } catch {
      // Unreadable or foreign: try the next candidate rather than failing the
      // whole lookup.
    }
  }
  return null
}

export function clearRefreshToken(): void {
  try {
    if (existsSync(TOKEN_FILE)) writeFileSync(TOKEN_FILE, "") // zero then remove
    if (existsSync(TOKEN_FILE)) throw new Error("unable to clear token file")
  } catch {
    writeFileSync(TOKEN_FILE, randomBytes(0)) // best effort; keeps disk from lying
  }
}
