<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const logs = ref<any[]>([])

onMounted(async () => {
  const res = await api<{ logs: any[] }>('/api/v1/request-logs?limit=100')
  logs.value = res.logs || []
})
</script>

<template>
  <div class="space-y-6">
    <h1 class="text-2xl font-bold">Gateway Request Logs</h1>
    <UCard>
      <div class="overflow-x-auto">
        <table class="w-full text-sm text-left">
          <thead class="text-xs text-gray-500 border-b">
            <tr>
              <th class="py-2">Capability</th>
              <th class="py-2">Provider</th>
              <th class="py-2">Status</th>
              <th class="py-2">Tokens</th>
              <th class="py-2">Charge</th>
              <th class="py-2">Cost</th>
              <th class="py-2">Profit</th>
              <th class="py-2">TTFB / Total</th>
            </tr>
          </thead>
          <tbody class="divide-y">
            <tr v-for="l in logs" :key="l.id">
              <td class="py-2 font-mono text-xs">{{ l.capability_kind }}:{{ l.capability_slug }}</td>
              <td class="py-2">{{ l.provider_slug }}</td>
              <td class="py-2">{{ l.status_code }}</td>
              <td class="py-2">{{ l.input_tokens }} / {{ l.output_tokens }}</td>
              <td class="py-2">{{ formatNanoUSD(l.charge_nano_usd) }}</td>
              <td class="py-2">{{ formatNanoUSD(l.cost_nano_usd) }}</td>
              <td class="py-2">{{ formatNanoUSD(l.profit_nano_usd) }}</td>
              <td class="py-2">{{ l.ttfb_ms }}ms / {{ l.latency_ms }}ms</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
