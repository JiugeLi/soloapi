<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api } = useSoloApi()
const workspaces = ref<any[]>([])
const appsByWs = ref<Record<string, any[]>>({})
const wsForm = reactive({ slug: '', name: '', custom_domain: '', brand_name: 'SoloMux' })
const appForm = reactive({ workspace_id: '', slug: '', name: '' })
const errorMsg = ref('')

async function load() {
  const res = await api<{ workspaces: any[] }>('/api/v1/workspaces')
  workspaces.value = res.workspaces || []
  for (const ws of workspaces.value) {
    const aRes = await api<{ apps: any[] }>(`/api/v1/workspaces/${ws.id}/apps`)
    appsByWs.value[ws.id] = aRes.apps || []
  }
  if (!appForm.workspace_id && workspaces.value.length) {
    appForm.workspace_id = workspaces.value[0].id
  }
}

onMounted(load)

async function createWorkspace() {
  errorMsg.value = ''
  try {
    await api('/api/v1/workspaces', {
      method: 'POST',
      body: JSON.stringify({
        slug: wsForm.slug,
        name: wsForm.name,
        custom_domain: wsForm.custom_domain,
        solomux_config: { brand_name: wsForm.brand_name },
      }),
    })
    wsForm.slug = ''
    wsForm.name = ''
    wsForm.custom_domain = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createApp() {
  errorMsg.value = ''
  try {
    await api(`/api/v1/workspaces/${appForm.workspace_id}/apps`, {
      method: 'POST',
      body: JSON.stringify({ slug: appForm.slug, name: appForm.name }),
    })
    appForm.slug = ''
    appForm.name = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6">
    <h1 class="text-2xl font-bold">Workspaces & Apps</h1>
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">Create Workspace (includes SoloMux portal)</h2></template>
        <form class="space-y-3" @submit.prevent="createWorkspace">
          <UInput v-model="wsForm.slug" placeholder="Slug (e.g. acme)" required class="w-full" />
          <UInput v-model="wsForm.name" placeholder="Name (e.g. Acme AI)" required class="w-full" />
          <UInput v-model="wsForm.custom_domain" placeholder="Custom Domain (portal.acme.com)" class="w-full" />
          <UInput v-model="wsForm.brand_name" placeholder="SoloMux Brand Name" class="w-full" />
          <UButton type="submit">Create Workspace</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">Create Custom App</h2></template>
        <form class="space-y-3" @submit.prevent="createApp">
          <select v-model="appForm.workspace_id" class="border rounded px-3 py-2 text-sm w-full bg-white dark:bg-gray-900">
            <option v-for="w in workspaces" :key="w.id" :value="w.id">{{ w.name }}</option>
          </select>
          <UInput v-model="appForm.slug" placeholder="App slug (e.g. docgen)" required class="w-full" />
          <UInput v-model="appForm.name" placeholder="App name" required class="w-full" />
          <UButton type="submit">Create App</UButton>
        </form>
      </UCard>
    </div>

    <div class="space-y-4">
      <UCard v-for="ws in workspaces" :key="ws.id">
        <template #header>
          <div class="flex items-center justify-between">
            <div>
              <span class="font-semibold">{{ ws.name }}</span>
              <span class="text-xs text-gray-500 ml-2">({{ ws.slug }})</span>
            </div>
            <div class="flex gap-2">
              <UBadge v-if="ws.is_default" color="primary">Main Domain Default</UBadge>
              <UBadge v-if="ws.custom_domain" variant="subtle">{{ ws.custom_domain }}</UBadge>
            </div>
          </div>
        </template>
        <div class="space-y-2">
          <div v-for="a in (appsByWs[ws.id] || [])" :key="a.id" class="flex items-center justify-between text-sm py-1 border-b last:border-0">
            <div>
              <span class="font-medium">{{ a.name }}</span>
              <span class="text-xs text-gray-500 ml-2 font-mono">{{ a.id }}</span>
            </div>
            <UBadge :color="a.kind === 'solomux' ? 'info' : 'neutral'" size="sm">{{ a.kind }}</UBadge>
          </div>
        </div>
      </UCard>
    </div>
  </div>
</template>
