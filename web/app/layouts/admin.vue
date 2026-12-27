<script setup lang="ts">
import type { Principal, PortalContext } from '~/composables/useSoloApi'

const { api, hasPermission, canAccessAdmin, refreshAuth, workspaceSlug, setWorkspaceSlug, memberships, activeWorkspaceRole, logout, token } = useSoloApi()
const { t, isZh } = useI18nText()
const route = useRoute()
const router = useRouter()

const user = ref<Principal | null>(null)
const workspace = ref<PortalContext | null>(null)
const accessibleWorkspaces = ref<Array<{ id: string; slug: string; name: string }>>([])
const workspaceOptions = computed(() => {
  const counts = new Map<string, number>()
  for (const { name } of accessibleWorkspaces.value) {
    counts.set(name, (counts.get(name) || 0) + 1)
  }
  return accessibleWorkspaces.value.map(({ name, slug }) => ({
    label: name || slug,
    value: slug,
    description: (counts.get(name) || 0) > 1 ? slug : undefined,
  }))
})
const navGroups = computed(() => {
  return [
    [
      { label: t('navOverview'), to: '/admin', icon: 'i-lucide-layout-dashboard', show: hasPermission(user.value, 'analytics:read') },
      { label: t('navProviders'), to: '/admin/providers', icon: 'i-lucide-boxes', show: hasPermission(user.value, 'providers:manage') },
      { label: t('navModels'), to: '/admin/models', icon: 'i-lucide-layers', show: hasPermission(user.value, 'providers:manage') },
      { label: t('navCapabilities'), to: '/admin/capabilities', icon: 'i-lucide-blocks', show: hasPermission(user.value, 'providers:manage') },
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
  <ConsoleShell
    home="/admin" :brand="t('brand')" :nav-groups="navGroups" :user="user"
    :subtitle="activeWorkspaceRole || user?.system_role.toUpperCase()"
    :link="{ to: '/', label: t('openPortal') }" @logout="handleLogout"
  >
    <template #workspace>
      <div class="flex items-center gap-1.5 sm:gap-2 min-w-0">
        <USelect
          v-if="workspaceOptions.length > 1"
          data-testid="workspace-switcher"
          :aria-label="isZh ? '切换工作区' : 'Switch workspace'"
          :model-value="workspace?.slug || workspaceSlug"
          :items="workspaceOptions"
          icon="i-lucide-building-2"
          trailing-icon="i-lucide-chevrons-up-down"
          variant="ghost"
          color="neutral"
          class="min-w-0 max-w-full sm:max-w-sm h-9 font-medium cursor-pointer rounded-lg hover:bg-stone-200/60"
          :content="{ position: 'popper', align: 'start', sideOffset: 6, collisionPadding: 12 }"
          :ui="{
            leadingIcon: 'text-orange-700 size-4',
            trailingIcon: 'size-4 text-stone-500',
            content: 'w-[min(21rem,calc(100vw-24px))] rounded-xl ring-stone-200 shadow-xl',
            group: 'p-1.5',
            item: 'py-2.5 px-3 items-center cursor-pointer data-[state=checked]:before:bg-orange-50 data-[state=checked]:text-orange-800',
            itemLabel: 'whitespace-normal wrap-anywhere font-medium',
            itemDescription: 'text-xs wrap-anywhere',
            itemTrailingIcon: 'text-orange-700 size-4',
          }"
          @update:model-value="handleSwitchWorkspace"
        />
        <div v-else class="flex items-center gap-2 min-w-0 text-sm font-medium text-slate-700">
          <UIcon name="i-lucide-building-2" class="size-4 shrink-0 text-slate-500" />
          <span class="truncate">{{ workspace?.name || workspace?.slug }}</span>
        </div>
      </div>
    </template>
    <div :key="workspace?.workspace_id || workspaceSlug">
      <slot />
    </div>
  </ConsoleShell>
</template>
