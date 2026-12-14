<script setup lang="ts">
import type { PortalContext } from '~/composables/useSoloApi'

const { api, setToken } = useSoloApi()
const { isZh, toggleLocale, t } = useI18nText()
const router = useRouter()

const mode = ref<'login' | 'register'>('login')
const portal = ref<PortalContext | null>(null)
const form = reactive({ email: '', password: '', display_name: '' })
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
      await router.push('/admin/providers')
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
  <div class="min-h-screen flex flex-col items-center justify-center bg-gradient-to-br from-[#f5f7fb] via-white to-blue-50/40 p-6">
    <div class="w-full max-w-md space-y-5">
      <div class="flex items-center justify-between">
        <div class="flex items-center gap-2.5">
          <div class="w-9 h-9 rounded-xl bg-gradient-to-br from-blue-600 to-indigo-600 text-white flex items-center justify-center font-bold shadow-sm">
            S
          </div>
          <div>
            <div class="font-bold text-slate-900">{{ (portal?.solomux_config?.brand_name && portal.solomux_config.brand_name !== 'SoloMux') ? portal.solomux_config.brand_name : 'SoloAPI' }}</div>
            <div class="text-xs text-slate-500">{{ portal?.name || 'Workspace' }}</div>
          </div>
        </div>
        <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-languages" @click="toggleLocale">
          {{ t('language') }}
        </UButton>
      </div>

      <UCard>
        <template #header>
          <div class="flex items-center justify-between">
            <div>
              <h1 class="text-lg font-semibold text-slate-900">
                {{ mode === 'login' ? (isZh ? '登录账户' : 'Sign In') : (isZh ? '注册新用户' : 'Create Account') }}
              </h1>
              <p class="text-xs text-slate-500">
                {{ isZh ? '管理员或产品用户均由此登录' : 'Sign in as Workspace Admin or Product User' }}
              </p>
            </div>
            <div class="flex bg-slate-100 rounded-lg p-1 gap-1">
              <UButton size="xs" :variant="mode === 'login' ? 'solid' : 'ghost'" color="primary" @click="mode = 'login'">
                {{ isZh ? '登录' : 'Sign In' }}
              </UButton>
              <UButton size="xs" :variant="mode === 'register' ? 'solid' : 'ghost'" color="primary" @click="mode = 'register'">
                {{ isZh ? '注册' : 'Register' }}
              </UButton>
            </div>
          </div>
        </template>

        <form class="space-y-4" @submit.prevent="submit">
          <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

          <UFormField v-if="mode === 'register'" :label="isZh ? '昵称' : 'Display Name'">
            <UInput v-model="form.display_name" placeholder="Alice" class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '邮箱' : 'Email'">
            <UInput v-model="form.email" type="email" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '密码' : 'Password'">
            <UInput v-model="form.password" type="password" required minlength="8" class="w-full" />
          </UFormField>

          <UButton type="submit" block size="lg" :loading="loading">
            {{ mode === 'login' ? (isZh ? '登录' : 'Sign In') : (isZh ? '注册并登录' : 'Register') }}
          </UButton>
        </form>
      </UCard>
    </div>
  </div>
</template>
