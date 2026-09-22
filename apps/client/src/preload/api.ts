export interface MorseBridge {
  getRefreshToken: () => string | null
  setRefreshToken: (token: string) => boolean
  clearRefreshToken: () => void
}
