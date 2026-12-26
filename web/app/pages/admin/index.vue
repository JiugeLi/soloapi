<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh, t } = useI18nText()

const workspaces = ref<any[]>([])
const apps = ref<any[]>([])
const selectedWs = ref('')
const selectedApp = ref('')
const overview = ref<any>(null)
const rollups = ref<any[]>([])
const loading = ref(false)
const rebuilding = ref(false)
const loadError = ref('')
const rebuildNotice = ref('')

function formatMinor(amountMinor: number, currency: string) {
  const code = (currency || 'USD').toUpperCase()
  const value = (Number(amountMinor || 0) / 100).toFixed(2)
  if (code === 'CNY') return `¥${value} CNY`
  if (code === 'USD') return `$${value} USD`
  return `${value} ${code}`
}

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
  loading.value = true
  loadError.value = ''
  try {
    const params = new URLSearchParams()
    if (selectedWs.value) params.set('workspace_id', selectedWs.value)
    if (selectedApp.value) params.set('app_id', selectedApp.value)
    const [ov, rp] = await Promise.all([
      api(`/api/v1/analytics/overview?${params.toString()}`),
      api<{ rollups: any[] }>(`/api/v1/analytics/rollups?${params.toString()}`),
    ])
    overview.value = ov
    rollups.value = rp.rollups || []
  } catch (e: any) {
    loadError.value = e?.message || String(e)
  } finally {
    loading.value = false
  }
}

async function rebuildRollups() {
  rebuilding.value = true
  loadError.value = ''
  rebuildNotice.value = ''
  try {
    const res = await api<any>('/api/v1/analytics/rollups/rebuild', {
      method: 'POST',
      body: JSON.stringify(selectedWs.value ? { workspace_id: selectedWs.value } : {}),
    })
    rebuildNotice.value = isZh.value
      ? `已更新 ${res.buckets_updated} 条小时汇总（请求 ${res.total_requests} 条，账本差额 ${formatNanoUSD(res.reconciled_diff_nano_usd, 6)}）`
      : `Rebuilt ${res.buckets_updated} hourly records (${res.total_requests} requests, ledger diff ${formatNanoUSD(res.reconciled_diff_nano_usd, 6)})`
    await loadOverview()
  } catch (e: any) {
    loadError.value = e?.message || String(e)
  } finally {
    rebuilding.value = false
  }
}

onMounted(async () => {
  await loadWorkspaces()
  await loadOverview()
})
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '数据总览' : 'Overview' }}</h1>
      <div class="flex flex-wrap gap-2">
        <select v-model="selectedWs" class="console-select" @change="onWorkspaceChange">
          <option value="">{{ t('allWorkspaces') }}</option>
          <option v-for="w in workspaces" :key="w.id" :value="w.id">{{ w.name }}</option>
        </select>
        <select v-model="selectedApp" class="console-select" @change="loadOverview">
          <option value="">{{ t('allApps') }}</option>
          <option v-for="a in apps" :key="a.id" :value="a.id">{{ a.name }} ({{ a.kind }})</option>
        </select>
        <UButton variant="outline" color="neutral" icon="i-lucide-refresh-cw" :loading="loading" @click="loadOverview">
          {{ isZh ? '刷新' : 'Refresh' }}
        </UButton>
        <UButton variant="soft" color="primary" icon="i-lucide-calculator" :loading="rebuilding" @click="rebuildRollups">
          {{ isZh ? '重算小时汇总' : 'Recalculate hourly usage' }}
        </UButton>
      </div>
    </div>

    <UAlert v-if="rebuildNotice" color="success" :title="rebuildNotice" />
    <UAlert v-if="loadError" color="error" :title="isZh ? '加载运营总览失败' : 'Failed to load overview'" :description="loadError" />

    <div v-if="loading && !overview" class="text-sm text-slate-500 py-8 text-center">
      {{ isZh ? '正在加载统计数据…' : 'Loading analytics overview…' }}
    </div>

    <template v-if="overview">
      <div class="grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-4 gap-4">
        <UCard>
          <div class="flex items-center justify-between">
            <div>
              <div class="text-xs text-slate-500">{{ isZh ? '用户数' : 'Total Users' }}</div>
              <div class="text-2xl font-bold tabular-nums break-all text-slate-900 mt-1">{{ overview.total_users }}</div>
            </div>
            <div class="w-10 h-10 rounded-xl bg-blue-50 text-blue-600 flex items-center justify-center">
              <UIcon name="i-lucide-users" class="w-5 h-5" />
            </div>
          </div>
        </UCard>
        <UCard>
          <div class="flex items-center justify-between">
            <div>
              <div class="text-xs text-slate-500">{{ isZh ? '钱包余额' : 'Wallet Balances' }}</div>
              <div class="text-2xl font-bold tabular-nums break-all text-slate-900 mt-1">{{ formatNanoUSD(overview.total_balance_nano_usd) }}</div>
            </div>
            <div class="w-10 h-10 rounded-xl bg-emerald-50 text-emerald-600 flex items-center justify-center">
              <UIcon name="i-lucide-wallet" class="w-5 h-5" />
            </div>
          </div>
        </UCard>
        <UCard>
          <div class="flex items-center justify-between">
            <div>
              <div class="text-xs text-slate-500">{{ isZh ? '调用费用' : 'Usage charges' }}</div>
              <div class="text-2xl font-bold tabular-nums break-all text-slate-900 mt-1">
                {{ formatNanoUSD(overview.total_charge_nano_usd, 6) }}
              </div>
              <div class="text-xs text-slate-500 mt-0.5">
                {{ isZh ? '成本' : 'Cost' }} {{ formatNanoUSD(overview.total_cost_nano_usd, 6) }} ·
                {{ isZh ? '已结算' : 'Settled' }} {{ formatNanoUSD(overview.ledger_settled_nano_usd, 6) }}
              </div>
            </div>
            <div class="w-10 h-10 rounded-xl bg-amber-50 text-amber-600 flex items-center justify-center">
              <UIcon name="i-lucide-credit-card" class="w-5 h-5" />
            </div>
          </div>
        </UCard>
        <UCard>
          <div class="flex items-center justify-between">
            <div>
              <div class="text-xs text-slate-500">{{ isZh ? '毛利' : 'Gross profit' }}</div>
              <div class="text-2xl font-bold tabular-nums break-all text-slate-900 mt-1">{{ formatNanoUSD(overview.total_profit_nano_usd, 6) }}</div>
              <div class="text-xs text-slate-500 mt-1">{{ isZh ? '请求数' : 'Requests' }} {{ overview.total_requests }}</div>
              <div v-if="overview.total_undercollected_nano_usd > 0" class="text-xs text-amber-600 mt-0.5">
                {{ isZh ? '未足额收回' : 'Undercollected' }}: {{ formatNanoUSD(overview.total_undercollected_nano_usd, 6) }}
              </div>
            </div>
            <div class="w-10 h-10 rounded-xl bg-indigo-50 text-indigo-600 flex items-center justify-center">
              <UIcon name="i-lucide-trending-up" class="w-5 h-5" />
            </div>
          </div>
        </UCard>
      </div>

      <p v-if="overview.unknown_cost_requests > 0" class="text-sm text-amber-700" role="status">
        {{ isZh
          ? `${overview.unknown_cost_requests} 条请求成本未知，成本为下限，毛利为上限。`
          : `Missing costs for ${overview.unknown_cost_requests} requests. Cost is a lower bound and gross profit is an upper bound.` }}
      </p>

      <UCard>
        <template #header>
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h2 class="font-semibold text-slate-900">{{ isZh ? '营收与退款' : 'Revenue & refunds' }}</h2>
            <UBadge color="neutral" variant="subtle" size="sm">
              {{ isZh ? '已支付订单' : 'Paid orders' }}: {{ overview.paid_orders }}
            </UBadge>
          </div>
        </template>

        <div class="overflow-x-auto">
          <table class="text-sm text-left">
            <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
              <tr>
                <th class="px-4 py-2.5">{{ isZh ? '币种' : 'Currency' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '已支付订单' : 'Orders' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '总收款' : 'Gross Payments' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '退款（笔数）' : 'Refunds (Count)' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '净营收' : 'Net Revenue' }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100">
              <tr v-for="cr in (overview.currency_revenues || [])" :key="cr.currency">
                <td class="px-4 py-2.5 font-mono font-semibold text-slate-800">{{ cr.currency }}</td>
                <td class="px-4 py-2.5 text-slate-600">{{ cr.paid_orders }}</td>
                <td class="px-4 py-2.5 font-medium text-slate-800">{{ formatMinor(cr.gross_payment_minor, cr.currency) }}</td>
                <td class="px-4 py-2.5 text-rose-600">{{ formatMinor(cr.refunded_minor, cr.currency) }} ({{ cr.refund_count }})</td>
                <td class="px-4 py-2.5 font-semibold text-emerald-700">{{ formatMinor(cr.net_revenue_minor, cr.currency) }}</td>
              </tr>
              <tr v-if="!overview.currency_revenues?.length">
                <td colspan="5" class="px-4 py-6 text-center text-slate-400 text-xs">
                  {{ isZh ? '暂无已支付订单' : 'No paid orders' }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </UCard>

      <!-- Hourly Rollups -->
      <UCard>
        <template #header>
          <div class="flex items-center justify-between">
            <h2 class="font-semibold text-slate-900">{{ isZh ? '每小时用量' : 'Hourly usage' }}</h2>
          </div>
        </template>
        <div class="overflow-x-auto">
          <table class="text-sm text-left">
            <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
              <tr>
                <th class="px-4 py-2.5">{{ isZh ? '时间' : 'Hour' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '能力类型' : 'Kind' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '请求数（失败）' : 'Requests (Errors)' }}</th>
                <th class="px-4 py-2.5">Tokens (In/Out)</th>
                <th class="px-4 py-2.5">{{ isZh ? '计费' : 'Charge' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '成本' : 'Cost' }}</th>
                <th class="px-4 py-2.5">{{ isZh ? '毛利' : 'Profit' }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100">
              <tr v-for="r in rollups.slice(0, 24)" :key="`${r.bucket_hour}-${r.app_id}-${r.capability_kind}`">
                <td class="px-4 py-2.5 text-xs text-slate-600 whitespace-nowrap">{{ new Date(r.bucket_hour).toLocaleString() }}</td>
                <td class="px-4 py-2.5 font-mono text-xs">{{ r.capability_kind }}</td>
                <td class="px-4 py-2.5 text-xs">{{ r.request_count }} <span v-if="r.error_count > 0" class="text-rose-600">({{ r.error_count }})</span></td>
                <td class="px-4 py-2.5 text-xs text-slate-600">{{ r.input_tokens }} / {{ r.output_tokens }}</td>
                <td class="px-4 py-2.5 text-xs font-medium">{{ formatNanoUSD(r.charge_nano_usd, 6) }}</td>
                <td class="px-4 py-2.5 text-xs text-slate-600">
                  {{ formatNanoUSD(r.cost_nano_usd, 6) }}
                  <span v-if="r.unknown_cost_requests > 0" class="block text-[10px] text-amber-600">
                    {{ isZh ? `${r.unknown_cost_requests} 条成本未知` : `${r.unknown_cost_requests} unknown` }}
                  </span>
                </td>
                <td class="px-4 py-2.5 text-xs font-semibold text-emerald-700">{{ formatNanoUSD(r.profit_nano_usd, 6) }}</td>
              </tr>
              <tr v-if="!rollups.length">
                <td colspan="7" class="px-4 py-6 text-center text-slate-400 text-xs">
                  {{ isZh ? '暂无用量数据' : 'No hourly usage yet' }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </UCard>
    </template>
  </div>
</template>
