<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api } = useSoloApi()
const { isZh } = useI18nText()

const integrations = ref<any[]>([])
const apps = ref<any[]>([])
const deployments = ref<any[]>([])
const selectedAppId = ref('')
const errorMsg = ref('')
const notice = ref('')

const intForm = reactive({ account_id: '', api_token: '' })
const depForm = reactive({ integration_id: '', worker_name: '', custom_domain: '', version_tag: 'v1.0.0' })

async function load() {
  const [iRes, wRes] = await Promise.all([
    api<{ integrations: any[] }>('/api/v1/deploy/integrations'),
    api<{ workspaces: any[] }>('/api/v1/workspaces'),
  ])
  integrations.value = iRes.integrations || []
  if (!depForm.integration_id && integrations.value.length) {
    depForm.integration_id = integrations.value[0].id
  }

  const allApps: any[] = []
  for (const ws of (wRes.workspaces || [])) {
    const aRes = await api<{ apps: any[] }>(`/api/v1/workspaces/${ws.id}/apps`)
    for (const a of (aRes.apps || [])) {
      if (a.kind === 'app') allApps.push(a)
    }
  }
  apps.value = allApps
  if (!selectedAppId.value && apps.value.length) {
    selectedAppId.value = apps.value[0].id
  }
  if (selectedAppId.value) {
    const dRes = await api<{ deployments: any[] }>(`/api/v1/apps/${selectedAppId.value}/deployments`)
    deployments.value = dRes.deployments || []
  }
}

onMounted(load)

async function addIntegration() {
  errorMsg.value = ''
  try {
    await api('/api/v1/deploy/integrations', { method: 'POST', body: JSON.stringify(intForm) })
    intForm.account_id = ''
    intForm.api_token = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function deployApp() {
  if (!selectedAppId.value) return
  errorMsg.value = ''
  notice.value = ''
  try {
    const res = await api<{ deployed_url: string }>(`/api/v1/apps/${selectedAppId.value}/deployments`, {
      method: 'POST',
      body: JSON.stringify(depForm),
    })
    notice.value = isZh.value ? `发布成功：${res.deployed_url}` : `Deployed to ${res.deployed_url}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function rollback(depId: string) {
  await api(`/api/v1/deployments/${depId}/rollback`, { method: 'POST' })
  await load()
}
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? 'App 发布到 Cloudflare Workers' : 'App Deployment (Cloudflare Workers)' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '可选发布通道：SoloAPI Core 自身零云绑定，仅帮你的用户 App 自动发布至 Cloudflare 并注入 Runtime 凭证' : 'Optional outbound publisher to Cloudflare Workers with auto-injected SOLOAPI_* runtime bindings.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '绑定 Cloudflare 账号' : 'Connect Cloudflare Account' }}</h2></template>
        <form class="space-y-3" @submit.prevent="addIntegration">
          <UInput v-model="intForm.account_id" placeholder="Cloudflare Account ID" required class="w-full" />
          <UInput v-model="intForm.api_token" type="password" placeholder="Cloudflare API Token" required class="w-full" />
          <UButton type="submit" block>{{ isZh ? '校验并加密保存' : 'Verify & Save Token' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '发布 App 到 Cloudflare' : 'Publish App to Cloudflare Workers' }}</h2></template>
        <form class="space-y-3" @submit.prevent="deployApp">
          <select v-model="selectedAppId" class="console-select w-full" @change="load">
            <option v-for="a in apps" :key="a.id" :value="a.id">{{ a.name }} ({{ a.slug }})</option>
          </select>
          <select v-model="depForm.integration_id" class="console-select w-full">
            <option v-for="i in integrations" :key="i.id" :value="i.id">CF Account: {{ i.account_id }}</option>
          </select>
          <UInput v-model="depForm.worker_name" :placeholder="isZh ? 'Worker 名称（可选）' : 'Worker Name'" class="w-full" />
          <UInput v-model="depForm.custom_domain" :placeholder="isZh ? '自定义域名（可选）' : 'Custom Domain'" class="w-full" />
          <UInput v-model="depForm.version_tag" placeholder="Version Tag" class="w-full" />
          <UButton type="submit" block :disabled="!apps.length || !integrations.length">{{ isZh ? '开始发布' : 'Deploy Worker' }}</UButton>
        </form>
      </UCard>
    </div>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '发布历史记录' : 'Deployment History' }}</h2></template>
      <div class="divide-y divide-slate-100">
        <div v-for="d in deployments" :key="d.id" class="py-3 flex items-center justify-between text-sm">
          <div>
            <div class="font-medium">{{ d.worker_name }} ({{ d.version_tag }})</div>
            <div class="text-xs text-slate-500">{{ d.deployed_url || 'pending' }}</div>
          </div>
          <div class="flex items-center gap-2">
            <UBadge :color="d.status === 'active' ? 'success' : 'neutral'" size="xs">{{ d.status }}</UBadge>
            <UButton v-if="d.status !== 'active'" size="xs" variant="soft" @click="rollback(d.id)">{{ isZh ? '回滚至此版本' : 'Rollback' }}</UButton>
          </div>
        </div>
        <p v-if="!deployments.length" class="text-sm text-slate-400 py-6 text-center">{{ isZh ? '暂无发布记录' : 'No deployments yet.' }}</p>
      </div>
    </UCard>
  </div>
</template>
