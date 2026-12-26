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
const showRevenue = ref(false)
const focusedRow = ref<number | null>(null)
const visibleRows = computed(() => rollups.value.slice(0, 24))
const peakRequests = computed(() => Math.max(1, ...visibleRows.value.map(row => row.request_count)))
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
    focusedRow.value = null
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
  <div class="space-y-5">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '数据总览' : 'Overview' }}</h1>
      <div class="flex flex-wrap gap-2">
        <select v-model="selectedWs" class="console-select max-w-full" @change="onWorkspaceChange">
          <option value="">{{ t('allWorkspaces') }}</option>
          <option v-for="w in workspaces" :key="w.id" :value="w.id">{{ w.name }}</option>
        </select>
        <select v-model="selectedApp" class="console-select max-w-full" @change="loadOverview">
          <option value="">{{ t('allApps') }}</option>
          <option v-for="a in apps" :key="a.id" :value="a.id">{{ a.name }} ({{ a.kind }})</option>
        </select>
        <UButton variant="outline" color="neutral" icon="i-lucide-refresh-cw" :loading="loading" @click="loadOverview">
          {{ isZh ? '刷新' : 'Refresh' }}
        </UButton>
      </div>
    </div>

    <UAlert v-if="rebuildNotice" color="success" :title="rebuildNotice" />
    <UAlert v-if="loadError" color="error" :title="isZh ? '加载运营总览失败' : 'Failed to load overview'" :description="loadError" />

    <div v-if="loading && !overview" class="text-sm text-slate-500 py-8 text-center">
      {{ isZh ? '正在加载统计数据…' : 'Loading analytics overview…' }}
    </div>

    <template v-if="overview">
      <section class="panel tabular-nums">
        <div class="grid lg:grid-cols-[1.65fr_1fr]">
          <div class="signal">
            <div>
              <div class="text-sm text-stone-300">{{ isZh ? '总请求数' : 'Total requests' }}</div>
              <strong class="text-4xl sm:text-5xl tracking-tight">{{ overview.total_requests.toLocaleString() }}</strong>
            </div>
            <div v-if="visibleRows.length" class="min-w-0">
              <div class="text-xs mb-3 text-stone-300 truncate">
                <template v-if="focusedRow !== null && visibleRows[focusedRow]">
                  {{ new Date(visibleRows[focusedRow].bucket_hour).toLocaleString() }} · {{ visibleRows[focusedRow].capability_kind }} · {{ visibleRows[focusedRow].request_count }}
                </template>
                <template v-else>{{ isZh ? '请求量 · 最近 ' + visibleRows.length + ' 条汇总' : 'Requests · Latest ' + visibleRows.length + ' entries' }}</template>
              </div>
              <div class="meter" @mouseleave="focusedRow = null">
                <button v-for="(row, i) in visibleRows" :key="i" type="button"
                  :aria-label="new Date(row.bucket_hour).toLocaleString() + ' ' + row.capability_kind + ' ' + row.request_count"
                  @mouseenter="focusedRow = i" @focus="focusedRow = i" @blur="focusedRow = null" @click="focusedRow = i">
                  <span :class="{ lit: focusedRow === i }" :style="{ height: (100 * row.request_count / peakRequests) + '%' }" />
                </button>
              </div>
            </div>
          </div>
          <dl class="px-5 py-2 divide-y divide-slate-100 self-center">
            <div v-for="metric in [
              [isZh ? '用户数' : 'Users', overview.total_users],
              [isZh ? '钱包余额' : 'Wallet balance', formatNanoUSD(overview.total_balance_nano_usd)],
              [isZh ? '毛利' : 'Gross profit', formatNanoUSD(overview.total_profit_nano_usd, 6)],
            ]" :key="metric[0]" class="flex flex-wrap items-center justify-between gap-1 py-2">
              <dt class="text-sm text-slate-500">{{ metric[0] }}</dt>
              <dd class="text-lg font-semibold tracking-tight wrap-anywhere">{{ metric[1] }}</dd>
            </div>
          </dl>
        </div>
        <div class="flex flex-wrap gap-x-6 gap-y-2 border-t border-slate-100 px-4 sm:px-6 py-3 text-sm text-slate-600">
          <span>{{ isZh ? '调用费用' : 'Usage charges' }} {{ formatNanoUSD(overview.total_charge_nano_usd, 6) }}</span>
          <span>{{ isZh ? '成本' : 'Cost' }} {{ formatNanoUSD(overview.total_cost_nano_usd, 6) }}</span>
          <span>{{ isZh ? '已结算' : 'Settled' }} {{ formatNanoUSD(overview.ledger_settled_nano_usd, 6) }}</span>
          <span v-if="overview.total_undercollected_nano_usd > 0" class="text-amber-700">{{ isZh ? '未足额收回' : 'Undercollected' }} {{ formatNanoUSD(overview.total_undercollected_nano_usd, 6) }}</span>
          <span v-if="overview.unknown_cost_requests > 0" role="status" class="text-amber-700 text-xs self-center">
            {{ isZh ? `${overview.unknown_cost_requests} 条请求成本未知，成本为下限，毛利为上限。` : `Missing costs for ${overview.unknown_cost_requests} requests. Cost is a lower bound and gross profit is an upper bound.` }}
          </span>
        </div>
      </section>

      <section class="panel">
        <div class="flex flex-wrap items-center justify-between px-4 gap-x-3 border-b border-slate-200">
          <div class="flex gap-5 text-sm font-medium">
            <button :aria-pressed="!showRevenue" @click="showRevenue = false">{{ isZh ? '每小时用量' : 'Hourly usage' }}</button>
            <button :aria-pressed="showRevenue" @click="showRevenue = true">{{ isZh ? '营收与退款' : 'Revenue & refunds' }}</button>
          </div>
          <UButton v-if="!showRevenue" size="sm" variant="ghost" color="neutral" icon="i-lucide-calculator" :loading="rebuilding" @click="rebuildRollups">
            {{ isZh ? '重算小时汇总' : 'Recalculate hourly usage' }}
          </UButton>
          <span v-else class="text-sm text-slate-500">{{ isZh ? '已支付订单' : 'Paid orders' }} · {{ overview.paid_orders }}</span>
        </div>
        <div v-if="showRevenue" class="overflow-x-auto">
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
        <div v-else class="overflow-x-auto">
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
              <tr v-for="(r, i) in visibleRows" :class="{ selected: focusedRow === i }" @mouseenter="focusedRow = i" @mouseleave="focusedRow = null" :key="`${r.bucket_hour}-${r.workspace_id}-${r.app_id}-${r.capability_kind}`">
                <td class="px-4 py-2.5 text-xs text-slate-600 whitespace-nowrap">{{ new Date(r.bucket_hour).toLocaleString(isZh ? 'zh-CN' : 'en-GB', { dateStyle: 'short', timeStyle: 'short' }) }}</td>
                <td class="px-4 py-2.5 font-mono text-xs">{{ r.capability_kind }}</td>
                <td class="px-4 py-2.5 text-xs"><span class="inline-block w-16 h-1.5 bg-slate-100 rounded-full mr-3 align-middle" aria-hidden="true"><span class="block h-full bg-[#ed542b] rounded-full" :style="{ width: (100 * r.request_count / peakRequests) + '%' }" /></span>{{ r.request_count }} <span v-if="r.error_count > 0" class="text-rose-600">({{ r.error_count }})</span></td>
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
      </section>
    </template>
  </div>
</template>

<style scoped>
.panel {
  background: white;
  border: 1px solid #deddd4;
  border-radius: 9px;
  overflow: hidden;
}
button[aria-pressed] {
  padding: 1rem 0;
  border-bottom: 2px solid transparent;
  color: #57564f;
  cursor: pointer;
}
button[aria-pressed="true"] {
  color: #b93715;
  border-color: currentColor;
}
table {
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
}
th:not(:first-child), td:not(:first-child) {
  text-align: right;
}
.signal {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr);
  align-items: center;
  gap: clamp(1rem, 3vw, 3rem);
  padding: 1.5rem;
  color: white;
  background: #24241f;
}
.meter {
  display: flex;
  flex-direction: row-reverse;
  height: 72px;
  background: repeating-linear-gradient(to top, #ffffff18 0 1px, transparent 1px 18px);
}
.meter button {
  flex: 1;
  display: flex;
  align-items: end;
  justify-content: center;
  cursor: pointer;
}
.meter span {
  width: 82%;
  max-width: 40px;
  background: repeating-linear-gradient(to top, #ff6338 0 4px, transparent 4px 6px);
}
.meter .lit {
  background-color: #ffd5a5;
  background-image: none;
}
tr.selected {
  background: #fff0e4;
}
@media (max-width: 600px) {
  .signal {
    grid-template-columns: 1fr;
    padding: 1rem;
  }
}
</style>
