import { defineStore } from 'pinia'

export const THEME_KEY = 'paily_theme'

function setThemeStorage(theme: 'light' | 'dark'): void {
  try {
    localStorage.setItem(THEME_KEY, theme)
  } catch {
    return
  }
}

export function readTheme(): 'light' | 'dark' {
  try {
    const theme = localStorage.getItem(THEME_KEY)
    return theme === 'light' || theme === 'dark' ? theme : 'light'
  } catch {
    return 'light'
  }
}

export const useSettingsStore = defineStore('settings', {
  state: (): { theme: 'light' | 'dark' } => ({
    theme: readTheme(),
  }),

  actions: {
    setTheme(theme: 'light' | 'dark'): void {
      this.theme = theme
      setThemeStorage(theme)
    },
    toggleTheme(): void {
      this.setTheme(this.theme === 'light' ? 'dark' : 'light')
    },
  },
})
