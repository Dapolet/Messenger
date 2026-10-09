import { app, safeStorage } from "electron"
import { join } from "node:path"
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs"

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
// read as a fallback and migrated forward on first successful load. The old
// directory name is load-bearing here and must not follow the rename.
const LEGACY_TOKEN_FILES = [join(app.getPath("appData"), "Morse", "refresh-token.bin")]

function secureStorageAvailable(): boolean {
  return safeStorage.isEncryptionAvailable() &&
    (process.platform !== "linux" || safeStorage.getSelectedStorageBackend() !== "basic_text")
}

export function saveRefreshToken(token: string): void {
  if (!secureStorageAvailable()) {
    throw new Error("safeStorage unavailable; refusing to persist refresh token")
  }
  writeFileSync(TOKEN_FILE, safeStorage.encryptString(token))
}

export function loadRefreshToken(): string | null {
  if (!secureStorageAvailable()) return null
  for (const file of [TOKEN_FILE, ...LEGACY_TOKEN_FILES]) {
    if (!existsSync(file)) continue
    try {
      const token = safeStorage.decryptString(readFileSync(file))
      // Found under a legacy directory: move it to the current one so the
      // fallback is only paid once, then drop the original.
      if (file !== TOKEN_FILE) {
        writeFileSync(TOKEN_FILE, readFileSync(file))
        // Remove rather than blank: an empty legacy file would still be walked
        // on every launch by the existsSync check above, so the migration would
        // never be paid only once.
        rmSync(file, { force: true })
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
  // Unlink, rather than zero-filling and leaving the path behind. The previous
  // version wrote an empty file and then re-checked existsSync to throw, but the
  // write had already created the file, so the check always fired and the remove
  // the comment promised was never reached. The token bytes went away -- that is
  // the part that matters -- but a zero-length file is not a cleared file: it
  // left the path present, so every later launch walked the decrypt path only to
  // fail, and the legacy files were never cleaned up at all.
  //
  // rmSync with force tolerates the already-absent case, which is what makes
  // sign-out idempotent.
  for (const file of [TOKEN_FILE, ...LEGACY_TOKEN_FILES]) {
    try {
      rmSync(file, { force: true })
    } catch {
      // The OS can refuse a delete (open handle, permissions, read-only
      // volume). Fall back to truncating, which at least leaves no ciphertext
      // behind even if the directory entry survives.
      try {
        if (existsSync(file)) writeFileSync(file, "")
      } catch {
        /* nothing further to try */
      }
    }
  }
}
