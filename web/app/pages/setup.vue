<script setup lang="ts">
const { api, setToken } = useSoloApi()
const { isZh } = useI18nText()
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
  <AccessPanel brand="SoloAPI" :context="isZh ? '首次设置' : 'Setup'">
    <div class="space-y-1">
      <h1 class="text-xl font-semibold text-slate-900">
        {{ isZh ? '创建 Owner 账号与默认空间' : 'Create Owner & Default Workspace' }}
      </h1>
    </div>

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
  </AccessPanel>
</template>
