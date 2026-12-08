<script setup lang="ts">
import type { PortalContext } from '~/composables/useSoloApi'

const { api, setToken } = useSoloApi()
const router = useRouter()

const mode = ref<'login' | 'register'>('login')
const portal = ref<PortalContext | null>(null)
const form = reactive({
  email: '',
  password: '',
  display_name: '',
})
const errorMsg = ref('')
const loading = ref(false)

onMounted(async () => {
  try {
    const status = await api<{ initialized: boolean }>('/api/v1/setup/status')
    if (!status.initialized) {
      await router.replace('/setup')
      return
    }
    portal.value = await api<PortalContext>('/api/v1/portal/context')
  } catch (e: any) {
    errorMsg.value = e.message
  }
})

async function submit() {
  errorMsg.value = ''
  loading.value = true
  try {
    const path = mode.value === 'login' ? '/api/v1/auth/login' : '/api/v1/auth/register'
    const payload = mode.value === 'login'
      ? { email: form.email, password: form.password }
      : { email: form.email, password: form.password, display_name: form.display_name }
    const res = await api<{ token: string; user: { system_role: string } }>(path, {
      method: 'POST',
      body: JSON.stringify(payload),
    })
    setToken(res.token)
    if (res.user.system_role === 'owner' || res.user.system_role === 'admin') {
      await router.push('/admin')
    } else {
      await router.push('/')
    }
  } catch (e: any) {
    errorMsg.value = e.message || 'Authentication failed'
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="min-h-screen flex items-center justify-center bg-gray-50 dark:bg-gray-950 p-6">
    <UCard class="w-full max-w-md">
      <template #header>
        <div class="flex items-center justify-between">
          <div>
            <h1 class="text-xl font-semibold">
              {{ portal?.solomux_config?.brand_name || 'SoloMux' }}
            </h1>
            <p class="text-xs text-gray-500">
              Workspace: {{ portal?.name || 'Default' }}
            </p>
          </div>
          <div class="flex gap-1">
            <UButton size="xs" :variant="mode === 'login' ? 'solid' : 'ghost'" @click="mode = 'login'">Sign In</UButton>
            <UButton size="xs" :variant="mode === 'register' ? 'solid' : 'ghost'" @click="mode = 'register'">Register</UButton>
          </div>
        </div>
      </template>

      <form class="space-y-4" @submit.prevent="submit">
        <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

        <UFormField v-if="mode === 'register'" label="Display Name">
          <UInput v-model="form.display_name" placeholder="Alice" class="w-full" />
        </UFormField>
        <UFormField label="Email">
          <UInput v-model="form.email" type="email" required class="w-full" />
        </UFormField>
        <UFormField label="Password">
          <UInput v-model="form.password" type="password" required minlength="8" class="w-full" />
        </UFormField>

        <UButton type="submit" block :loading="loading">
          {{ mode === 'login' ? 'Sign In to SoloMux' : 'Create Account' }}
        </UButton>
      </form>
    </UCard>
  </div>
</template>
