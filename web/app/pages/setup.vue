<script setup lang="ts">
const { api, setToken } = useSoloApi()
const router = useRouter()

const form = reactive({
  workspace_name: 'Default Workspace',
  workspace_slug: 'default',
  custom_domain: '',
  display_name: 'Founder',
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
    await router.push('/admin')
  } catch (e: any) {
    errorMsg.value = e.message || 'Bootstrap failed'
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="min-h-screen flex items-center justify-center bg-gray-50 dark:bg-gray-950 p-6">
    <UCard class="w-full max-w-md">
      <template #header>
        <div class="space-y-1">
          <h1 class="text-xl font-semibold">Initialize SoloAPI</h1>
          <p class="text-sm text-gray-500">Create your Owner account and default SoloMux Workspace.</p>
        </div>
      </template>

      <form class="space-y-4" @submit.prevent="submit">
        <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

        <UFormField label="Default Workspace Name">
          <UInput v-model="form.workspace_name" required class="w-full" />
        </UFormField>
        <UFormField label="Workspace Slug">
          <UInput v-model="form.workspace_slug" required class="w-full" />
        </UFormField>
        <UFormField label="Primary Domain (optional)">
          <UInput v-model="form.custom_domain" placeholder="api.example.com" class="w-full" />
        </UFormField>
        <UFormField label="Owner Name">
          <UInput v-model="form.display_name" required class="w-full" />
        </UFormField>
        <UFormField label="Owner Email">
          <UInput v-model="form.email" type="email" required class="w-full" />
        </UFormField>
        <UFormField label="Password (min 8 chars)">
          <UInput v-model="form.password" type="password" required minlength="8" class="w-full" />
        </UFormField>

        <UButton type="submit" block :loading="loading">
          Initialize Platform
        </UButton>
      </form>
    </UCard>
  </div>
</template>
