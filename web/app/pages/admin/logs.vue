<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, token, workspaceSlug, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()
const route = useRoute()
const workspaceId = computed(() => typeof route.query.workspace_id === 'string' ? route.query.workspace_id : '')

const logs = ref<any[]>([])
const summary = ref<any>({
  total: 0,
  success_count: 0,
  error_count: 0,
  total_charge_nano_usd: 0,
  total_cost_nano_usd: 0,
  unknown_cost_requests: 0,
  cost_complete: true,
  total_profit_nano_usd: 0,
  avg_latency_ms: 0,
})
const total = ref(0)
const limit = ref(50)
const offset = ref(0)
const hasMore = ref(false)
const loading = ref(false)
const loadError = ref('')
const exportError = ref('')

const searchQuery = ref('')
const providerFilter = ref('')
const modelFilter = ref('')
const kindFilter = ref<'all' | 'model' | 'tool' | 'mcp' | 'agent'>('all')
const statusFilter = ref<'all' | 'success' | 'error'>('all')
const fromDate = ref('')
const toDate = ref('')

const detailsOpen = ref(false)
const selectedLog = ref<any>(null)
const hasCapture = ref(false)
const captureData = ref<any>(null)
const captureLoading = ref(false)
const captureError = ref('')

let activeLoad: AbortController | undefined
let requestSeq = 0
let filterTimer: ReturnType<typeof setTimeout> | undefined

function buildQueryParams(forExport = false): URLSearchParams {
  const query = new URLSearchParams()
  if (workspaceId.value) query.set('workspace_id', workspaceId.value)
  if (!forExport) {
    query.set('limit', String(limit.value))
    query.set('offset', String(offset.value))
  }
  if (searchQuery.value.trim()) query.set('q', searchQuery.value.trim())
  if (providerFilter.value.trim()) query.set('provider', providerFilter.value.trim())
  if (modelFilter.value.trim()) query.set('model', modelFilter.value.trim())
  if (kindFilter.value !== 'all') query.set('kind', kindFilter.value)
  if (statusFilter.value !== 'all') query.set('status', statusFilter.value)
  if (fromDate.value) query.set('from', new Date(fromDate.value).toISOString())
  if (toDate.value) query.set('to', new Date(toDate.value).toISOString())
  return query
}

async function load() {
  activeLoad?.abort()
  const controller = new AbortController()
  activeLoad = controller
  const seq = ++requestSeq
  loading.value = true
  loadError.value = ''
  try {
    const query = buildQueryParams(false)
    const res = await api<{
      logs: any[]
      total: number
      has_more: boolean
      summary: any
    }>(`/api/v1/request-logs?${query.toString()}`, { signal: controller.signal })
    if (controller.signal.aborted || seq !== requestSeq) return
    logs.value = res.logs || []
    total.value = Number(res.total || 0)
    hasMore.value = Boolean(res.has_more)
    if (res.summary) summary.value = res.summary
  } catch (error) {
    if (!controller.signal.aborted && seq === requestSeq) {
      loadError.value = error instanceof Error ? error.message : String(error)
    }
  } finally {
    if (seq === requestSeq) loading.value = false
  }
}

function triggerFilterReload(immediate = false) {
  offset.value = 0
  if (filterTimer) clearTimeout(filterTimer)
  if (immediate) {
    void load()
    return
  }
  filterTimer = setTimeout(() => {
    void load()
  }, 150)
}

function nextPage() {
  if (!hasMore.value) return
  offset.value += limit.value
  void load()
}

function prevPage() {
  if (offset.value <= 0) return
  offset.value = Math.max(0, offset.value - limit.value)
  void load()
}

async function exportLogs(format: 'csv' | 'jsonl') {
  exportError.value = ''
  try {
    const query = buildQueryParams(true)
    query.set('format', format)
    const headers: Record<string, string> = {}
    if (token.value) headers.Authorization = `Bearer ${token.value}`
    if (workspaceSlug.value) headers['X-SoloAPI-Admin-Workspace'] = workspaceSlug.value
    const res = await fetch(`/api/v1/request-logs/export?${query.toString()}`, { headers })
    if (!res.ok) throw new Error(`Export failed (HTTP ${res.status})`)
    const blob = await res.blob()
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `soloapi-request-logs.${format}`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
  } catch (e: any) {
    exportError.value = e?.message || String(e)
  }
}

onMounted(() => {
  watch(workspaceId, () => {
    logs.value = []
    offset.value = 0
    detailsOpen.value = false
    void load()
  }, { immediate: true })
})
onBeforeUnmount(() => {
  if (filterTimer) clearTimeout(filterTimer)
  activeLoad?.abort()
})

const formatLogAmount = (amount: number) => formatNanoUSD(amount, 9)

const stats = computed(() => {
  const s = summary.value || {}
  const t = Number(s.total || 0)
  const ok = Number(s.success_count || 0)
  const successRate = t > 0 ? ((ok / t) * 100).toFixed(1) : '0.0'
  return {
    total: t,
    successRate,
    chargeNano: Number(s.total_charge_nano_usd || 0),
    costNano: Number(s.total_cost_nano_usd || 0),
    unknownCost: Number(s.unknown_cost_requests || 0),
    profitNano: Number(s.total_profit_nano_usd || 0),
    avgLatency: Number(s.avg_latency_ms || 0),
  }
})

async function openDetails(l: any) {
  selectedLog.value = l
  hasCapture.value = false
  captureData.value = null
  captureError.value = ''
  detailsOpen.value = true
  try {
    const res = await api<{ log: any; has_capture: boolean }>(`/api/v1/request-logs/${encodeURIComponent(l.request_id || l.id)}`)
    if (res.log) selectedLog.value = res.log
    hasCapture.value = Boolean(res.has_capture)
  } catch {
    // keep table row data
  }
}

async function loadCapture() {
  if (!selectedLog.value) return
  captureLoading.value = true
  captureError.value = ''
  try {
    const res = await api<{ capture: any }>(`/api/v1/request-logs/${encodeURIComponent(selectedLog.value.request_id)}/capture`)
    captureData.value = res.capture
  } catch (e: any) {
    captureError.value = e?.message || String(e)
  } finally {
    captureLoading.value = false
  }
}
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '请求记录' : 'Gateway Request Logs' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '服务端索引分页、多维筛选、脱敏导出与可选会话抓包查看' : 'Server-indexed filtering, pagination, redacted export, and optional session capture inspection.' }}
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <UButton variant="outline" color="neutral" size="sm" icon="i-lucide-download" @click="exportLogs('csv')">
          CSV
        </UButton>
        <UButton variant="outline" color="neutral" size="sm" icon="i-lucide-file-json" @click="exportLogs('jsonl')">
          JSONL
        </UButton>
        <UButton variant="outline" color="neutral" icon="i-lucide-refresh-cw" :loading="loading" @click="load">
          {{ isZh ? '刷新记录' : 'Refresh' }}
        </UButton>
      </div>
    </div>

    <UAlert
      v-if="loadError"
      color="error"
      :title="isZh ? '请求日志加载失败' : 'Could not load request logs'"
      :description="loadError"
    />
    <UAlert v-if="exportError" color="error" :title="exportError" />

    <!-- 5 KPI Cards -->
    <div class="grid grid-cols-2 lg:grid-cols-5 gap-4">
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '匹配记录数' : 'Matched Requests' }}</div>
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
        <div v-if="stats.unknownCost > 0" class="text-[10px] text-amber-600 mt-0.5">
          {{ isZh ? `${stats.unknownCost} 条成本未知` : `${stats.unknownCost} with unknown cost` }}
        </div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '平均总耗时' : 'Avg Latency' }}</div>
        <div class="text-xl font-bold text-blue-600 mt-1">{{ stats.avgLatency }} ms</div>
      </UCard>
    </div>

    <!-- Server-Side Filters -->
    <UCard>
      <div class="flex flex-wrap items-center gap-3">
        <UInput
          v-model="searchQuery"
          data-testid="logs-search-input"
          icon="i-lucide-search"
          :placeholder="isZh ? '搜索请求ID / TaskID / 模型...' : 'Search request / task / model...'"
          class="w-60"
          @input="triggerFilterReload(false)"
        />
        <UInput
          v-model="providerFilter"
          :placeholder="isZh ? '供应商 Slug' : 'Provider slug'"
          class="w-36"
          @input="triggerFilterReload(false)"
        />
        <UInput
          v-model="modelFilter"
          :placeholder="isZh ? '模型 Slug' : 'Model slug'"
          class="w-36"
          @input="triggerFilterReload(false)"
        />
        <select v-model="kindFilter" class="console-select" @change="triggerFilterReload(true)">
          <option value="all">{{ isZh ? '全部能力类型' : 'All Kinds' }}</option>
          <option value="model">model</option>
          <option value="tool">tool</option>
          <option value="mcp">mcp</option>
          <option value="agent">agent</option>
        </select>
        <select v-model="statusFilter" class="console-select" @change="triggerFilterReload(true)">
          <option value="all">{{ isZh ? '全部状态' : 'All Statuses' }}</option>
          <option value="success">{{ isZh ? '成功 (2xx/3xx)' : 'Success' }}</option>
          <option value="error">{{ isZh ? '失败 (4xx/5xx)' : 'Error' }}</option>
        </select>
        <UInput v-model="fromDate" type="datetime-local" class="w-44 text-xs" @change="triggerFilterReload(true)" />
        <UInput v-model="toDate" type="datetime-local" class="w-44 text-xs" @change="triggerFilterReload(true)" />
      </div>
    </UCard>

    <!-- Table -->
    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left" data-testid="admin-logs-table">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '时间' : 'Time' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '能力 / 协议' : 'Capability / Protocol' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '供应商' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">Tokens (In/Out/Cache)</th>
              <th class="px-4 py-2.5">{{ isZh ? '收费' : 'Charge' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '毛利' : 'Profit' }}</th>
              <th class="px-4 py-2.5">TTFB / Total</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr
              v-for="l in logs"
              :key="l.id"
              class="hover:bg-blue-50/40 cursor-pointer"
              @click="openDetails(l)"
            >
              <td class="px-4 py-3 text-xs text-slate-500 whitespace-nowrap">{{ new Date(l.created_at).toLocaleString() }}</td>
              <td class="px-4 py-3 font-mono text-xs">
                <div class="font-medium">{{ l.capability_kind }}:{{ l.capability_slug }} <span v-if="l.protocol" class="text-slate-400">({{ l.protocol }})</span></div>
                <div class="max-w-52 truncate text-slate-500" :title="l.request_id">{{ l.request_id }}</div>
              </td>
              <td class="px-4 py-3 text-xs">{{ l.provider_slug || '-' }}</td>
              <td class="px-4 py-3"><UBadge :color="l.status_code < 400 ? 'success' : 'error'" size="xs">{{ l.status_code }}</UBadge></td>
              <td class="px-4 py-3 text-xs">
                {{ l.input_tokens }} / {{ l.output_tokens }}
                <span v-if="l.cache_read_tokens || l.cache_write_tokens" class="text-slate-400">
                  ({{ l.cache_read_tokens }}r/{{ l.cache_write_tokens }}w)
                </span>
              </td>
              <td class="px-4 py-3 font-medium text-xs">
                {{ formatLogAmount(l.charge_nano_usd) }}
                <span v-if="l.undercollected_nano_usd > 0" class="block text-[10px] text-amber-600">-{{ formatLogAmount(l.undercollected_nano_usd) }}</span>
              </td>
              <td v-if="l.cost_known === false" class="px-4 py-3 text-amber-600 font-medium text-xs">
                {{ isZh ? '成本未知' : 'Unknown' }}
              </td>
              <td v-else class="px-4 py-3 text-emerald-600 font-medium text-xs">{{ formatLogAmount(l.profit_nano_usd) }}</td>
              <td class="px-4 py-3 text-xs text-slate-500">{{ l.ttfb_ms }}ms / {{ l.latency_ms }}ms</td>
            </tr>
            <tr v-if="loading && !logs.length">
              <td colspan="8" class="px-4 py-10 text-center text-slate-400">
                {{ isZh ? '正在加载请求日志…' : 'Loading request logs…' }}
              </td>
            </tr>
            <tr v-else-if="!loading && !loadError && !logs.length">
              <td colspan="8" class="px-4 py-10 text-center text-slate-400">
                {{ isZh ? '暂无符合条件的请求记录' : 'No matching request logs.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="flex items-center justify-between px-4 py-3 border-t border-slate-100 text-xs text-slate-500">
        <div>
          {{ isZh ? `第 ${total === 0 ? 0 : offset + 1}–${Math.min(offset + logs.length, total)} 条 / 共 ${total} 条` : `Showing ${total === 0 ? 0 : offset + 1}–${Math.min(offset + logs.length, total)} of ${total}` }}
        </div>
        <div class="flex gap-2">
          <UButton size="xs" variant="outline" color="neutral" :disabled="offset <= 0 || loading" @click="prevPage">
            {{ isZh ? '上一页' : 'Previous' }}
          </UButton>
          <UButton size="xs" variant="outline" color="neutral" :disabled="!hasMore || loading" @click="nextPage">
            {{ isZh ? '下一页' : 'Next' }}
          </UButton>
        </div>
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
            <div><span class="text-slate-400">Protocol / Provider:</span> <span>{{ selectedLog.protocol || '-' }} / {{ selectedLog.provider_slug || '-' }}</span></div>
            <div><span class="text-slate-400">Status:</span> <span>HTTP {{ selectedLog.status_code }}</span></div>
            <div><span class="text-slate-400">Latency:</span> <span>TTFB {{ selectedLog.ttfb_ms }}ms / Total {{ selectedLog.latency_ms }}ms</span></div>
            <div><span class="text-slate-400">Tokens:</span> <span>In {{ selectedLog.input_tokens }} / Out {{ selectedLog.output_tokens }} (Cache {{ selectedLog.cache_read_tokens }}/{{ selectedLog.cache_write_tokens }})</span></div>
            <div>
              <span class="text-slate-400">Charge / Cost:</span>
              <span>{{ formatLogAmount(selectedLog.charge_nano_usd) }} / </span>
              <span v-if="selectedLog.cost_known === false" class="text-amber-600">
                {{ isZh ? '未知（未配置上游成本价）' : 'Unknown (no upstream cost price)' }}
              </span>
              <span v-else>{{ formatLogAmount(selectedLog.cost_nano_usd) }}</span>
            </div>
          </div>
          <div v-if="selectedLog.usage_anomaly" class="bg-amber-50 border border-amber-200 rounded-lg p-3 text-xs">
            <div class="font-semibold text-amber-800 mb-1">Usage Anomaly</div>
            <pre class="whitespace-pre-wrap font-mono text-[11px]">{{ JSON.stringify(selectedLog.usage_anomaly, null, 2) }}</pre>
          </div>
          <UAlert v-if="selectedLog.error_message" color="error" :title="selectedLog.error_message" />
          <div v-if="hasCapture" class="pt-2 border-t border-slate-100 space-y-2">
            <UButton size="xs" variant="soft" :loading="captureLoading" @click="loadCapture">
              {{ isZh ? '查看脱敏抓包内容' : 'Load Redacted Session Capture' }}
            </UButton>
            <UAlert v-if="captureError" color="error" :title="captureError" />
            <div v-if="captureData" class="bg-slate-900 text-slate-100 rounded-lg p-3 text-[11px] font-mono overflow-x-auto space-y-2">
              <div>Request Body: {{ captureData.request_body }}</div>
              <div>Response Body: {{ captureData.response_body }}</div>
            </div>
          </div>
        </div>
      </template>
    </UModal>
  </div>
</template>
