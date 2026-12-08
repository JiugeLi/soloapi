<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const wallet = ref<any>(null)
const packages = ref<any[]>([])
const orders = ref<any[]>([])
const entries = ref<any[]>([])
const notice = ref('')
const errorMsg = ref('')

async function load() {
  const [wRes, pRes, oRes, lRes] = await Promise.all([
    api('/api/v1/billing/wallet'),
    api<{ packages: any[] }>('/api/v1/payment/packages'),
    api<{ orders: any[] }>('/api/v1/payment/orders'),
    api<{ entries: any[] }>('/api/v1/billing/ledger?limit=50'),
  ])
  wallet.value = wRes
  packages.value = pRes.packages || []
  orders.value = oRes.orders || []
  entries.value = lRes.entries || []
}

onMounted(load)

async function purchase(pkgId: string) {
  notice.value = ''
  errorMsg.value = ''
  try {
    const order = await api<{ id: string }>('/api/v1/payment/orders', {
      method: 'POST',
      body: JSON.stringify({ package_id: pkgId, provider: 'manual' }),
    })
    notice.value = isZh.value ? `订单已创建（${order.id}），请联系管理员确认支付` : `Order created (${order.id})`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '余额、套餐与账务流水' : 'Balance, Packages & Ledger' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '查看账户实时余额、选购充值套餐、追踪订单与每笔账务变动' : 'Manage wallet balance, credit packages, orders, and ledger entries.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <div class="grid grid-cols-1 sm:grid-cols-3 gap-4">
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '可用余额' : 'Available' }}</div>
        <div class="text-2xl font-bold text-slate-900 mt-1">{{ formatNanoUSD(wallet?.available_nano_usd) }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '账户总额' : 'Total Balance' }}</div>
        <div class="text-2xl font-bold text-slate-900 mt-1">{{ formatNanoUSD(wallet?.balance_nano_usd) }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '进行中预扣冻结' : 'Reserved' }}</div>
        <div class="text-2xl font-bold text-amber-600 mt-1">{{ formatNanoUSD(wallet?.reserved_nano_usd) }}</div>
      </UCard>
    </div>

    <!-- Packages -->
    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '充值套餐' : 'Credit Packages' }}</h2></template>
      <div v-if="packages.length" class="grid grid-cols-1 md:grid-cols-3 gap-4">
        <div v-for="pkg in packages" :key="pkg.id" class="border border-slate-200 rounded-xl p-4 bg-slate-50/50 flex flex-col justify-between">
          <div>
            <div class="font-semibold">{{ pkg.name }}</div>
            <div class="text-xs text-slate-500 mt-1">{{ isZh ? '到账额度' : 'Credits' }}: {{ formatNanoUSD(pkg.credit_nano_usd) }}</div>
            <div class="text-xl font-bold text-blue-600 mt-2">{{ (pkg.price_minor / 100).toFixed(2) }} {{ pkg.currency }}</div>
          </div>
          <UButton class="mt-4" size="sm" block @click="purchase(pkg.id)">{{ isZh ? '下单购买' : 'Buy Package' }}</UButton>
        </div>
      </div>
      <p v-else class="text-sm text-slate-400 py-4 text-center">{{ isZh ? '当前空间暂未上架套餐，可使用兑换码充值' : 'No packages available.' }}</p>
    </UCard>

    <!-- Orders -->
    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '我的充值订单' : 'My Orders' }}</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '订单号' : 'Order ID' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '额度' : 'Credits' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '金额' : 'Price' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '创建时间' : 'Created' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="o in orders" :key="o.id">
              <td class="px-4 py-2.5 font-mono text-xs">{{ o.id }}</td>
              <td class="px-4 py-2.5 text-xs font-medium">{{ formatNanoUSD(o.credit_nano_usd) }}</td>
              <td class="px-4 py-2.5 text-xs">{{ (o.price_minor / 100).toFixed(2) }} {{ o.currency }}</td>
              <td class="px-4 py-2.5"><UBadge size="xs">{{ o.status }}</UBadge></td>
              <td class="px-4 py-2.5 text-xs text-slate-400">{{ new Date(o.created_at).toLocaleString() }}</td>
            </tr>
            <tr v-if="!orders.length">
              <td colspan="5" class="px-4 py-6 text-center text-slate-400 text-xs">{{ isZh ? '暂无订单' : 'No orders.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Ledger -->
    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '账务流水明细' : 'Ledger Entries' }}</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '类型' : 'Type' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '变动额' : 'Delta' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '变动后余额' : 'Balance After' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '时间' : 'Time' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="e in entries" :key="e.id">
              <td class="px-4 py-2.5"><UBadge size="xs" variant="subtle">{{ e.entry_type }}</UBadge></td>
              <td class="px-4 py-2.5 text-xs font-medium" :class="e.amount_nano_usd >= 0 ? 'text-emerald-600' : 'text-slate-700'">
                {{ e.amount_nano_usd >= 0 ? '+' : '' }}{{ formatNanoUSD(e.amount_nano_usd) }}
              </td>
              <td class="px-4 py-2.5 text-xs">{{ formatNanoUSD(e.balance_after_nano_usd) }}</td>
              <td class="px-4 py-2.5 text-xs text-slate-400">{{ new Date(e.created_at).toLocaleString() }}</td>
            </tr>
            <tr v-if="!entries.length">
              <td colspan="4" class="px-4 py-6 text-center text-slate-400 text-xs">{{ isZh ? '暂无流水记录' : 'No ledger entries.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
