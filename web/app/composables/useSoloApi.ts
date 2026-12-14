export interface PortalContext {
  workspace_id: string
  slug: string
  name: string
  is_default: boolean
  custom_domain?: string
  solomux_config?: Record<string, any>
  solomux_app_id: string
}

export interface Principal {
  user_id: string
  workspace_id: string
  app_id: string
  email: string
  display_name: string
  system_role: 'owner' | 'admin' | 'user'
  system_permissions: string[]
}

const TOKEN_KEY = 'soloapi_session_token'
const WORKSPACE_SLUG_KEY = 'soloapi_dev_workspace_slug'

export function useSoloApi() {
  const token = useState<string>('soloapi_token', () => {
    if (import.meta.client) {
      return localStorage.getItem(TOKEN_KEY) || ''
    }
    return ''
  })

  const workspaceSlug = useState<string>('soloapi_ws_slug', () => {
    if (import.meta.client) {
      return localStorage.getItem(WORKSPACE_SLUG_KEY) || ''
    }
    return ''
  })

  function setToken(value: string) {
    token.value = value
    if (import.meta.client) {
      if (value) localStorage.setItem(TOKEN_KEY, value)
      else localStorage.removeItem(TOKEN_KEY)
    }
  }

  function setWorkspaceSlug(slug: string) {
    workspaceSlug.value = slug
    if (import.meta.client) {
      if (slug) localStorage.setItem(WORKSPACE_SLUG_KEY, slug)
      else localStorage.removeItem(WORKSPACE_SLUG_KEY)
    }
  }

  async function api<T = any>(path: string, opts: RequestInit = {}): Promise<T> {
    const headers: Record<string, string> = {
      'Content-Type': 'application/json',
      ...(opts.headers as Record<string, string> || {}),
    }
    if (token.value) {
      headers['Authorization'] = `Bearer ${token.value}`
    }
    if (workspaceSlug.value) {
      headers['X-SoloAPI-Workspace-Slug'] = workspaceSlug.value
    }

    const res = await fetch(path, { ...opts, headers })
    const text = await res.text()
    let data: any = {}
    try {
      data = text ? JSON.parse(text) : {}
    } catch {
      data = { raw: text }
    }
    if (!res.ok) {
      const msg = data?.error?.message || data?.error || `HTTP ${res.status}`
      throw new Error(msg)
    }
    return data as T
  }

  function hasPermission(user: Principal | null | undefined, perm: string): boolean {
    if (!user) return false
    if (user.system_role === 'owner') return true
    return user.system_role === 'admin' && Array.isArray(user.system_permissions) && user.system_permissions.includes(perm)
  }

  function formatNanoUSD(nano: number | undefined | null, precision = 4): string {
    const raw = Number(nano || 0)
    const val = Math.abs(raw) / 1_000_000_000
    const formatted = `$${val.toFixed(precision)}`
    return raw < 0 ? `-${formatted}` : formatted
  }

  function createOperationKey(prefix = 'op'): string {
    const c = globalThis.crypto
    if (typeof c?.randomUUID === 'function') {
      return `${prefix}_${c.randomUUID()}`
    }
    if (typeof c?.getRandomValues === 'function') {
      const bytes = new Uint8Array(16)
      c.getRandomValues(bytes)
      const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
      return `${prefix}_${hex}`
    }
    return `${prefix}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 12)}`
  }

  async function logout() {
    try {
      if (token.value) await api('/api/v1/auth/logout', { method: 'POST' })
    } catch {
      // ignore logout error
    }
    setToken('')
  }

  return {
    token,
    workspaceSlug,
    setToken,
    setWorkspaceSlug,
    api,
    hasPermission,
    formatNanoUSD,
    createOperationKey,
    logout,
  }
}
