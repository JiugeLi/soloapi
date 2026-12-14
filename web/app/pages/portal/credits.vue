<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD, createOperationKey } = useSoloApi()
const { isZh } = useI18nText()
const route = useRoute()
const router = useRouter()

const wallet = ref<any>(null)
const packages = ref<any[]>([])
const methods = ref<any[]>([])
const selectedAccountId = ref('')
const orders = ref<any[]>([])
const entries = ref<any[]>([])
const activeQR = ref<{ orderNo: string; orderId: string; qrCodeUrl: string } | null>(null)
const pendingCheckoutKey = reactive<Record<string, string>>({})
const busyOrderId = ref('')
const checkingOutPkgId = ref('')
const notice = ref('')
const infoMsg = ref('')
const errorMsg = ref('')

const selectedMethod = computed(() => methods.value.find(m => m.account_id === selectedAccountId.value) || methods.value[0] || null)

async function load() {
  const [wRes, pRes, mRes, oRes, lRes] = await Promise.all([
    api('/api/v1/billing/wallet'),
    api<{ packages: any[] }>('/api/v1/payment/packages'),
    api<{ methods: any[] }>('/api/v1/payment/methods'),
    api<{ orders: any[] }>('/api/v1/payment/orders'),
    api<{ entries: any[] }>('/api/v1/billing/ledger?limit=50'),
  ])
  wallet.value = wRes
  packages.value = pRes.packages || []
  methods.value = mRes.methods || []
  if (!selectedAccountId.value && methods.value.length) {
    selectedAccountId.value = methods.value[0].account_id
  } else if (selectedAccountId.value && !methods.value.some(m => m.account_id === selectedAccountId.value)) {
    selectedAccountId.value = methods.value[0]?.account_id || ''
  }
  orders.value = oRes.orders || []
  entries.value = lRes.entries || []
}

async function handleCheckoutReturn() {
  const checkoutOrder = typeof route.query.checkout_order === 'string' ? route.query.checkout_order : ''
  const checkoutCancelled = typeof route.query.checkout_cancelled === 'string' ? route.query.checkout_cancelled : ''
  if (checkoutOrder) {
    infoMsg.value = isZh.value ? '正在向支付渠道核验订单状态...' : 'Verifying order payment status with provider...'
    try {
      const res = await api<{ order: any }>(`/api/v1/payment/orders/${checkoutOrder}/sync`, { method: 'POST' })
      if (res.order?.status === 'paid') {
        infoMsg.value = ''
        notice.value = isZh.value
          ? `订单 ${res.order.order_no || res.order.id} 已核验支付并入账`
          : `Order ${res.order.order_no || res.order.id} verified paid and credited`
      } else {
        infoMsg.value = isZh.value
          ? `订单 ${res.order?.order_no || checkoutOrder} 尚未确认入账（状态：${res.order?.status || 'pending'}），请稍后点击同步`
          : `Order ${res.order?.order_no || checkoutOrder} is not confirmed paid yet (status: ${res.order?.status || 'pending'}).`
      }
      await load()
    } catch (e: any) {
      infoMsg.value = ''
      errorMsg.value = e.message
    }
    await router.replace({ query: {} })
  } else if (checkoutCancelled) {
    infoMsg.value = isZh.value
      ? '已从收银台返回；如不再支付可在下方订单列表中取消订单。'
      : 'Returned from checkout; you may retry payment or cancel the order below.'
    await router.replace({ query: {} })
  }
}

onMounted(async () => {
  await load()
  await handleCheckoutReturn()
})

function methodLabel(provider: string): string {
  switch (provider) {
    case 'stripe':
      return isZh.value ? 'Stripe 在线支付' : 'Stripe Checkout'
    case 'wechat':
      return isZh.value ? '微信支付 (Native 扫码)' : 'WeChat Pay (Native QR)'
    case 'manual':
      return isZh.value ? '人工核账确认' : 'Manual Confirmation'
    default:
      return provider
  }
}

async function purchase(pkg: any) {
  notice.value = ''
  infoMsg.value = ''
  errorMsg.value = ''
  activeQR.value = null

  const method = selectedMethod.value
  if (!method) {
    errorMsg.value = isZh.value ? '当前工作空间暂未启用支付方式' : 'No enabled payment methods in this workspace.'
    return
  }

  const keyScope = `${pkg.id}:${method.account_id}`
  if (!pendingCheckoutKey[keyScope]) {
    pendingCheckoutKey[keyScope] = createOperationKey('chk')
  }

  checkingOutPkgId.value = pkg.id
  try {
    const res = await api<{
      order: any
      provider: string
      checkout_url?: string
      qr_code_url?: string
    }>('/api/v1/payment/checkout', {
      method: 'POST',
      headers: {
        'Idempotency-Key': pendingCheckoutKey[keyScope],
      },
      body: JSON.stringify({
        package_id: pkg.id,
        payment_account_id: method.account_id,
        provider: method.provider,
        return_path: '/portal/credits',
      }),
    })
    delete pendingCheckoutKey[keyScope]

    if (res.provider === 'stripe' && res.checkout_url) {
      window.location.assign(res.checkout_url)
      return
    }
    if (res.provider === 'wechat' && res.qr_code_url) {
      activeQR.value = {
        orderNo: res.order.order_no,
        orderId: res.order.id,
        qrCodeUrl: res.qr_code_url,
      }
      infoMsg.value = isZh.value
        ? `微信支付订单 ${res.order.order_no} 已创建，请完成扫码支付后点击「核验状态」`
        : `WeChat Pay order ${res.order.order_no} created; click Sync Status after scanning.`
      await load()
      return
    }
    infoMsg.value = isZh.value
      ? `人工核账订单 ${res.order.order_no || res.order.id} 已提交，请联系管理员核验入账`
      : `Manual order ${res.order.order_no || res.order.id} created; awaiting admin confirmation.`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    checkingOutPkgId.value = ''
  }
}

async function syncOrder(orderId: string) {
  notice.value = ''
  infoMsg.value = ''
  errorMsg.value = ''
  busyOrderId.value = orderId
  try {
    const res = await api<{ order: any }>(`/api/v1/payment/orders/${orderId}/sync`, { method: 'POST' })
    if (res.order?.status === 'paid') {
      activeQR.value = null
      notice.value = isZh.value
        ? `订单 ${res.order.order_no || orderId} 已核验支付并入账`
        : `Order ${res.order.order_no || orderId} verified paid.`
    } else {
      infoMsg.value = isZh.value
        ? `订单 ${res.order?.order_no || orderId} 当前状态：${res.order?.status}`
        : `Order ${res.order?.order_no || orderId} status: ${res.order?.status}`
    }
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    busyOrderId.value = ''
  }
}

async function retryPay(orderId: string) {
  notice.value = ''
  infoMsg.value = ''
  errorMsg.value = ''
  busyOrderId.value = orderId
  try {
    const res = await api<{ order: any; provider: string; checkout_url?: string; qr_code_url?: string }>(`/api/v1/payment/orders/${orderId}/pay`, {
      method: 'POST',
      body: JSON.stringify({ return_path: '/portal/credits' }),
    })
    if (res.provider === 'stripe' && res.checkout_url) {
      window.location.assign(res.checkout_url)
      return
    }
    if (res.provider === 'wechat' && res.qr_code_url) {
      activeQR.value = {
        orderNo: res.order.order_no,
        orderId: res.order.id,
        qrCodeUrl: res.qr_code_url,
      }
      infoMsg.value = isZh.value ? '已重新生成微信支付二维码链接' : 'Regenerated WeChat payment QR link.'
    }
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
    await load()
  } finally {
    busyOrderId.value = ''
  }
}

async function cancelOrder(orderId: string) {
  notice.value = ''
  infoMsg.value = ''
  errorMsg.value = ''
  busyOrderId.value = orderId
  try {
    const res = await api<{ order: any }>(`/api/v1/payment/orders/${orderId}/cancel`, { method: 'POST' })
    infoMsg.value = isZh.value
      ? `订单 ${res.order?.order_no || orderId} 已取消`
      : `Order ${res.order?.order_no || orderId} cancelled.`
    if (activeQR.value?.orderId === orderId) activeQR.value = null
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
    await load()
  } finally {
    busyOrderId.value = ''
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
    <UAlert v-if="infoMsg" color="info" :title="infoMsg" />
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

    <UCard v-if="activeQR">
      <template #header>
        <div class="flex items-center justify-between">
          <h2 class="font-semibold">{{ isZh ? '微信扫码支付' : 'WeChat Native Payment' }} · {{ activeQR.orderNo }}</h2>
          <UButton size="xs" variant="ghost" @click="activeQR = null">{{ isZh ? '关闭' : 'Close' }}</UButton>
        </div>
      </template>
      <div class="space-y-3 text-sm">
        <p class="text-slate-600">{{ isZh ? '请使用微信扫描或打开以下支付链接（到账状态由平台核验回调后生效）：' : 'Complete WeChat Pay using the QR payload below, then verify status:' }}</p>
        <div class="rounded-lg bg-slate-50 border border-slate-200 p-3 font-mono text-xs break-all">
          {{ activeQR.qrCodeUrl }}
        </div>
        <UButton size="sm" :loading="busyOrderId === activeQR.orderId" @click="syncOrder(activeQR.orderId)">
          {{ isZh ? '核验支付状态' : 'Sync Payment Status' }}
        </UButton>
      </div>
    </UCard>

    <!-- Packages -->
    <UCard>
      <template #header>
        <div class="flex flex-wrap items-center justify-between gap-3">
          <h2 class="font-semibold">{{ isZh ? '充值套餐' : 'Credit Packages' }}</h2>
          <div v-if="methods.length" class="flex flex-wrap items-center gap-2">
            <span class="text-xs text-slate-500">{{ isZh ? '支付方式' : 'Payment Method' }}:</span>
            <UButton
              v-for="m in methods"
              :key="m.account_id"
              size="xs"
              :variant="selectedMethod?.account_id === m.account_id ? 'solid' : 'outline'"
              @click="selectedAccountId = m.account_id"
            >
              {{ m.name }} ({{ methodLabel(m.provider) }})
            </UButton>
          </div>
          <UBadge v-else color="warning" variant="subtle" size="xs">
            {{ isZh ? '暂未启用支付方式' : 'No Payment Methods Enabled' }}
          </UBadge>
        </div>
      </template>
      <div v-if="packages.length" class="grid grid-cols-1 md:grid-cols-3 gap-4">
        <div v-for="pkg in packages" :key="pkg.id" class="border border-slate-200 rounded-xl p-4 bg-slate-50/50 flex flex-col justify-between">
          <div>
            <div class="font-semibold">{{ pkg.name }}</div>
            <div class="text-xs text-slate-500 mt-1">{{ isZh ? '到账额度' : 'Credits' }}: {{ formatNanoUSD(pkg.credit_nano_usd) }}</div>
            <div class="text-xl font-bold text-blue-600 mt-2">{{ (pkg.price_minor / 100).toFixed(2) }} {{ pkg.currency }}</div>
          </div>
          <UButton
            class="mt-4"
            size="sm"
            block
            :disabled="!selectedMethod || checkingOutPkgId === pkg.id"
            :loading="checkingOutPkgId === pkg.id"
            @click="purchase(pkg)"
          >
            {{ isZh ? '立即下单支付' : 'Buy Package' }}
          </UButton>
        </div>
      </div>
      <p v-else class="text-sm text-slate-400 py-4 text-center">{{ isZh ? '当前空间暂未上架套餐，可使用兑换码充值' : 'No packages available.' }}</p>
    </UCard>

    <!-- Orders -->
    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '我的充值订单' : 'My Orders' }}</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left w-full">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '订单号' : 'Order No' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '渠道' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '额度' : 'Credits' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '金额' : 'Price' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '创建时间' : 'Created' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="o in orders" :key="o.id">
              <td class="px-4 py-2.5 font-mono text-xs">{{ o.order_no || o.id }}</td>
              <td class="px-4 py-2.5 text-xs">{{ o.provider }}</td>
              <td class="px-4 py-2.5 text-xs font-medium">{{ formatNanoUSD(o.credit_nano_usd) }}</td>
              <td class="px-4 py-2.5 text-xs">{{ (o.price_minor / 100).toFixed(2) }} {{ o.currency }}</td>
              <td class="px-4 py-2.5 space-x-1">
                <UBadge size="xs">{{ o.status }}</UBadge>
                <UBadge v-if="o.refund_status && o.refund_status !== 'none'" size="xs" :color="o.refund_status === 'failed' ? 'error' : o.refund_status === 'pending' ? 'warning' : 'neutral'" variant="subtle">
                  refund:{{ o.refund_status }}
                </UBadge>
              </td>
              <td class="px-4 py-2.5 text-xs text-slate-400">{{ new Date(o.created_at).toLocaleString() }}</td>
              <td class="px-4 py-2.5 text-right whitespace-nowrap space-x-1.5">
                <UButton
                  v-if="o.provider !== 'manual' && (o.status === 'pending' || o.status === 'expired' || o.status === 'failed')"
                  size="xs"
                  variant="soft"
                  :loading="busyOrderId === o.id"
                  @click="syncOrder(o.id)"
                >
                  {{ isZh ? '同步状态' : 'Sync' }}
                </UButton>
                <UButton
                  v-if="o.provider !== 'manual' && (o.status === 'pending' || o.status === 'expired' || o.status === 'failed')"
                  size="xs"
                  variant="outline"
                  :loading="busyOrderId === o.id"
                  @click="retryPay(o.id)"
                >
                  {{ o.status === 'pending' ? (isZh ? '继续支付' : 'Pay') : (isZh ? '重新支付' : 'Retry') }}
                </UButton>
                <UButton
                  v-if="o.status === 'pending' || o.status === 'expired' || o.status === 'failed'"
                  size="xs"
                  color="error"
                  variant="ghost"
                  :loading="busyOrderId === o.id"
                  @click="cancelOrder(o.id)"
                >
                  {{ isZh ? '取消' : 'Cancel' }}
                </UButton>
              </td>
            </tr>
            <tr v-if="!orders.length">
              <td colspan="7" class="px-4 py-6 text-center text-slate-400 text-xs">{{ isZh ? '暂无订单' : 'No orders.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Ledger -->
    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '账务流水明细' : 'Ledger Entries' }}</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left w-full">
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
