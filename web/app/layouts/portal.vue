<script setup lang="ts">
import type { Principal } from '~/composables/useSoloApi'

const { api, refreshAuth, canAccessAdmin, logout, token, currentWorkspace: workspace } = useSoloApi()
const { t } = useI18nText()
const router = useRouter()

const user = ref<Principal | null>(null)
const brand = computed(() => {
  const name = workspace.value?.solomux_config?.brand_name
  return name && name !== 'SoloMux' ? name : 'SoloAPI'
})
const navGroups = computed(() => [
  [
    { label: t('portalDashboard'), to: '/', icon: 'i-lucide-layout-dashboard' },
    { label: t('portalKeys'), to: '/portal/keys', icon: 'i-lucide-key-round' },
    { label: t('portalModels'), to: '/portal/models', icon: 'i-lucide-book-open' },
    { label: t('navCapabilities'), to: '/portal/capabilities', icon: 'i-lucide-blocks' },
    { label: t('portalLogs'), to: '/portal/logs', icon: 'i-lucide-scroll-text' },
  ],
  [
    { label: t('portalCredits'), to: '/portal/credits', icon: 'i-lucide-package-check' },
    { label: t('portalRedeem'), to: '/portal/redeem', icon: 'i-lucide-gift' },
  ],
  [
    { label: t('portalAccount'), to: '/portal/account', icon: 'i-lucide-user' },
    { label: t('portalJoin'), to: '/portal/invitations', icon: 'i-lucide-user-plus' },
  ],
])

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
  <ConsoleShell
    home="/" :brand="brand" :nav-groups="navGroups" :user="user" :subtitle="user?.email"
    :link="user && canAccessAdmin(user) ? { to: '/admin/providers', label: t('adminConsole') } : undefined"
    @logout="handleLogout"
  >
    <template #workspace>
      <UIcon name="i-lucide-building-2" class="size-4 shrink-0 text-slate-500" />
      <span class="truncate text-sm font-medium">{{ workspace?.name || brand }}</span>
      <span v-if="workspace?.solomux_config?.announcement" class="hidden md:inline text-xs text-slate-500 truncate max-w-md">
        {{ workspace.solomux_config.announcement }}
      </span>
    </template>
    <slot />
  </ConsoleShell>
</template>
