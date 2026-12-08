<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()
const logs = ref<any[]>([])

onMounted(async () => {
  const res = await api<{ logs: any[] }>('/api/v1/request-logs?limit=100')
  logs.value = res.logs || []
})
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '网关请求日志' : 'Gateway Request Logs' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '异步批量落库，完整记录模型/工具/MCP 消耗、采购成本、净毛利与首字延迟' : 'Async batched request logs with token usage, procurement cost, and net profit.' }}
      </p>
    </div>

    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '能力' : 'Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '供应商' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">Tokens</th>
              <th class="px-4 py-2.5">{{ isZh ? '收费' : 'Charge' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '成本' : 'Cost' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '毛利' : 'Profit' }}</th>
              <th class="px-4 py-2.5">TTFB / Total</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="l in logs" :key="l.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-mono text-xs">{{ l.capability_kind }}:{{ l.capability_slug }}</td>
              <td class="px-4 py-3">{{ l.provider_slug || '-' }}</td>
              <td class="px-4 py-3"><UBadge :color="l.status_code < 400 ? 'success' : 'error'" size="xs">{{ l.status_code }}</UBadge></td>
              <td class="px-4 py-3">{{ l.input_tokens }} / {{ l.output_tokens }}</td>
              <td class="px-4 py-3 font-medium">{{ formatNanoUSD(l.charge_nano_usd) }}</td>
              <td class="px-4 py-3 text-slate-500">{{ formatNanoUSD(l.cost_nano_usd) }}</td>
              <td class="px-4 py-3 text-emerald-600 font-medium">{{ formatNanoUSD(l.profit_nano_usd) }}</td>
              <td class="px-4 py-3 text-slate-500">{{ l.ttfb_ms }}ms / {{ l.latency_ms }}ms</td>
            </tr>
            <tr v-if="!logs.length">
              <td colspan="8" class="px-4 py-8 text-center text-slate-400">
                {{ isZh ? '暂无请求记录' : 'No request logs yet.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
