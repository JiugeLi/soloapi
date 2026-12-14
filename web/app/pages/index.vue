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
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '欢迎使用 SoloAPI 统一 AI 网关，支持 OpenAI / Responses / Anthropic / MCP / Tool 及 model: "solo-auto"' : 'Welcome to SoloAPI unified AI capability gateway.' }}
      </p>
    </div>

    <UAlert v-if="loadError" color="error" :title="isZh ? '加载总览失败' : 'Failed to load dashboard'" :description="loadError" />
    <div v-if="loading" class="text-xs text-slate-400">{{ isZh ? '正在加载账户总览…' : 'Loading dashboard…' }}</div>

    <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '可用余额' : 'Available Balance' }}</div>
        <div class="text-2xl font-bold text-slate-900 mt-1">{{ formatNanoUSD(wallet?.available_nano_usd) }}</div>
        <div class="text-xs text-slate-400 mt-1">{{ isZh ? '冻结' : 'Reserved' }} {{ formatNanoUSD(wallet?.reserved_nano_usd) }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? 'API 密钥' : 'API Keys' }}</div>
        <div class="text-2xl font-bold text-slate-900 mt-1">{{ apiKeys.length }}</div>
        <NuxtLink to="/portal/keys" class="text-xs text-blue-600 hover:underline mt-1 inline-block">
          {{ isZh ? '管理密钥 →' : 'Manage Keys →' }}
        </NuxtLink>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '可用模型与能力' : 'Available Capabilities' }}</div>
        <div class="text-2xl font-bold text-slate-900 mt-1">{{ caps.length }}</div>
        <NuxtLink to="/portal/models" class="text-xs text-blue-600 hover:underline mt-1 inline-block">
          {{ isZh ? '查看模型与定价 →' : 'Browse Models →' }}
        </NuxtLink>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '近期调用数' : 'Recent Requests' }}</div>
        <div class="text-2xl font-bold text-slate-900 mt-1">{{ logs.length }}</div>
        <NuxtLink to="/portal/logs" class="text-xs text-blue-600 hover:underline mt-1 inline-block">
          {{ isZh ? '查看消费明细 →' : 'View Logs →' }}
        </NuxtLink>
      </UCard>
    </div>

    <!-- Quick Links -->
    <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
      <UCard>
        <div class="font-semibold text-sm text-slate-900">{{ isZh ? '1. 创建 API Key' : '1. Create API Key' }}</div>
        <p class="text-xs text-slate-500 mt-1">{{ isZh ? '生成 sk-solo-... 密钥，支持设置 RPM 与每日限额' : 'Create sk-solo-... keys with optional RPM/daily limits.' }}</p>
        <UButton to="/portal/keys" size="xs" variant="soft" class="mt-3">{{ isZh ? '前往创建' : 'Open Keys' }}</UButton>
      </UCard>
      <UCard>
        <div class="font-semibold text-sm text-slate-900">{{ isZh ? '2. 选择模型或 solo-auto' : '2. Pick Model or solo-auto' }}</div>
        <p class="text-xs text-slate-500 mt-1">{{ isZh ? '查看公开价格与 cURL / Python / Node.js 接入示例' : 'View tariffs and SDK snippets.' }}</p>
        <UButton to="/portal/models" size="xs" variant="soft" class="mt-3">{{ isZh ? '浏览模型' : 'View Models' }}</UButton>
      </UCard>
      <UCard>
        <div class="font-semibold text-sm text-slate-900">{{ isZh ? '3. 充值与兑换码' : '3. Top-up & Redeem' }}</div>
        <p class="text-xs text-slate-500 mt-1">{{ isZh ? '购买额度套餐、兑换卡密或查看账务流水' : 'Purchase packages or redeem credit codes.' }}</p>
        <UButton to="/portal/credits" size="xs" variant="soft" class="mt-3">{{ isZh ? '充值中心' : 'Billing' }}</UButton>
      </UCard>
    </div>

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
