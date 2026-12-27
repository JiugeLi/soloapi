<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const wallet = ref<any>(null)
const apiKeys = ref<any[]>([])
const caps = ref<any[]>([])
const logs = ref<any[]>([])
const loading = ref(true)
const loadError = ref('')

onMounted(async () => {
  loading.value = true
  loadError.value = ''
  try {
    const [wRes, kRes, cRes, lRes] = await Promise.all([
      api('/api/v1/billing/wallet'),
      api<{ api_keys: any[] }>('/api/v1/api-keys'),
      api<{ capabilities: any[] }>('/api/v1/portal/capabilities'),
      api<{ logs: any[] }>('/api/v1/request-logs?limit=10'),
    ])
    wallet.value = wRes
    apiKeys.value = kRes.api_keys || []
    caps.value = cRes.capabilities || []
    logs.value = lRes.logs || []
  } catch (e: any) {
    loadError.value = e?.message || String(e)
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '账户总览' : 'Dashboard' }}</h1>
    </div>

    <UAlert v-if="loadError" color="error" :title="isZh ? '加载总览失败' : 'Failed to load dashboard'" :description="loadError" />
    <div v-if="loading" class="text-xs text-slate-400">{{ isZh ? '正在加载账户总览…' : 'Loading dashboard…' }}</div>

    <section v-if="wallet" class="grid gap-4 xl:grid-cols-[1fr_1.4fr]">
      <div class="signal-surface rounded-2xl p-6">
        <SignalWave />
        <div class="flex items-center justify-between gap-2">
          <span class="text-sm text-stone-200">{{ isZh ? '可用余额' : 'Available balance' }}</span>
          <NuxtLink to="/portal/credits" class="rounded-lg bg-white/10 px-3 py-1.5 text-sm hover:bg-white/20">
            {{ isZh ? '充值' : 'Top up' }} ↗
          </NuxtLink>
        </div>
        <div class="my-3 text-4xl sm:text-5xl tracking-tight font-semibold tabular-nums wrap-anywhere">{{ formatNanoUSD(wallet.available_nano_usd) }}</div>
        <div class="text-sm text-stone-200">{{ isZh ? '冻结' : 'Reserved' }} {{ formatNanoUSD(wallet.reserved_nano_usd) }}</div>
      </div>
      <div class="grid sm:grid-cols-4 divide-y sm:divide-y-0 sm:divide-x divide-slate-200 border border-slate-200 bg-white rounded-2xl overflow-hidden">
        <NuxtLink
          v-for="item in [
            { to: '/portal/keys', icon: 'i-lucide-key-round', title: isZh ? 'API 密钥' : 'API keys', count: apiKeys.length },
            { to: '/portal/models', icon: 'i-lucide-layers', title: isZh ? '模型' : 'Models', count: caps.filter(c => c.kind === 'model').length },
            { to: '/portal/capabilities', icon: 'i-lucide-blocks', title: isZh ? '能力' : 'Capabilities', count: caps.filter(c => c.kind !== 'model').length },
            { to: '/portal/logs', icon: 'i-lucide-activity', title: isZh ? '最近调用' : 'Recent calls', count: logs.length },
          ]"
          :key="item.to" :to="item.to"
          class="group flex items-center sm:items-start sm:flex-col gap-3 p-4 sm:p-5 hover:bg-orange-50/60 transition-colors"
        >
          <UIcon :name="item.icon" class="size-5 text-orange-700" />
          <span class="text-sm text-slate-600 sm:mt-auto">{{ item.title }}</span>
          <span class="ml-auto sm:ml-0 sm:w-full flex items-center justify-between gap-3 font-semibold text-lg sm:text-3xl">
            {{ item.count }} <UIcon name="i-lucide-arrow-up-right" class="size-4 text-stone-400 group-hover:text-orange-700" />
          </span>
        </NuxtLink>
      </div>
    </section>

    <!-- Recent Requests -->
    <UCard>
      <template #header>
        <div class="flex items-center justify-between">
          <h2 class="font-semibold text-slate-900">{{ isZh ? '最近调用记录' : 'Recent Calls' }}</h2>
          <UButton to="/portal/logs" size="xs" variant="ghost">{{ isZh ? '查看全部' : 'View All' }}</UButton>
        </div>
      </template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '能力' : 'Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">Tokens</th>
              <th class="px-4 py-2.5">{{ isZh ? '扣费' : 'Charge' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '耗时' : 'Latency' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="l in logs.slice(0, 5)" :key="l.id">
              <td class="px-4 py-2.5 font-mono text-xs">{{ l.capability_kind }}:{{ l.capability_slug }}</td>
              <td class="px-4 py-2.5"><UBadge :color="l.status_code < 400 ? 'success' : 'error'" size="xs">{{ l.status_code }}</UBadge></td>
              <td class="px-4 py-2.5 text-xs">{{ l.input_tokens }} / {{ l.output_tokens }}</td>
              <td class="px-4 py-2.5 text-xs font-medium">{{ formatNanoUSD(l.charge_nano_usd) }}</td>
              <td class="px-4 py-2.5 text-xs text-slate-500">{{ l.latency_ms }} ms</td>
            </tr>
            <tr v-if="!logs.length">
              <td colspan="5" class="px-4 py-6 text-center text-slate-400 text-xs">{{ isZh ? '暂无调用记录' : 'No calls yet.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
