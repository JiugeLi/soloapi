<script setup lang="ts">
import type { Principal } from '~/composables/useSoloApi'

const { api, refreshAuth, canAccessAdmin, logout, token, currentWorkspace: workspace } = useSoloApi()
const { t, isZh, toggleLocale } = useI18nText()
const route = useRoute()
const router = useRouter()

const user = ref<Principal | null>(null)
const sidebarOpen = ref(false)

const navGroups = computed(() => [
  {
    key: 'overview',
    label: '',
    items: [
      { label: t('portalDashboard'), to: '/', icon: 'i-lucide-bar-chart-3' },
    ],
  },
  {
    key: 'api',
    label: t('portalGroupApi'),
    items: [
      { label: t('portalKeys'), to: '/portal/keys', icon: 'i-lucide-key-round' },
      { label: t('portalModels'), to: '/portal/models', icon: 'i-lucide-book-open' },
      { label: t('portalLogs'), to: '/portal/logs', icon: 'i-lucide-scroll-text' },
    ],
  },
  {
    key: 'billing',
    label: t('portalGroupBilling'),
    items: [
      { label: t('portalCredits'), to: '/portal/credits', icon: 'i-lucide-package-check' },
      { label: t('portalRedeem'), to: '/portal/redeem', icon: 'i-lucide-gift' },
    ],
  },
  {
    key: 'account',
    label: t('portalGroupAccount'),
    items: [
      { label: t('portalAccount'), to: '/portal/account', icon: 'i-lucide-user' },
      { label: t('portalJoin'), to: '/portal/invitations', icon: 'i-lucide-user-plus' },
    ],
  },
])

function isActive(to: string) {
  if (to === '/') return route.path === '/'
  return route.path.startsWith(to)
}

onMounted(async () => {
  try {
    const status = await api<{ initialized: boolean }>('/api/v1/setup/status')
    if (!status.initialized) {
      await router.replace('/setup')
      return
    }
    if (!token.value) {
      await router.replace('/login')
      return
    }
    const me = await refreshAuth()
    user.value = me.user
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
    <!-- Desktop Fixed Sidebar -->
    <aside class="hidden lg:flex fixed inset-y-0 left-0 z-20 w-[224px] flex-col border-r border-slate-200/80 bg-white shadow-sm">
      <div class="h-14 px-4 flex items-center gap-2.5 border-b border-slate-100">
        <div class="w-8 h-8 rounded-lg bg-gradient-to-br from-blue-600 to-indigo-600 text-white flex items-center justify-center font-bold text-sm shadow-sm">
          S
        </div>
        <div class="min-w-0">
          <div class="font-semibold text-sm text-slate-900 truncate">{{ (workspace?.solomux_config?.brand_name && workspace.solomux_config.brand_name !== 'SoloMux') ? workspace.solomux_config.brand_name : 'SoloAPI' }}</div>
          <div class="text-[11px] text-slate-400 truncate">{{ workspace?.name || 'Workspace' }}</div>
        </div>
      </div>

      <nav class="flex-1 overflow-y-auto px-3 py-4 space-y-5">
        <div v-for="group in navGroups" :key="group.key" class="space-y-1">
          <div v-if="group.label" class="px-2.5 text-[11px] font-semibold uppercase tracking-wider text-slate-400">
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

      <div v-if="user && canAccessAdmin(user)" class="p-3 border-t border-slate-100">
        <UButton to="/admin/providers" variant="soft" color="primary" block size="sm" icon="i-lucide-shield-check">
          {{ t('adminConsole') }}
        </UButton>
      </div>
    </aside>

    <!-- Mobile Slideover -->
    <USlideover v-model:open="sidebarOpen" side="left" :title="(workspace?.solomux_config?.brand_name && workspace.solomux_config.brand_name !== 'SoloMux') ? workspace.solomux_config.brand_name : 'SoloAPI'">
      <template #body>
        <nav class="space-y-4">
          <div v-for="group in navGroups" :key="group.key" class="space-y-1">
            <div v-if="group.label" class="px-2 text-xs font-semibold uppercase text-slate-400">{{ group.label }}</div>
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

    <div class="lg:pl-[224px] flex flex-col min-h-screen">
      <header class="sticky top-0 z-10 h-14 bg-white/90 backdrop-blur border-b border-slate-200/80 px-4 sm:px-6 flex items-center justify-between">
        <div class="flex items-center gap-3">
          <UButton class="lg:hidden" data-testid="mobile-menu-btn" icon="i-lucide-menu" variant="ghost" color="neutral" size="sm" @click="sidebarOpen = true" />
          <UBadge color="primary" variant="subtle" size="sm">{{ workspace?.name || 'SoloAPI' }}</UBadge>
          <span v-if="workspace?.solomux_config?.announcement" class="hidden md:inline text-xs text-slate-500 truncate max-w-md">
            {{ workspace.solomux_config.announcement }}
          </span>
        </div>

        <div class="flex items-center gap-2.5">
          <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-languages" data-testid="locale-toggle" @click="toggleLocale">
            {{ t('language') }}
          </UButton>
          <span class="hidden sm:inline text-xs text-slate-500">{{ user?.email }}</span>
          <UButton size="xs" variant="ghost" color="error" icon="i-lucide-log-out" @click="handleLogout">
            {{ isZh ? '退出' : 'Sign Out' }}
          </UButton>
        </div>
      </header>

      <main class="console-content flex-1 p-4 sm:p-6 max-w-6xl w-full mx-auto">
        <slot v-if="user" />
      </main>
    </div>
  </div>
</template>
