<script setup lang="ts">
import type { Principal } from '~/composables/useSoloApi'

const { api, hasPermission, logout } = useSoloApi()
const router = useRouter()
const user = ref<Principal | null>(null)

const navItems = computed(() => {
  const items = [
    { label: 'Overview', to: '/admin', show: hasPermission(user.value, 'analytics:read') },
    { label: 'Workspaces & Apps', to: '/admin/workspaces', show: hasPermission(user.value, 'workspaces:manage') },
    { label: 'Providers & Capabilities', to: '/admin/providers', show: hasPermission(user.value, 'providers:manage') },
    { label: 'Users & RBAC', to: '/admin/users', show: hasPermission(user.value, 'users:manage') },
    { label: 'Billing & Orders', to: '/admin/billing', show: hasPermission(user.value, 'billing:manage') },
    { label: 'Cloudflare Deploy', to: '/admin/deploy', show: hasPermission(user.value, 'deploy:manage') },
    { label: 'Request Logs', to: '/admin/logs', show: hasPermission(user.value, 'analytics:read') },
  ]
  return items.filter(i => i.show)
})

onMounted(async () => {
  try {
    const me = await api<{ user: Principal }>('/api/v1/auth/me')
    user.value = me.user
    if (me.user.system_role !== 'owner' && me.user.system_role !== 'admin') {
      await router.replace('/')
    }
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
  <div class="min-h-screen flex bg-gray-50 dark:bg-gray-950">
    <aside class="w-60 border-r border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4 flex flex-col justify-between">
      <div class="space-y-4">
        <div class="px-2">
          <div class="font-bold text-lg">SoloAPI Admin</div>
          <div class="text-xs text-gray-500">{{ user?.email }} ({{ user?.system_role }})</div>
        </div>
        <nav class="space-y-1">
          <UButton
            v-for="item in navItems"
            :key="item.to"
            :to="item.to"
            variant="ghost"
            color="neutral"
            block
            class="justify-start"
          >
            {{ item.label }}
          </UButton>
        </nav>
      </div>
      <div class="space-y-2 border-t pt-3">
        <UButton to="/" variant="soft" block size="sm">Open SoloMux Portal</UButton>
        <UButton variant="ghost" color="error" block size="sm" @click="handleLogout">Sign Out</UButton>
      </div>
    </aside>

    <main class="flex-1 p-6 overflow-y-auto">
      <slot />
    </main>
  </div>
</template>
