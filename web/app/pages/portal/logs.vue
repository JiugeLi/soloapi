<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const logs = ref<any[]>([])
const searchQuery = ref('')
const kindFilter = ref<'all' | 'model' | 'tool' | 'mcp' | 'agent'>('all')
const selectedLog = ref<any>(null)
const detailsOpen = ref(false)

async function load() {
  const res = await api<{ logs: any[] }>('/api/v1/request-logs?limit=200')
  logs.value = res.logs || []
}

onMounted(load)

const filtered = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return logs.value.filter((l) => {
    if (kindFilter.value !== 'all' && l.capability_kind !== kindFilter.value) return false
    if (q && !`${l.request_id} ${l.capability_slug}`.toLowerCase().includes(q)) return false
    return true
  })
})
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '个人消费记录' : 'My Consumption Logs' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">{{ isZh ? '查看本人 API Key 发起的每次模型/工具调用扣费与延迟' : 'Inspect your personal gateway calls and charges.' }}</p>
      </div>
      <div class="flex gap-2">
        <UInput v-model="searchQuery" icon="i-lucide-search" :placeholder="isZh ? '搜索模型 / RequestID' : 'Search...'" class="w-52" />
        <select v-model="kindFilter" class="console-select">
          <option value="all">{{ isZh ? '全部类型' : 'All' }}</option>
          <option value="model">model</option>
          <option value="tool">tool</option>
          <option value="mcp">mcp</option>
          <option value="agent">agent</option>
        </select>
      </div>
    </div>

    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '时间' : 'Time' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '能力 / 模型' : 'Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">Tokens (In/Out)</th>
              <th class="px-4 py-2.5">{{ isZh ? '扣费' : 'Charge' }}</th>
              <th class="px-4 py-2.5">TTFB / Total</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr
              v-for="l in filtered"
              :key="l.id"
              class="hover:bg-blue-50/40 cursor-pointer"
              @click="selectedLog = l; detailsOpen = true"
            >
              <td class="px-4 py-3 text-xs text-slate-500 whitespace-nowrap">{{ new Date(l.created_at).toLocaleString() }}</td>
              <td class="px-4 py-3 font-mono text-xs font-medium">{{ l.capability_kind }}:{{ l.capability_slug }}</td>
              <td class="px-4 py-3"><UBadge :color="l.status_code < 400 ? 'success' : 'error'" size="xs">{{ l.status_code }}</UBadge></td>
              <td class="px-4 py-3 text-xs">{{ l.input_tokens }} / {{ l.output_tokens }}</td>
              <td class="px-4 py-3 text-xs font-medium">{{ formatNanoUSD(l.charge_nano_usd) }}</td>
              <td class="px-4 py-3 text-xs text-slate-500">{{ l.ttfb_ms }}ms / {{ l.latency_ms }}ms</td>
            </tr>
            <tr v-if="!filtered.length">
              <td colspan="6" class="px-4 py-8 text-center text-slate-400">{{ isZh ? '暂无调用记录' : 'No logs yet.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <UModal v-model:open="detailsOpen" :title="isZh ? '调用详情' : 'Call Details'">
      <template #body>
        <div v-if="selectedLog" class="space-y-2 text-xs bg-slate-50 p-3 rounded-lg">
          <div><span class="text-slate-400">Request ID:</span> <span class="font-mono break-all">{{ selectedLog.request_id }}</span></div>
          <div><span class="text-slate-400">Capability:</span> <span class="font-mono">{{ selectedLog.capability_kind }}:{{ selectedLog.capability_slug }}</span></div>
          <div><span class="text-slate-400">Tokens:</span> In {{ selectedLog.input_tokens }} / Out {{ selectedLog.output_tokens }}</div>
          <div><span class="text-slate-400">Charge:</span> {{ formatNanoUSD(selectedLog.charge_nano_usd) }}</div>
          <div><span class="text-slate-400">Latency:</span> TTFB {{ selectedLog.ttfb_ms }}ms / Total {{ selectedLog.latency_ms }}ms</div>
        </div>
      </template>
    </UModal>
  </div>
</template>
