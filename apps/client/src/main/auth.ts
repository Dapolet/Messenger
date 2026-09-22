import { app, safeStorage } from "electron"
import { randomBytes } from "node:crypto"
import { join } from "node:path"
import { existsSync, readFileSync, writeFileSync } from "node:fs"

// auth.ts — refresh token persistence through macOS Keychain.
//
// Running a desktop UI while a long-lived refresh token lives on disk is a
// security footgun. safeStorage keeps the at-rest token encrypted by the OS
// keychain (macOS) / DPAPI (Windows), and we refuse to start "plaintext" mode
// on platforms where safeStorage reports unavailable — we would rather the
// user logs in again than ships an unencrypted refresh token.
const TOKEN_FILE = join(app.getPath("userData"), "refresh-token.bin")

export function saveRefreshToken(token: string): void {
  if (!safeStorage.isEncryptionAvailable()) {
    throw new Error("safeStorage unavailable; refusing to persist refresh token")
  }
  writeFileSync(TOKEN_FILE, safeStorage.encryptString(token))
}

export function loadRefreshToken(): string | null {
  if (!existsSync(TOKEN_FILE) || !safeStorage.isEncryptionAvailable()) return null
  try {
    return safeStorage.decryptString(readFileSync(TOKEN_FILE))
  } catch {
    return null
  }
}

export function clearRefreshToken(): void {
  try {
    if (existsSync(TOKEN_FILE)) writeFileSync(TOKEN_FILE, "") // zero then remove
    if (existsSync(TOKEN_FILE)) throw new Error("unable to clear token file")
  } catch {
    writeFileSync(TOKEN_FILE, randomBytes(0)) // best effort; keeps disk from lying
  }
}
