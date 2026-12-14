<script setup lang="ts">
const { api, setToken } = useSoloApi()
const { isZh, toggleLocale, t } = useI18nText()
const router = useRouter()

const form = reactive({
  workspace_name: 'Default Workspace',
  workspace_slug: 'default',
  custom_domain: '',
  display_name: 'Owner',
  email: '',
  password: '',
})
const errorMsg = ref('')
const loading = ref(false)

onMounted(async () => {
  try {
    const status = await api<{ initialized: boolean }>('/api/v1/setup/status')
    if (status.initialized) {
      await router.replace('/login')
    }
  } catch {
    // stay on setup
  }
})

async function submit() {
  errorMsg.value = ''
  loading.value = true
  try {
    const res = await api<{ token: string }>('/api/v1/setup/init', {
      method: 'POST',
      body: JSON.stringify(form),
    })
    setToken(res.token)
    await router.push('/admin/providers')
  } catch (e: any) {
    errorMsg.value = e.message || 'Initialization failed'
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
          <div class="w-9 h-9 rounded-xl bg-blue-600 text-white flex items-center justify-center font-bold shadow-sm">
            S
          </div>
          <div>
            <div class="font-bold text-slate-900">SoloAPI</div>
            <div class="text-xs text-slate-500">{{ isZh ? '首次部署初始化向导' : 'First-Run Setup Wizard' }}</div>
          </div>
        </div>
        <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-languages" @click="toggleLocale">
          {{ t('language') }}
        </UButton>
      </div>

      <UCard>
        <template #header>
          <div class="space-y-1">
            <h1 class="text-lg font-semibold text-slate-900">
              {{ isZh ? '创建 Owner 账号与默认空间' : 'Create Owner & Default Workspace' }}
            </h1>
            <p class="text-xs text-slate-500">
              {{ isZh ? '默认 Workspace 的 SoloAPI 用户门户将挂载在主域名，管理后台位于 /admin' : 'Default Workspace serves SoloAPI portal on main domain; admin console lives at /admin.' }}
            </p>
          </div>
        </template>

        <form class="space-y-4" @submit.prevent="submit">
          <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '默认空间名称' : 'Workspace Name'">
              <UInput v-model="form.workspace_name" required class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '空间标识 (Slug)' : 'Workspace Slug'">
              <UInput v-model="form.workspace_slug" required class="w-full" />
            </UFormField>
          </div>

          <UFormField :label="isZh ? '主域名（可选）' : 'Primary Domain (optional)'">
            <UInput v-model="form.custom_domain" placeholder="api.example.com" class="w-full" />
          </UFormField>

          <UFormField :label="isZh ? '管理员昵称' : 'Owner Display Name'">
            <UInput v-model="form.display_name" required class="w-full" />
          </UFormField>

          <UFormField :label="isZh ? '管理员邮箱' : 'Owner Email'">
            <UInput v-model="form.email" type="email" placeholder="admin@soloapi.dev" required class="w-full" />
          </UFormField>

          <UFormField :label="isZh ? '登录密码（至少 8 位）' : 'Password (min 8 chars)'">
            <UInput v-model="form.password" type="password" required minlength="8" class="w-full" />
          </UFormField>

          <UButton type="submit" block size="lg" :loading="loading" icon="i-lucide-rocket">
            {{ isZh ? '完成初始化并进入控制台' : 'Initialize & Open Console' }}
          </UButton>
        </form>
      </UCard>
    </div>
  </div>
</template>
