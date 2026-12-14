<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh, t } = useI18nText()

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
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '运营数据总览' : 'Operations Overview' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '按全站、Workspace 或 App（SoloAPI 门户 / 独立产品）实时下钻统计用户、订单与毛利' : 'Real-time users, revenue, and net profit sliced by Workspace and App.' }}
        </p>
      </div>
      <div class="flex gap-2">
        <select v-model="selectedWs" class="console-select" @change="onWorkspaceChange">
          <option value="">{{ t('allWorkspaces') }}</option>
          <option v-for="w in workspaces" :key="w.id" :value="w.id">{{ w.name }}</option>
        </select>
        <select v-model="selectedApp" class="console-select" @change="loadOverview">
          <option value="">{{ t('allApps') }}</option>
          <option v-for="a in apps" :key="a.id" :value="a.id">{{ a.name }} ({{ a.kind }})</option>
        </select>
      </div>
    </div>

    <div v-if="overview" class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
      <UCard>
        <div class="flex items-center justify-between">
          <div>
            <div class="text-xs text-slate-500">{{ isZh ? '累计用户数' : 'Total Users' }}</div>
            <div class="text-2xl font-bold text-slate-900 mt-1">{{ overview.total_users }}</div>
          </div>
          <div class="w-10 h-10 rounded-xl bg-blue-50 text-blue-600 flex items-center justify-center">
            <UIcon name="i-lucide-users" class="w-5 h-5" />
          </div>
        </div>
      </UCard>
      <UCard>
        <div class="flex items-center justify-between">
          <div>
            <div class="text-xs text-slate-500">{{ isZh ? '用户钱包总余额' : 'Wallet Balances' }}</div>
            <div class="text-2xl font-bold text-slate-900 mt-1">{{ formatNanoUSD(overview.total_balance_nano_usd) }}</div>
          </div>
          <div class="w-10 h-10 rounded-xl bg-emerald-50 text-emerald-600 flex items-center justify-center">
            <UIcon name="i-lucide-wallet" class="w-5 h-5" />
          </div>
        </div>
      </UCard>
      <UCard>
        <div class="flex items-center justify-between">
          <div>
            <div class="text-xs text-slate-500">{{ isZh ? '已支付订单 / 营收' : 'Paid Orders / Revenue' }}</div>
            <div class="text-2xl font-bold text-slate-900 mt-1">{{ overview.paid_orders }} / ${{ (overview.revenue_minor / 100).toFixed(2) }}</div>
          </div>
          <div class="w-10 h-10 rounded-xl bg-amber-50 text-amber-600 flex items-center justify-center">
            <UIcon name="i-lucide-credit-card" class="w-5 h-5" />
          </div>
        </div>
      </UCard>
      <UCard>
        <div class="flex items-center justify-between">
          <div>
            <div class="text-xs text-slate-500">{{ isZh ? '调用数 / 平台毛利' : 'Requests / Net Profit' }}</div>
            <div class="text-2xl font-bold text-slate-900 mt-1">{{ overview.total_requests }} / {{ formatNanoUSD(overview.total_profit_nano_usd) }}</div>
          </div>
          <div class="w-10 h-10 rounded-xl bg-indigo-50 text-indigo-600 flex items-center justify-center">
            <UIcon name="i-lucide-trending-up" class="w-5 h-5" />
          </div>
        </div>
      </UCard>
    </div>
  </div>
</template>
