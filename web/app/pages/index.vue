<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()
const router = useRouter()

const loading = ref(true)
const wallet = ref<any>(null)
const apiKeys = ref<any[]>([])
const packages = ref<any[]>([])
const logs = ref<any[]>([])
const newKeyName = ref('')
const createdSecretKey = ref('')
const redeemCode = ref('')
const notice = ref('')
const errorMsg = ref('')

async function loadPortal() {
  loading.value = true
  errorMsg.value = ''
  try {
    const status = await api<{ initialized: boolean }>('/api/v1/setup/status')
    if (!status.initialized) {
      await router.replace('/setup')
      return
    }
    const [wRes, kRes, pRes, lRes] = await Promise.all([
      api('/api/v1/billing/wallet'),
      api<{ api_keys: any[] }>('/api/v1/api-keys'),
      api<{ packages: any[] }>('/api/v1/payment/packages'),
      api<{ logs: any[] }>('/api/v1/request-logs?limit=20'),
    ])
    wallet.value = wRes
    apiKeys.value = kRes.api_keys || []
    packages.value = pRes.packages || []
    logs.value = lRes.logs || []
  } catch {
    await router.replace('/login')
  } finally {
    loading.value = false
  }
}

onMounted(loadPortal)

async function createKey() {
  notice.value = ''
  errorMsg.value = ''
  try {
    const res = await api<{ key: string }>('/api/v1/api-keys', {
      method: 'POST',
      body: JSON.stringify({ name: newKeyName.value || 'solomux-key' }),
    })
    createdSecretKey.value = res.key
    newKeyName.value = ''
    await loadPortal()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function revokeKey(id: string) {
  await api(`/api/v1/api-keys/${id}`, { method: 'DELETE' })
  await loadPortal()
}

async function submitRedeem() {
  notice.value = ''
  errorMsg.value = ''
  try {
    const res = await api<{ credited_nano_usd: number }>('/api/v1/billing/redeem', {
      method: 'POST',
      body: JSON.stringify({ code: redeemCode.value }),
    })
    notice.value = isZh.value ? `兑换成功：+${formatNanoUSD(res.credited_nano_usd)}` : `Redeemed ${formatNanoUSD(res.credited_nano_usd)}`
    redeemCode.value = ''
    await loadPortal()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createOrder(pkgId: string) {
  notice.value = ''
  errorMsg.value = ''
  try {
    const order = await api<{ id: string }>('/api/v1/payment/orders', {
      method: 'POST',
      body: JSON.stringify({ package_id: pkgId, provider: 'manual' }),
    })
    notice.value = isZh.value ? `订单已创建（${order.id}），请等待支付确认或联系管理员入账` : `Order created (${order.id})`
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div v-if="!loading" class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? 'SoloMux 开发者工作台' : 'SoloMux Developer Portal' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '统一获取 API Key（支持 model: "solo-auto" 智能路由）、充值额度并查看调用明细' : 'Manage API keys (supports model: "solo-auto"), wallet balance, and request logs.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
    <UAlert
      v-if="createdSecretKey"
      color="info"
      :title="isZh ? '请立即复制你的 API Key（仅展示一次）' : 'Copy your API Key now (shown once)'"
      :description="createdSecretKey"
    />

    <!-- KPI Cards -->
    <div class="grid grid-cols-1 sm:grid-cols-3 gap-4">
      <UCard>
        <div class="flex items-center justify-between">
          <div>
            <div class="text-xs font-medium text-slate-500">{{ isZh ? '可用余额' : 'Available Balance' }}</div>
            <div class="text-2xl font-bold text-slate-900 mt-1">{{ formatNanoUSD(wallet?.available_nano_usd) }}</div>
            <div class="text-xs text-slate-400 mt-1">
              {{ isZh ? '总额' : 'Total' }} {{ formatNanoUSD(wallet?.balance_nano_usd) }} · {{ isZh ? '冻结' : 'Reserved' }} {{ formatNanoUSD(wallet?.reserved_nano_usd) }}
            </div>
          </div>
          <div class="w-10 h-10 rounded-xl bg-blue-50 text-blue-600 flex items-center justify-center">
            <UIcon name="i-lucide-wallet" class="w-5 h-5" />
          </div>
        </div>
      </UCard>

      <UCard>
        <div class="flex items-center justify-between">
          <div>
            <div class="text-xs font-medium text-slate-500">{{ isZh ? '活跃 API 密钥' : 'Active API Keys' }}</div>
            <div class="text-2xl font-bold text-slate-900 mt-1">{{ apiKeys.length }}</div>
            <div class="text-xs text-slate-400 mt-1">OpenAI / Anthropic / MCP / Tool</div>
          </div>
          <div class="w-10 h-10 rounded-xl bg-emerald-50 text-emerald-600 flex items-center justify-center">
            <UIcon name="i-lucide-key-round" class="w-5 h-5" />
          </div>
        </div>
      </UCard>

      <UCard>
        <div class="text-xs font-medium text-slate-500 mb-2">{{ isZh ? '兑换码核销' : 'Redeem Code' }}</div>
        <div class="flex gap-2">
          <UInput v-model="redeemCode" placeholder="SOLO-..." class="flex-1" />
          <UButton @click="submitRedeem">{{ isZh ? '兑换' : 'Redeem' }}</UButton>
        </div>
      </UCard>
    </div>

    <!-- API Keys -->
    <UCard>
      <template #header>
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 class="font-semibold text-slate-900">{{ isZh ? 'API 密钥管理' : 'API Keys' }}</h2>
            <p class="text-xs text-slate-500">
              {{ isZh ? '网关地址：/v1/chat/completions，推荐传 model: "solo-auto" 自动路由' : 'Endpoint: /v1/chat/completions with model: "solo-auto"' }}
            </p>
          </div>
          <div class="flex gap-2">
            <UInput v-model="newKeyName" :placeholder="isZh ? '输入密钥备注名' : 'Key label'" size="sm" />
            <UButton size="sm" icon="i-lucide-plus" @click="createKey">{{ isZh ? '新建密钥' : 'Create Key' }}</UButton>
          </div>
        </div>
      </template>

      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '名称' : 'Name' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '前缀' : 'Prefix' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '权限范围' : 'Scopes' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Action' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="k in apiKeys" :key="k.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-medium">{{ k.name }}</td>
              <td class="px-4 py-3 font-mono text-xs text-slate-500">{{ k.key_prefix }}</td>
              <td class="px-4 py-3"><UBadge size="xs" variant="subtle">{{ (k.scopes || []).join(', ') }}</UBadge></td>
              <td class="px-4 py-3 text-right">
                <UButton size="xs" color="error" variant="ghost" @click="revokeKey(k.id)">{{ isZh ? '吊销' : 'Revoke' }}</UButton>
              </td>
            </tr>
            <tr v-if="!apiKeys.length">
              <td colspan="4" class="px-4 py-8 text-center text-slate-400">
                {{ isZh ? '暂无密钥，点击右上角「新建密钥」开始调用网关' : 'No API keys yet.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Credit Packages -->
    <UCard v-if="packages.length">
      <template #header>
        <h2 class="font-semibold text-slate-900">{{ isZh ? '额度套餐购买' : 'Credit Packages' }}</h2>
      </template>
      <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
        <div v-for="pkg in packages" :key="pkg.id" class="border border-slate-200 rounded-xl p-4 bg-slate-50/50 flex flex-col justify-between">
          <div>
            <div class="font-semibold text-slate-900">{{ pkg.name }}</div>
            <div class="text-xs text-slate-500 mt-1">{{ isZh ? '到账额度' : 'Credits' }}: {{ formatNanoUSD(pkg.credit_nano_usd) }}</div>
            <div class="text-xl font-bold text-blue-600 mt-2">{{ (pkg.price_minor / 100).toFixed(2) }} {{ pkg.currency }}</div>
          </div>
          <UButton class="mt-4" size="sm" block @click="createOrder(pkg.id)">{{ isZh ? '立即下单' : 'Purchase' }}</UButton>
        </div>
      </div>
    </UCard>

    <!-- Request Logs -->
    <UCard>
      <template #header>
        <h2 class="font-semibold text-slate-900">{{ isZh ? '最近调用记录' : 'Recent Gateway Requests' }}</h2>
      </template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '能力' : 'Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态码' : 'Status' }}</th>
              <th class="px-4 py-2.5">Tokens (In/Out)</th>
              <th class="px-4 py-2.5">{{ isZh ? '扣费' : 'Charge' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '耗时' : 'Latency' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="l in logs" :key="l.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-mono text-xs">{{ l.capability_kind }}:{{ l.capability_slug }}</td>
              <td class="px-4 py-3">
                <UBadge :color="l.status_code < 400 ? 'success' : 'error'" size="xs">{{ l.status_code }}</UBadge>
              </td>
              <td class="px-4 py-3 text-slate-600">{{ l.input_tokens }} / {{ l.output_tokens }}</td>
              <td class="px-4 py-3 font-medium">{{ formatNanoUSD(l.charge_nano_usd) }}</td>
              <td class="px-4 py-3 text-slate-500">{{ l.latency_ms }} ms</td>
            </tr>
            <tr v-if="!logs.length">
              <td colspan="5" class="px-4 py-8 text-center text-slate-400">
                {{ isZh ? '暂无调用记录' : 'No requests recorded yet.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
