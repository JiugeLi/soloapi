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

const navGroups = computed(() => {
  const groups = [
    {
      key: 'overview',
      label: t('groupOverview'),
      items: [
        { label: t('navOverview'), to: '/admin', icon: 'i-lucide-bar-chart-3', show: hasPermission(user.value, 'analytics:read') },
      ],
    },
    {
      key: 'gateway',
      label: t('groupGateway'),
      items: [
        { label: t('navProviders'), to: '/admin/providers', icon: 'i-lucide-boxes', show: hasPermission(user.value, 'providers:manage') },
        { label: t('navModels'), to: '/admin/models', icon: 'i-lucide-sparkles', show: hasPermission(user.value, 'providers:manage') },
        { label: t('navRouter'), to: '/admin/router', icon: 'i-lucide-route', show: hasPermission(user.value, 'providers:manage') },
        { label: t('navLogs'), to: '/admin/logs', icon: 'i-lucide-clock', show: hasPermission(user.value, 'analytics:read') },
        { label: t('navSettings'), to: '/admin/settings', icon: 'i-lucide-settings-2', show: hasPermission(user.value, 'workspaces:manage') },
      ],
    },
    {
      key: 'workspace',
      label: t('groupWorkspace'),
      items: [
        { label: t('navWorkspaces'), to: '/admin/workspaces', icon: 'i-lucide-briefcase-business', show: hasPermission(user.value, 'workspaces:manage') },
        { label: t('navDeploy'), to: '/admin/deploy', icon: 'i-lucide-cloud-cog', show: hasPermission(user.value, 'deploy:manage') },
      ],
    },
    {
      key: 'commerce',
      label: t('groupCommerce'),
      items: [
        { label: t('navBilling'), to: '/admin/billing', icon: 'i-lucide-wallet-cards', show: hasPermission(user.value, 'billing:manage') },
      ],
    },
    {
      key: 'system',
      label: t('groupSystem'),
      items: [
        { label: t('navUsers'), to: '/admin/users', icon: 'i-lucide-users', show: hasPermission(user.value, 'users:manage') },
        { label: t('navAccount'), to: '/admin/account', icon: 'i-lucide-user-cog', show: true },
      ],
    },
  ]
  return groups
    .map(g => ({ ...g, items: g.items.filter(i => i.show) }))
    .filter(g => g.items.length > 0)
})

const avatarChar = computed(() => (user.value?.display_name || user.value?.email || 'A').slice(0, 1).toUpperCase())

function isActive(to: string) {
  if (to === '/admin') return route.path === '/admin'
  return route.path.startsWith(to)
}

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
    <!-- Desktop Fixed 220px Sidebar -->
    <aside class="hidden lg:flex fixed inset-y-0 left-0 z-20 w-[224px] flex-col border-r border-slate-200/80 bg-white shadow-sm">
      <div class="h-14 px-4 flex items-center gap-2.5 border-b border-slate-100">
        <div class="w-8 h-8 rounded-lg bg-blue-600 text-white flex items-center justify-center font-bold text-sm shadow-sm">
          S
        </div>
        <div class="min-w-0">
          <div class="font-semibold text-sm text-slate-900 truncate">{{ t('brand') }}</div>
          <div class="text-[11px] text-slate-400 truncate">{{ workspace?.name || 'Workspace' }}</div>
        </div>
      </div>

      <nav class="flex-1 overflow-y-auto px-3 py-4 space-y-5">
        <div v-for="group in navGroups" :key="group.key" class="space-y-1">
          <div class="px-2.5 text-[11px] font-semibold uppercase tracking-wider text-slate-400">
            {{ group.label }}
          </div>
          <NuxtLink
            v-for="item in group.items"
            :key="item.to"
            :to="item.to"
            class="flex items-center gap-2.5 px-2.5 py-2 rounded-lg text-[13px] font-medium transition-colors"
            :class="isActive(item.to)
              ? 'bg-blue-50 text-blue-700'
              : 'text-slate-600 hover:bg-slate-50 hover:text-slate-900'"
          >
            <UIcon :name="item.icon" class="w-4 h-4 shrink-0" />
            <span class="truncate">{{ item.label }}</span>
          </NuxtLink>
        </div>
      </nav>

      <div class="p-3 border-t border-slate-100 space-y-2">
        <UButton to="/" variant="soft" color="primary" block size="sm" icon="i-lucide-sparkles">
          {{ t('openPortal') }}
        </UButton>
      </div>
    </aside>

    <!-- Mobile Slideover -->
    <USlideover v-model:open="sidebarOpen" side="left" :title="t('brand')">
      <template #body>
        <nav class="space-y-4">
          <div v-for="group in navGroups" :key="group.key" class="space-y-1">
            <div class="px-2 text-xs font-semibold uppercase text-slate-400">{{ group.label }}</div>
            <NuxtLink
              v-for="item in group.items"
              :key="item.to"
              :to="item.to"
              class="flex items-center gap-2.5 px-2.5 py-2 rounded-lg text-sm font-medium"
              :class="isActive(item.to) ? 'bg-blue-50 text-blue-700' : 'text-slate-600'"
              @click="sidebarOpen = false"
            >
              <UIcon :name="item.icon" class="w-4 h-4" />
              <span>{{ item.label }}</span>
            </NuxtLink>
          </div>
        </nav>
      </template>
    </USlideover>

    <!-- Main Workspace -->
    <div class="lg:pl-[224px] flex flex-col min-h-screen">
      <header class="sticky top-0 z-10 h-14 bg-white/90 backdrop-blur border-b border-slate-200/80 px-3 sm:px-6 flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 sm:gap-3 min-w-0 flex-1">
          <UButton class="lg:hidden shrink-0" data-testid="mobile-menu-btn" icon="i-lucide-menu" variant="ghost" color="neutral" size="sm" @click="sidebarOpen = true" />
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
            <UBadge class="hidden sm:inline-flex shrink-0" color="primary" variant="subtle" size="sm">
              {{ workspace?.is_default ? (isZh ? '主域名默认空间' : 'Default Workspace') : workspace?.slug }}
            </UBadge>
            <span class="hidden xl:inline text-xs text-slate-400 truncate">One Core · PostgreSQL · solo-auto</span>
          </div>
        </div>

        <div class="flex items-center gap-1.5 sm:gap-2.5 shrink-0">
          <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-languages" data-testid="locale-toggle" @click="toggleLocale">
            {{ t('language') }}
          </UButton>
          <div class="flex items-center gap-2 pl-1 sm:pl-2 border-l border-slate-200">
            <div class="w-7 h-7 rounded-full bg-blue-600 text-white text-xs font-semibold flex items-center justify-center">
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

      <main class="console-content flex-1 p-4 sm:p-6 max-w-7xl w-full mx-auto">
        <div v-if="user" :key="workspace?.workspace_id || workspaceSlug">
          <slot />
        </div>
      </main>
    </div>
  </div>
</template>
