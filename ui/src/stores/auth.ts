import { defineStore } from 'pinia'
import { login as apiLogin, refreshToken as apiRefresh } from '../api/auth'

const ACCESS_TOKEN_KEY = 'paily_access_token'
const REFRESH_TOKEN_KEY = 'paily_refresh_token'
export const AUTH_STORAGE_KEYS = [ACCESS_TOKEN_KEY, REFRESH_TOKEN_KEY] as const

function setStorageItem(key: string, value: string): void {
  try {
    localStorage.setItem(key, value)
  } catch {
    return
  }
}

function removeStorageItem(key: string): void {
  try {
    localStorage.removeItem(key)
  } catch {
    return
  }
}

export const useAuthStore = defineStore('auth', {
  state: () => ({
    session: 0,
    accessToken: '',
    refreshToken: '',
  }),

  getters: {
    isLoggedIn: (state): boolean => !!state.accessToken,
  },

  actions: {
    async login(password: string): Promise<void> {
      const loginSession = this.session
      const res = await apiLogin(password)
      if (this.session !== loginSession) throw new Error('Session changed')
      this.session++
      this.accessToken = res.data.token
      this.refreshToken = res.data.refresh_token
      setStorageItem(ACCESS_TOKEN_KEY, this.accessToken)
      setStorageItem(REFRESH_TOKEN_KEY, this.refreshToken)
    },

    async refreshAccessToken(): Promise<void> {
      if (!this.refreshToken) throw new Error('No refresh token')
      const session = this.session
      const res = await apiRefresh(this.refreshToken)
      if (session !== this.session) throw new Error('Session changed')
      this.accessToken = res.data.token
      if (res.data.refresh_token) {
        this.refreshToken = res.data.refresh_token
        setStorageItem(REFRESH_TOKEN_KEY, this.refreshToken)
      }
      setStorageItem(ACCESS_TOKEN_KEY, this.accessToken)
    },

    logout(): void {
      this.session++
      this.accessToken = ''
      this.refreshToken = ''
      removeStorageItem(ACCESS_TOKEN_KEY)
      removeStorageItem(REFRESH_TOKEN_KEY)
    },

    restoreSession(): void {
      try {
        this.accessToken = localStorage.getItem(ACCESS_TOKEN_KEY) || ''
        this.refreshToken = localStorage.getItem(REFRESH_TOKEN_KEY) || ''
      } catch {
        this.accessToken = ''
        this.refreshToken = ''
      }
    },

    syncFromStorage(): void {
      try {
        const accessToken = localStorage.getItem(ACCESS_TOKEN_KEY) || ''
        let refreshToken = ''
        if (accessToken) refreshToken = localStorage.getItem(REFRESH_TOKEN_KEY) || ''
        if (accessToken === this.accessToken && refreshToken === this.refreshToken) return
        this.session++
        this.accessToken = accessToken
        this.refreshToken = refreshToken
      } catch {
        this.session++
        this.accessToken = ''
        this.refreshToken = ''
      }
    },
  },
})
