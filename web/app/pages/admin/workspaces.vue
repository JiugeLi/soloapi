<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api } = useSoloApi()
const { isZh } = useI18nText()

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
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? 'Workspace 与 App 管理' : 'Workspaces & Apps' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '每个 Workspace 自动拥有一个独立 SoloMux 用户门户；仅默认空间占用主域名，其余空间通过自定义域名访问' : 'Each Workspace owns a built-in SoloMux portal and optional custom Apps.' }}
      </p>
    </div>

    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold text-slate-900">{{ isZh ? '新建 Workspace' : 'Create Workspace' }}</h2></template>
        <form class="space-y-3" @submit.prevent="createWorkspace">
          <UInput v-model="wsForm.slug" placeholder="Slug (e.g. acme)" required class="w-full" />
          <UInput v-model="wsForm.name" :placeholder="isZh ? '空间名称' : 'Name'" required class="w-full" />
          <UInput v-model="wsForm.custom_domain" :placeholder="isZh ? '自定义门户域名（如 portal.acme.com）' : 'Custom Domain'" class="w-full" />
          <UInput v-model="wsForm.brand_name" :placeholder="isZh ? 'SoloMux 品牌名' : 'SoloMux Brand Name'" class="w-full" />
          <UButton type="submit" icon="i-lucide-plus">{{ isZh ? '创建空间' : 'Create Workspace' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold text-slate-900">{{ isZh ? '新建独立 App 产品' : 'Create Custom App' }}</h2></template>
        <form class="space-y-3" @submit.prevent="createApp">
          <select v-model="appForm.workspace_id" class="console-select w-full">
            <option v-for="w in workspaces" :key="w.id" :value="w.id">{{ w.name }}</option>
          </select>
          <UInput v-model="appForm.slug" placeholder="App slug (e.g. docgen)" required class="w-full" />
          <UInput v-model="appForm.name" :placeholder="isZh ? 'App 名称' : 'App name'" required class="w-full" />
          <UButton type="submit" icon="i-lucide-plus">{{ isZh ? '创建 App' : 'Create App' }}</UButton>
        </form>
      </UCard>
    </div>

    <div class="space-y-4">
      <UCard v-for="ws in workspaces" :key="ws.id">
        <template #header>
          <div class="flex items-center justify-between">
            <div>
              <span class="font-semibold text-slate-900">{{ ws.name }}</span>
              <span class="text-xs text-slate-400 ml-2 font-mono">({{ ws.slug }})</span>
            </div>
            <div class="flex gap-2">
              <UBadge v-if="ws.is_default" color="primary">{{ isZh ? '主域名默认空间' : 'Main Domain Default' }}</UBadge>
              <UBadge v-if="ws.custom_domain" variant="subtle">{{ ws.custom_domain }}</UBadge>
            </div>
          </div>
        </template>
        <div class="divide-y divide-slate-100">
          <div v-for="a in (appsByWs[ws.id] || [])" :key="a.id" class="flex items-center justify-between text-sm py-2">
            <div>
              <span class="font-medium text-slate-900">{{ a.name }}</span>
              <span class="text-xs text-slate-400 ml-2 font-mono">{{ a.id }}</span>
            </div>
            <UBadge :color="a.kind === 'solomux' ? 'info' : 'neutral'" size="xs">{{ a.kind }}</UBadge>
          </div>
        </div>
      </UCard>
    </div>
  </div>
</template>
