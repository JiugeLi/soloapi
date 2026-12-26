<script setup lang="ts">
import type { Principal, PortalContext } from '~/composables/useSoloApi'

const { api, hasPermission, canAccessAdmin, refreshAuth, workspaceSlug, setWorkspaceSlug, memberships, activeWorkspaceRole, logout, token } = useSoloApi()
const { t, isZh, toggleLocale } = useI18nText()
const route = useRoute()
const router = useRouter()

const user = ref<Principal | null>(null)
const workspace = ref<PortalContext | null>(null)
const accessibleWorkspaces = ref<Array<{ id: string; slug: string; name: string }>>([])
const sidebarOpen = ref(false)
const desktopNav = ref(true)
const avatarChar = computed(() => (user.value?.display_name || user.value?.email || 'A').slice(0, 1).toUpperCase())

const navGroups = computed(() => {
  return [
    [
      { label: t('navOverview'), to: '/admin', icon: 'i-lucide-layout-dashboard', show: hasPermission(user.value, 'analytics:read') },
      { label: t('navProviders'), to: '/admin/providers', icon: 'i-lucide-boxes', show: hasPermission(user.value, 'providers:manage') },
      { label: t('navModels'), to: '/admin/models', icon: 'i-lucide-layers', show: hasPermission(user.value, 'providers:manage') },
      { label: t('navRouter'), to: '/admin/router', icon: 'i-lucide-route', show: hasPermission(user.value, 'providers:manage') },
      { label: t('navLogs'), to: '/admin/logs', icon: 'i-lucide-clock', show: hasPermission(user.value, 'analytics:read') },
    ],
    [
      { label: t('navWorkspaces'), to: '/admin/workspaces', icon: 'i-lucide-briefcase-business', show: hasPermission(user.value, 'workspaces:manage') },
      { label: t('navDeploy'), to: '/admin/deploy', icon: 'i-lucide-cloud-cog', show: hasPermission(user.value, 'deploy:manage') },
      { label: t('navBilling'), to: '/admin/billing', icon: 'i-lucide-wallet-cards', show: hasPermission(user.value, 'billing:manage') },
    ],
    [
      { label: t('navUsers'), to: '/admin/users', icon: 'i-lucide-users', show: hasPermission(user.value, 'users:manage') },
      { label: t('navSettings'), to: '/admin/settings', icon: 'i-lucide-settings-2', show: hasPermission(user.value, 'workspaces:manage') },
      { label: t('navAccount'), to: '/admin/account', icon: 'i-lucide-user-cog', show: true },
    ],
  ].map(group => group.filter(item => item.show)).filter(group => group.length)
})

async function loadShellWorkspaces(meUser: Principal) {
  try {
    if (meUser.system_role === 'owner' || hasPermission(meUser, 'workspaces:manage')) {
      const res = await api<{ workspaces: Array<{ id: string; slug: string; name: string }> }>('/api/v1/workspaces')
      if (res.workspaces?.length) {
        accessibleWorkspaces.value = res.workspaces
        return
      }
    }
  } catch {
    // fallback to user's memberships list
  }
  if (memberships.value.length) {
    accessibleWorkspaces.value = memberships.value.map(m => ({
      id: m.workspace_id,
      slug: m.workspace_slug,
      name: m.workspace_name,
    }))
  } else if (workspace.value) {
    accessibleWorkspaces.value = [{
      id: workspace.value.workspace_id,
      slug: workspace.value.slug,
      name: workspace.value.name,
    }]
  }
}

async function handleSwitchWorkspace(newSlug: string) {
  setWorkspaceSlug(newSlug)
  const me = await refreshAuth()
  user.value = me.user
  workspace.value = me.workspace
  await loadShellWorkspaces(me.user)
  await router.replace(route.fullPath)
}

async function handleWorkspacesChanged() {
  if (user.value) await loadShellWorkspaces(user.value)
}

onBeforeUnmount(() => {
  if (import.meta.client) window.removeEventListener('soloapi:workspaces-changed', handleWorkspacesChanged)
})

onMounted(async () => {
  if (import.meta.client) window.addEventListener('soloapi:workspaces-changed', handleWorkspacesChanged)
  if (!token.value) {
    await router.replace('/login')
    return
  }
  try {
    const me = await refreshAuth()
    user.value = me.user
    workspace.value = me.workspace
    if (!canAccessAdmin(me.user)) {
      await router.replace('/')
      return
    }
    if (!workspaceSlug.value && me.workspace?.slug) {
      setWorkspaceSlug(me.workspace.slug)
    }
    await loadShellWorkspaces(me.user)
  } catch {
    await router.replace('/login')
  }
})

async function handleLogout() {
  await logout()
  await router.push('/login')
}
</script>

<template>
  <div class="sa-console min-h-screen bg-[#f5f7fb] text-slate-900">
    <aside v-if="desktopNav" id="admin-sidebar" class="hidden lg:flex fixed inset-y-0 left-0 z-20 w-[196px] flex-col bg-[#efede6] border-r border-[#dbd8ce] text-[#22221e]">
      <NuxtLink to="/admin" class="flex h-14 shrink-0 items-center gap-2.5 px-5 font-bold text-xl tracking-[-0.05em]">
        <svg width="26" height="26" viewBox="0 0 28 28" fill="none" aria-hidden="true">
          <path fill="#eb4824" d="M8 1H28L23 7H3Z M3 9H23L18 15H-2Z M10 13H30L25 19H5Z M5 21H25L20 27H0Z" />
        </svg>
        {{ t('brand') }}
      </NuxtLink>
      <AdminNavigation :groups="navGroups" />
      <svg class="hidden [@media(min-height:760px)]:block shrink-0 w-full" viewBox="0 0 196 148" aria-hidden="true" fill="none">
        <path v-for="i in 24" :key="i" :d="`M-5 ${48+i*3} C58 ${92+i*3}, 71 ${-56+i*6}, 126 ${40+i*3} S194 ${53+i*2}, 208 ${14+i*3}`" stroke="#e84a24" stroke-width="0.85" />
      </svg>
      <NuxtLink to="/" class="flex items-center gap-2 px-5 py-4 border-t border-black/10 text-[13px] text-stone-700 hover:text-black">
        <UIcon name="i-lucide-arrow-up-right" class="size-4" />
        {{ t('openPortal') }}
      </NuxtLink>
    </aside>

    <USlideover v-model:open="sidebarOpen" side="left" :title="t('brand')" :ui="{ content: 'max-w-64', body: 'p-0 sm:p-0 bg-[#efede6]' }">
      <template #body>
        <AdminNavigation :groups="navGroups" @navigate="sidebarOpen = false" />
      </template>
    </USlideover>

    <!-- Main Workspace -->
    <div class="flex flex-col min-h-screen" :class="{ 'lg:pl-[196px]': desktopNav }">
      <header class="sticky top-0 z-10 h-14 bg-[#faf9f5]/95 backdrop-blur border-b border-slate-200/80 px-3 sm:px-8 flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 sm:gap-3 min-w-0 flex-1">
          <UButton
            class="hidden lg:inline-flex" variant="ghost" color="neutral" size="sm" icon="i-lucide-panel-left"
            aria-controls="admin-sidebar" :aria-expanded="desktopNav" :aria-label="isZh ? '切换侧栏' : 'Toggle sidebar'"
            @click="desktopNav = !desktopNav"
          />
          <UButton class="lg:hidden shrink-0" :aria-label="isZh ? '菜单' : 'Menu'" data-testid="mobile-menu-btn" icon="i-lucide-menu" variant="ghost" color="neutral" size="sm" @click="sidebarOpen = true" />
          <div class="flex items-center gap-1.5 sm:gap-2 min-w-0">
            <select
              v-if="accessibleWorkspaces.length > 1"
              :value="workspace?.slug || workspaceSlug"
              class="console-select text-xs py-1 px-2 w-[104px] sm:w-auto sm:max-w-[200px]"
              data-testid="workspace-switcher"
              @change="handleSwitchWorkspace(($event.target as HTMLSelectElement).value)"
            >
              <option v-for="ws in accessibleWorkspaces" :key="ws.id" :value="ws.slug">
                {{ ws.name }} ({{ ws.slug }})
              </option>
            </select>
            <div v-else class="flex items-center gap-2 min-w-0 text-sm font-medium text-slate-700">
              <UIcon name="i-lucide-building-2" class="size-4 shrink-0 text-slate-500" />
              <span class="truncate">{{ workspace?.name || workspace?.slug }}</span>
            </div>
          </div>
        </div>

        <div class="flex items-center gap-1.5 sm:gap-2.5 shrink-0">
          <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-languages" data-testid="locale-toggle" @click="toggleLocale">
            {{ t('language') }}
          </UButton>
          <div class="flex items-center gap-2 pl-1 sm:pl-2 border-l border-slate-200">
            <div class="w-7 h-7 rounded-full bg-[#272721] text-white text-xs font-semibold flex items-center justify-center">
              {{ avatarChar }}
            </div>
            <div class="hidden md:block text-left leading-tight">
              <div class="text-xs font-medium text-slate-800">{{ user?.display_name || user?.email }}</div>
              <div class="text-[10px] text-slate-400 uppercase">{{ activeWorkspaceRole || user?.system_role }}</div>
            </div>
            <UButton size="xs" variant="ghost" color="error" icon="i-lucide-log-out" :aria-label="isZh ? '退出登录' : 'Sign Out'" @click="handleLogout" />
          </div>
        </div>
      </header>

      <main class="console-content flex-1 p-4 sm:p-6 min-w-0 w-full lg:px-8">
        <div v-if="user" :key="workspace?.workspace_id || workspaceSlug">
          <slot />
        </div>
      </main>
    </div>
  </div>
</template>
