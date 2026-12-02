import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import naive from 'naive-ui'
import LoginView from '../views/LoginView.vue'
import { setCSRFToken, getCSRFToken, apiRequest } from '../api'

vi.mock('vue-router', () => ({
  useRouter: () => ({ push: vi.fn() }),
  useRoute: () => ({ name: 'login', meta: { public: true } })
}))

describe('MailMCP Admin UI', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    setCSRFToken('')
  })

  it('stores and attaches CSRF header on write requests', async () => {
    setCSRFToken('csrf_abc_123')
    expect(getCSRFToken()).toBe('csrf_abc_123')

    const mockFetch = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      text: async () => JSON.stringify({ ok: true })
    })
    vi.stubGlobal('fetch', mockFetch)

    await apiRequest('/api/admin/settings', {
      method: 'PUT',
      body: JSON.stringify({ index_days: 90 })
    })

    expect(mockFetch).toHaveBeenCalledTimes(1)
    const callInit = mockFetch.mock.calls[0][1] as RequestInit
    const headers = callInit.headers as Headers
    expect(headers.get('X-CSRF-Token')).toBe('csrf_abc_123')
    vi.unstubAllGlobals()
  })

  it('renders LoginView form cleanly', () => {
    const wrapper = mount(LoginView, {
      global: {
        plugins: [createPinia(), naive]
      }
    })
    expect(wrapper.text()).toContain('MailMCP 管理后台登录')
    expect(wrapper.text()).toContain('登录后台')
  })
})
