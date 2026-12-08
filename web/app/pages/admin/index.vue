<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const workspaces = ref<any[]>([])
const apps = ref<any[]>([])
const selectedWs = ref('')
const selectedApp = ref('')
const overview = ref<any>(null)

async function loadWorkspaces() {
  try {
    const res = await api<{ workspaces: any[] }>('/api/v1/workspaces')
    workspaces.value = res.workspaces || []
  } catch {
    // partial admin might not have workspaces:manage
  }
}

async function onWorkspaceChange() {
  selectedApp.value = ''
  apps.value = []
  if (selectedWs.value) {
    try {
      const res = await api<{ apps: any[] }>(`/api/v1/workspaces/${selectedWs.value}/apps`)
      apps.value = res.apps || []
    } catch {
      apps.value = []
    }
  }
  await loadOverview()
}

async function loadOverview() {
  const params = new URLSearchParams()
  if (selectedWs.value) params.set('workspace_id', selectedWs.value)
  if (selectedApp.value) params.set('app_id', selectedApp.value)
  overview.value = await api(`/api/v1/analytics/overview?${params.toString()}`)
}

onMounted(async () => {
  await loadWorkspaces()
  await loadOverview()
})
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <h1 class="text-2xl font-bold">Operations Overview</h1>
      <div class="flex gap-2">
        <select v-model="selectedWs" class="border rounded px-3 py-1.5 text-sm bg-white dark:bg-gray-900" @change="onWorkspaceChange">
          <option value="">All Workspaces</option>
          <option v-for="w in workspaces" :key="w.id" :value="w.id">{{ w.name }}</option>
        </select>
        <select v-model="selectedApp" class="border rounded px-3 py-1.5 text-sm bg-white dark:bg-gray-900" @change="loadOverview">
          <option value="">All Apps</option>
          <option v-for="a in apps" :key="a.id" :value="a.id">{{ a.name }} ({{ a.kind }})</option>
        </select>
      </div>
    </div>

    <div v-if="overview" class="grid grid-cols-1 md:grid-cols-4 gap-4">
      <UCard>
        <div class="text-xs text-gray-500">Total Users</div>
        <div class="text-2xl font-bold mt-1">{{ overview.total_users }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-gray-500">Wallet Balances</div>
        <div class="text-2xl font-bold mt-1">{{ formatNanoUSD(overview.total_balance_nano_usd) }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-gray-500">Paid Orders / Revenue</div>
        <div class="text-2xl font-bold mt-1">{{ overview.paid_orders }} / ${{ (overview.revenue_minor / 100).toFixed(2) }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-gray-500">Requests / Net Profit</div>
        <div class="text-2xl font-bold mt-1">{{ overview.total_requests }} / {{ formatNanoUSD(overview.total_profit_nano_usd) }}</div>
      </UCard>
    </div>
  </div>
</template>
