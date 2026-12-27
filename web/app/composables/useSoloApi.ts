export interface PortalContext {
  workspace_id: string
  slug: string
  name: string
  is_default: boolean
  custom_domain?: string
  solomux_config?: Record<string, any>
  solomux_app_id: string
}

export interface WorkspaceMembership {
  workspace_id: string
  workspace_slug: string
  workspace_name: string
  is_default: boolean
  role: 'owner' | 'admin' | 'member'
  permissions: string[]
}

export interface Principal {
  user_id: string
  workspace_id: string
  app_id: string
  email: string
  display_name: string
  email_verified_at?: string
  system_role: 'owner' | 'admin' | 'user'
  system_permissions: string[]
}

export interface AuthMeResponse {
  user: Principal
  workspace: PortalContext
  memberships?: WorkspaceMembership[]
  active_workspace_role?: string
  active_workspace_permissions?: string[]
}

const WORKSPACE_SLUG_KEY = 'soloapi_tab_workspace_slug'

// The portal session lives in an HttpOnly cookie that page scripts cannot read.
// signedIn only records whether this tab has confirmed a server session; it is
// never used as a credential. Every state-changing request carries this header
// so Core can tell same-origin console calls apart from cross-site form posts.
export const SESSION_CSRF_HEADER = { 'X-SoloAPI-CSRF': '1' }

export function useSoloApi() {
  const signedIn = useState<boolean>('soloapi_signed_in', () => false)

  // Stored per-tab in sessionStorage so two tabs never clobber each other's active workspace.
  const workspaceSlug = useState<string>('soloapi_ws_slug', () => {
    if (import.meta.client) {
      const fromQuery = new URLSearchParams(window.location.search).get('workspace')?.trim().toLowerCase()
      if (fromQuery) {
        sessionStorage.setItem(WORKSPACE_SLUG_KEY, fromQuery)
        return fromQuery
      }
      return sessionStorage.getItem(WORKSPACE_SLUG_KEY) || ''
    }
    return ''
  })

  const currentUser = useState<Principal | null>('soloapi_user', () => null)
  const currentWorkspace = useState<PortalContext | null>('soloapi_workspace', () => null)
  const memberships = useState<WorkspaceMembership[]>('soloapi_memberships', () => [])
  const activeWorkspaceRole = useState<string>('soloapi_active_ws_role', () => '')
  const activeWorkspacePermissions = useState<string[]>('soloapi_active_ws_perms', () => [])

  function markSignedIn(value: boolean) {
    if (signedIn.value !== value) setWorkspaceSlug('')
    signedIn.value = value
  }

  function setWorkspaceSlug(slug: string) {
    const normalized = (slug || '').trim().toLowerCase()
    workspaceSlug.value = normalized
    if (import.meta.client) {
      if (normalized) sessionStorage.setItem(WORKSPACE_SLUG_KEY, normalized)
      else sessionStorage.removeItem(WORKSPACE_SLUG_KEY)
    }
  }

  async function api<T = any>(path: string, opts: RequestInit = {}): Promise<T> {
    const headers: Record<string, string> = {
      'Content-Type': 'application/json',
      ...(opts.headers as Record<string, string> || {}),
      ...SESSION_CSRF_HEADER,
    }
    if (workspaceSlug.value && path !== '/api/v1/auth/logout') {
      headers['X-SoloAPI-Admin-Workspace'] = workspaceSlug.value
    }

    const res = await fetch(path, { ...opts, credentials: 'same-origin', headers })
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
    if (activeWorkspaceRole.value === 'owner') return true
    if (activeWorkspaceRole.value === 'admin') {
      return Array.isArray(activeWorkspacePermissions.value) && activeWorkspacePermissions.value.includes(perm)
    }
    if (activeWorkspaceRole.value === 'member') {
      return perm === 'workspace:read'
    }
    if (!currentWorkspace.value || currentWorkspace.value.workspace_id === user.workspace_id) {
      return user.system_role === 'admin' && Array.isArray(user.system_permissions) && user.system_permissions.includes(perm)
    }
    return false
  }

  function canAccessAdmin(user: Principal | null | undefined): boolean {
    if (!user) return false
    if (user.system_role === 'owner' || user.system_role === 'admin') return true
    return memberships.value.some(m => m.role === 'owner' || m.role === 'admin')
  }

  async function refreshAuth(): Promise<AuthMeResponse> {
    const me = await api<AuthMeResponse>('/api/v1/auth/me')
    currentUser.value = me.user
    currentWorkspace.value = me.workspace
    memberships.value = Array.isArray(me.memberships) ? me.memberships : []
    activeWorkspaceRole.value = me.active_workspace_role || ''
    activeWorkspacePermissions.value = Array.isArray(me.active_workspace_permissions) ? me.active_workspace_permissions : []
    signedIn.value = true
    return me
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
      await api('/api/v1/auth/logout', { method: 'POST' })
    } catch {
      // ignore logout error
    }
    markSignedIn(false)
    currentUser.value = null
    currentWorkspace.value = null
    memberships.value = []
    activeWorkspaceRole.value = ''
    activeWorkspacePermissions.value = []
  }

  return {
    signedIn,
    workspaceSlug,
    currentUser,
    currentWorkspace,
    memberships,
    activeWorkspaceRole,
    activeWorkspacePermissions,
    markSignedIn,
    setWorkspaceSlug,
    api,
    hasPermission,
    canAccessAdmin,
    refreshAuth,
    formatNanoUSD,
    createOperationKey,
    logout,
  }
}
