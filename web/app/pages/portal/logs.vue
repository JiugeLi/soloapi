<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, token, workspaceSlug, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const logs = ref<any[]>([])
const total = ref(0)
const limit = ref(50)
const offset = ref(0)
const hasMore = ref(false)
const loading = ref(false)
const loadError = ref('')

const searchQuery = ref('')
const kindFilter = ref<'all' | 'model' | 'tool' | 'mcp' | 'agent'>('all')
const statusFilter = ref<'all' | 'success' | 'error'>('all')
const selectedLog = ref<any>(null)
const detailsOpen = ref(false)

let activeLoad: AbortController | undefined
let requestSeq = 0
let filterTimer: ReturnType<typeof setTimeout> | undefined

function buildQueryParams(forExport = false): URLSearchParams {
  const query = new URLSearchParams()
  if (!forExport) {
    query.set('limit', String(limit.value))
    query.set('offset', String(offset.value))
  }
  if (searchQuery.value.trim()) query.set('q', searchQuery.value.trim())
  if (kindFilter.value !== 'all') query.set('kind', kindFilter.value)
  if (statusFilter.value !== 'all') query.set('status', statusFilter.value)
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
    const res = await api<{ logs: any[]; total: number; has_more: boolean }>(`/api/v1/request-logs?${query.toString()}`, {
      signal: controller.signal,
    })
    if (controller.signal.aborted || seq !== requestSeq) return
    logs.value = res.logs || []
    total.value = Number(res.total || 0)
    hasMore.value = Boolean(res.has_more)
  } catch (e: any) {
    if (!controller.signal.aborted && seq === requestSeq) {
      loadError.value = e?.message || String(e)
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

async function exportCSV() {
  const query = buildQueryParams(true)
  query.set('format', 'csv')
  const headers: Record<string, string> = {}
  if (token.value) headers.Authorization = `Bearer ${token.value}`
  if (workspaceSlug.value) headers['X-SoloAPI-Admin-Workspace'] = workspaceSlug.value
  const res = await fetch(`/api/v1/request-logs/export?${query.toString()}`, { headers })
  if (!res.ok) return
  const blob = await res.blob()
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = 'soloapi-my-logs.csv'
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

onMounted(load)
onBeforeUnmount(() => {
  if (filterTimer) clearTimeout(filterTimer)
  activeLoad?.abort()
})
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '个人消费记录' : 'My Consumption Logs' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">{{ isZh ? '支持服务端搜索分页与安全导出您的 API 调用明细' : 'Server-side filtered history and CSV export of your API calls.' }}</p>
      </div>
      <div class="flex flex-wrap gap-2">
        <UInput
          v-model="searchQuery"
          icon="i-lucide-search"
          :placeholder="isZh ? '搜索模型 / RequestID' : 'Search...'"
          class="w-52"
          @input="triggerFilterReload(false)"
        />
        <select v-model="kindFilter" class="console-select" @change="triggerFilterReload(true)">
          <option value="all">{{ isZh ? '全部类型' : 'All' }}</option>
          <option value="model">model</option>
          <option value="tool">tool</option>
          <option value="mcp">mcp</option>
          <option value="agent">agent</option>
        </select>
        <select v-model="statusFilter" class="console-select" @change="triggerFilterReload(true)">
          <option value="all">{{ isZh ? '全部状态' : 'All Statuses' }}</option>
          <option value="success">{{ isZh ? '成功' : 'Success' }}</option>
          <option value="error">{{ isZh ? '失败' : 'Error' }}</option>
        </select>
        <UButton size="sm" variant="outline" color="neutral" icon="i-lucide-download" @click="exportCSV">
          CSV
        </UButton>
      </div>
    </div>

    <UAlert v-if="loadError" color="error" :title="loadError" />

    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '时间' : 'Time' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '能力 / 协议' : 'Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">Tokens (In/Out/Cache)</th>
              <th class="px-4 py-2.5">{{ isZh ? '扣费' : 'Charge' }}</th>
              <th class="px-4 py-2.5">TTFB / Total</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr
              v-for="l in logs"
              :key="l.id"
              class="hover:bg-blue-50/40 cursor-pointer"
              @click="selectedLog = l; detailsOpen = true"
            >
              <td class="px-4 py-3 text-xs text-slate-500 whitespace-nowrap">{{ new Date(l.created_at).toLocaleString() }}</td>
              <td class="px-4 py-3 font-mono text-xs font-medium">{{ l.capability_kind }}:{{ l.capability_slug }} <span v-if="l.protocol" class="text-slate-400">({{ l.protocol }})</span></td>
              <td class="px-4 py-3"><UBadge :color="l.status_code < 400 ? 'success' : 'error'" size="xs">{{ l.status_code }}</UBadge></td>
              <td class="px-4 py-3 text-xs">{{ l.input_tokens }} / {{ l.output_tokens }} ({{ l.cache_read_tokens }}r)</td>
              <td class="px-4 py-3 text-xs font-medium">{{ formatNanoUSD(l.charge_nano_usd) }}</td>
              <td class="px-4 py-3 text-xs text-slate-500">{{ l.ttfb_ms }}ms / {{ l.latency_ms }}ms</td>
            </tr>
            <tr v-if="loading && !logs.length">
              <td colspan="6" class="px-4 py-8 text-center text-slate-400">{{ isZh ? '正在加载调用记录…' : 'Loading logs…' }}</td>
            </tr>
            <tr v-else-if="!loading && !logs.length">
              <td colspan="6" class="px-4 py-8 text-center text-slate-400">{{ isZh ? '暂无调用记录' : 'No logs yet.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="flex items-center justify-between px-4 py-3 border-t border-slate-100 text-xs text-slate-500">
        <div>{{ isZh ? `共 ${total} 条记录` : `${total} total` }}</div>
        <div class="flex gap-2">
          <UButton size="xs" variant="outline" color="neutral" :disabled="offset <= 0 || loading" @click="offset = Math.max(0, offset - limit); void load()">
            {{ isZh ? '上一页' : 'Previous' }}
          </UButton>
          <UButton size="xs" variant="outline" color="neutral" :disabled="!hasMore || loading" @click="offset += limit; void load()">
            {{ isZh ? '下一页' : 'Next' }}
          </UButton>
        </div>
      </div>
    </UCard>

    <UModal v-model:open="detailsOpen" :title="isZh ? '调用详情' : 'Call Details'">
      <template #body>
        <div v-if="selectedLog" class="space-y-2 text-xs bg-slate-50 p-3 rounded-lg">
          <div><span class="text-slate-400">Request ID:</span> <span class="font-mono break-all">{{ selectedLog.request_id }}</span></div>
          <div><span class="text-slate-400">Task ID:</span> <span class="font-mono break-all">{{ selectedLog.task_id || '-' }}</span></div>
          <div><span class="text-slate-400">Capability / Protocol:</span> <span class="font-mono">{{ selectedLog.capability_kind }}:{{ selectedLog.capability_slug }} ({{ selectedLog.protocol || '-' }})</span></div>
          <div><span class="text-slate-400">Tokens:</span> In {{ selectedLog.input_tokens }} / Out {{ selectedLog.output_tokens }} / Cache {{ selectedLog.cache_read_tokens }}r {{ selectedLog.cache_write_tokens }}w</div>
          <div><span class="text-slate-400">Charge:</span> {{ formatNanoUSD(selectedLog.charge_nano_usd) }}</div>
          <div><span class="text-slate-400">Latency:</span> TTFB {{ selectedLog.ttfb_ms }}ms / Total {{ selectedLog.latency_ms }}ms</div>
          <UAlert v-if="selectedLog.error_message" color="error" :title="selectedLog.error_message" />
        </div>
      </template>
    </UModal>
  </div>
</template>
