import { defineStore } from 'pinia'

export const THEME_KEY = 'paily_theme'

export const useSettingsStore = defineStore('settings', {
  state: (): { theme: 'light' | 'dark' } => ({
    theme: (localStorage.getItem(THEME_KEY) as 'light' | 'dark') || 'light',
  }),

  actions: {
    setTheme(theme: 'light' | 'dark'): void {
      this.theme = theme
      localStorage.setItem(THEME_KEY, theme)
    },
    toggleTheme(): void {
      this.setTheme(this.theme === 'light' ? 'dark' : 'light')
    },
  },
})
