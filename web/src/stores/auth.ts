import { defineStore } from 'pinia'
import { apiRequest, setCSRFToken } from '../api'

export const useAuthStore = defineStore('auth', {
  state: () => ({
    authenticated: false,
    checked: false,
    demoMode: false
  }),
  actions: {
    async checkMe() {
      try {
        const res = await apiRequest<{ authenticated: boolean; csrf_token: string; demo_mode: boolean }>('/api/admin/me')
        this.authenticated = res.authenticated
        this.demoMode = Boolean(res.demo_mode)
        setCSRFToken(res.csrf_token || '')
      } catch {
        this.authenticated = false
        setCSRFToken('')
      } finally {
        this.checked = true
      }
    },
    async login(password: string) {
      const res = await apiRequest<{ authenticated: boolean; csrf_token: string; demo_mode: boolean }>('/api/admin/login', {
        method: 'POST',
        body: JSON.stringify({ password })
      })
      this.authenticated = res.authenticated
      this.demoMode = Boolean(res.demo_mode)
      setCSRFToken(res.csrf_token || '')
    },
    async logout() {
      try {
        await apiRequest('/api/admin/logout', { method: 'POST' })
      } finally {
        this.authenticated = false
        setCSRFToken('')
      }
    }
  }
})
