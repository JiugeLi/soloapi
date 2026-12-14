<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()
const route = useRoute()
const workspaceId = computed(() => typeof route.query.workspace_id === 'string' ? route.query.workspace_id : '')

const logs = ref<any[]>([])
const loading = ref(false)
const loadError = ref('')
const searchQuery = ref('')
const kindFilter = ref<'all' | 'model' | 'tool' | 'mcp' | 'agent'>('all')
const statusFilter = ref<'all' | 'success' | 'error'>('all')
const providerFilter = ref('')

const detailsOpen = ref(false)
const selectedLog = ref<any>(null)
let activeLoad: AbortController | undefined

async function load() {
  activeLoad?.abort()
  const controller = new AbortController()
  activeLoad = controller
  loading.value = true
  loadError.value = ''
  try {
    const query = new URLSearchParams({ limit: '200' })
    if (workspaceId.value) query.set('workspace_id', workspaceId.value)
    const res = await api<{ logs: any[] }>(`/api/v1/request-logs?${query}`, { signal: controller.signal })
    if (!controller.signal.aborted) logs.value = res.logs || []
  } catch (error) {
    if (!controller.signal.aborted) loadError.value = error instanceof Error ? error.message : String(error)
  } finally {
    if (activeLoad === controller) loading.value = false
  }
}

onMounted(() => {
  watch(workspaceId, () => {
    logs.value = []
    detailsOpen.value = false
    void load()
  }, { immediate: true })
})
onBeforeUnmount(() => activeLoad?.abort())

const formatLogAmount = (amount: number) => formatNanoUSD(amount, 9)

const filtered = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  const prov = providerFilter.value.trim().toLowerCase()
  return logs.value.filter((l) => {
    if (kindFilter.value !== 'all' && l.capability_kind !== kindFilter.value) return false
    if (statusFilter.value === 'success' && (l.status_code < 200 || l.status_code >= 400)) return false
    if (statusFilter.value === 'error' && l.status_code < 400) return false
    if (prov && !(l.provider_slug || '').toLowerCase().includes(prov)) return false
    if (q) {
      const hay = `${l.request_id} ${l.capability_slug} ${l.task_id || ''} ${l.error_message || ''}`.toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })
})

const stats = computed(() => {
  const list = filtered.value
  const total = list.length
  const okCount = list.filter(l => l.status_code >= 200 && l.status_code < 400).length
  const successRate = total > 0 ? ((okCount / total) * 100).toFixed(1) : '0.0'
  const chargeNano = list.reduce((s, l) => s + Number(l.charge_nano_usd || 0), 0)
  const costNano = list.reduce((s, l) => s + Number(l.cost_nano_usd || 0), 0)
  const profitNano = list.reduce((s, l) => s + Number(l.profit_nano_usd || 0), 0)
  const avgLatency = total > 0 ? Math.round(list.reduce((s, l) => s + Number(l.latency_ms || 0), 0) / total) : 0
  return { total, successRate, chargeNano, costNano, profitNano, avgLatency }
})

function openDetails(l: any) {
  selectedLog.value = l
  detailsOpen.value = true
}
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '请求记录' : 'Gateway Request Logs' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '按能力类型、状态、供应商筛选调用明细；点击任意行查看完整耗时、Task 归因与成本毛利' : 'Inspect gateway requests, latency, token usage, cost, and net profit.' }}
        </p>
      </div>
      <UButton variant="outline" color="neutral" icon="i-lucide-refresh-cw" :loading="loading" @click="load">
        {{ isZh ? '刷新记录' : 'Refresh' }}
      </UButton>
    </div>

    <UAlert
      v-if="loadError"
      color="error"
      :title="isZh ? '请求日志加载失败' : 'Could not load request logs'"
      :description="loadError"
    />

    <!-- 5 KPI Cards -->
    <div class="grid grid-cols-2 lg:grid-cols-5 gap-4">
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '当前记录数' : 'Total Requests' }}</div>
        <div class="text-xl font-bold text-slate-900 mt-1">{{ stats.total }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '成功率' : 'Success Rate' }}</div>
        <div class="text-xl font-bold text-emerald-600 mt-1">{{ stats.successRate }}%</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '用户扣费总额' : 'Total Charged' }}</div>
        <div class="text-xl font-bold text-slate-900 mt-1">{{ formatLogAmount(stats.chargeNano) }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '上游成本 / 净毛利' : 'Cost / Profit' }}</div>
        <div class="text-sm font-semibold text-slate-800 mt-1.5">
          {{ formatLogAmount(stats.costNano) }} / <span class="text-emerald-600">{{ formatLogAmount(stats.profitNano) }}</span>
        </div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '平均总耗时' : 'Avg Latency' }}</div>
        <div class="text-xl font-bold text-blue-600 mt-1">{{ stats.avgLatency }} ms</div>
      </UCard>
    </div>

    <!-- Filters -->
    <UCard>
      <div class="flex flex-wrap items-center gap-3">
        <UInput v-model="searchQuery" icon="i-lucide-search" :placeholder="isZh ? '搜索请求ID / 模型 / TaskID...' : 'Search request / model...'" class="w-60" />
        <UInput v-model="providerFilter" :placeholder="isZh ? '筛选供应商 Slug' : 'Provider slug'" class="w-44" />
        <select v-model="kindFilter" class="console-select">
          <option value="all">{{ isZh ? '全部能力类型' : 'All Kinds' }}</option>
          <option value="model">model</option>
          <option value="tool">tool</option>
          <option value="mcp">mcp</option>
          <option value="agent">agent</option>
        </select>
        <select v-model="statusFilter" class="console-select">
          <option value="all">{{ isZh ? '全部状态' : 'All Statuses' }}</option>
          <option value="success">{{ isZh ? '成功 (2xx/3xx)' : 'Success' }}</option>
          <option value="error">{{ isZh ? '失败 (4xx/5xx)' : 'Error' }}</option>
        </select>
      </div>
    </UCard>

    <!-- Table -->
    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '时间' : 'Time' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '能力 / 模型' : 'Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '供应商' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">Tokens (In/Out)</th>
              <th class="px-4 py-2.5">{{ isZh ? '收费' : 'Charge' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '毛利' : 'Profit' }}</th>
              <th class="px-4 py-2.5">TTFB / Total</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr
              v-for="l in filtered"
              :key="l.id"
              class="hover:bg-blue-50/40 cursor-pointer"
              @click="openDetails(l)"
            >
              <td class="px-4 py-3 text-xs text-slate-500 whitespace-nowrap">{{ new Date(l.created_at).toLocaleString() }}</td>
              <td class="px-4 py-3 font-mono text-xs">
                <div class="font-medium">{{ l.capability_kind }}:{{ l.capability_slug }}</div>
                <div class="max-w-52 truncate text-slate-500" :title="l.request_id">{{ l.request_id }}</div>
              </td>
              <td class="px-4 py-3 text-xs">{{ l.provider_slug || '-' }}</td>
              <td class="px-4 py-3"><UBadge :color="l.status_code < 400 ? 'success' : 'error'" size="xs">{{ l.status_code }}</UBadge></td>
              <td class="px-4 py-3 text-xs">{{ l.input_tokens }} / {{ l.output_tokens }}</td>
              <td class="px-4 py-3 font-medium text-xs">{{ formatLogAmount(l.charge_nano_usd) }}</td>
              <td class="px-4 py-3 text-emerald-600 font-medium text-xs">{{ formatLogAmount(l.profit_nano_usd) }}</td>
              <td class="px-4 py-3 text-xs text-slate-500">{{ l.ttfb_ms }}ms / {{ l.latency_ms }}ms</td>
            </tr>
            <tr v-if="loading && !logs.length">
              <td colspan="8" class="px-4 py-10 text-center text-slate-400">
                {{ isZh ? '正在加载请求日志…' : 'Loading request logs…' }}
              </td>
            </tr>
            <tr v-else-if="!loading && !loadError && !filtered.length">
              <td colspan="8" class="px-4 py-10 text-center text-slate-400">
                {{
                  logs.length
                    ? (isZh ? '暂无符合条件的请求记录' : 'No matching request logs.')
                    : (isZh ? '当前工作空间暂无网关请求记录' : 'This workspace has no gateway request logs yet.')
                }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Request Detail Modal -->
    <UModal v-model:open="detailsOpen" :title="isZh ? '请求详情' : 'Request Details'">
      <template #body>
        <div v-if="selectedLog" class="space-y-3 text-sm">
          <div class="grid grid-cols-2 gap-3 bg-slate-50 p-3 rounded-lg text-xs">
            <div><span class="text-slate-400">Request ID:</span> <span class="font-mono break-all">{{ selectedLog.request_id }}</span></div>
            <div><span class="text-slate-400">Task ID:</span> <span class="font-mono break-all">{{ selectedLog.task_id || '-' }}</span></div>
            <div><span class="text-slate-400">Capability:</span> <span class="font-mono">{{ selectedLog.capability_kind }}:{{ selectedLog.capability_slug }}</span></div>
            <div><span class="text-slate-400">Provider:</span> <span>{{ selectedLog.provider_slug || '-' }}</span></div>
            <div><span class="text-slate-400">Status:</span> <span>HTTP {{ selectedLog.status_code }}</span></div>
            <div><span class="text-slate-400">Latency:</span> <span>TTFB {{ selectedLog.ttfb_ms }}ms / Total {{ selectedLog.latency_ms }}ms</span></div>
            <div><span class="text-slate-400">Tokens:</span> <span>In {{ selectedLog.input_tokens }} / Out {{ selectedLog.output_tokens }}</span></div>
            <div><span class="text-slate-400">Charge / Cost:</span> <span>{{ formatLogAmount(selectedLog.charge_nano_usd) }} / {{ formatLogAmount(selectedLog.cost_nano_usd) }}</span></div>
          </div>
          <UAlert v-if="selectedLog.error_message" color="error" :title="selectedLog.error_message" />
        </div>
      </template>
    </UModal>
  </div>
</template>
