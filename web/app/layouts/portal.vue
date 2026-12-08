<script setup lang="ts">
import type { PortalContext, Principal } from '~/composables/useSoloApi'

const { api, logout } = useSoloApi()
const { t, toggleLocale } = useI18nText()
const router = useRouter()

const user = ref<Principal | null>(null)
const workspace = ref<PortalContext | null>(null)

onMounted(async () => {
  try {
    const me = await api<{ user: Principal; workspace: PortalContext }>('/api/v1/auth/me')
    user.value = me.user
    workspace.value = me.workspace
  } catch {
    // pages handle unauthenticated redirects
  }
})

async function handleLogout() {
  await logout()
  await router.push('/login')
}
</script>

<template>
  <div class="sa-console min-h-screen bg-[#f5f7fb] text-slate-900 flex flex-col">
    <header class="sticky top-0 z-10 h-14 bg-white/95 backdrop-blur border-b border-slate-200/80">
      <div class="max-w-6xl mx-auto px-4 sm:px-6 h-full flex items-center justify-between">
        <div class="flex items-center gap-3">
          <div class="w-8 h-8 rounded-lg bg-gradient-to-br from-blue-600 to-indigo-600 text-white flex items-center justify-center font-bold text-sm shadow-sm">
            M
          </div>
          <div>
            <div class="flex items-center gap-2">
              <span class="font-semibold text-slate-900">{{ workspace?.solomux_config?.brand_name || 'SoloMux' }}</span>
              <UBadge variant="subtle" color="primary" size="xs">{{ workspace?.name || 'Workspace' }}</UBadge>
            </div>
          </div>
        </div>

        <div class="flex items-center gap-2">
          <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-languages" @click="toggleLocale">
            {{ t('language') }}
          </UButton>
          <UButton
            v-if="user && (user.system_role === 'owner' || user.system_role === 'admin')"
            to="/admin"
            size="xs"
            variant="soft"
            color="primary"
            icon="i-lucide-shield-check"
          >
            {{ t('adminConsole') }}
          </UButton>
          <span class="hidden sm:inline text-xs text-slate-500 px-2">{{ user?.email }}</span>
          <UButton size="xs" variant="ghost" color="neutral" icon="i-lucide-log-out" @click="handleLogout">
            {{ t('signOut') }}
          </UButton>
        </div>
      </div>
    </header>

    <main class="flex-1 max-w-6xl w-full mx-auto p-4 sm:p-6">
      <slot />
    </main>
  </div>
</template>
