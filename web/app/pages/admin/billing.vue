<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD, createOperationKey } = useSoloApi()
const { isZh } = useI18nText()

const orders = ref<any[]>([])
const accounts = ref<any[]>([])
const reconciliationItems = ref<any[]>([])
const events = ref<any[]>([])
const creditForm = reactive({ user_id: '', amount_usd: 10, note: 'manual admin credit' })
const pkgForm = reactive({ name: 'Starter $10', credit_usd: 10, price_usd: 10, currency: 'USD' })
const codeForm = reactive({ credit_usd: 5, max_uses: 1 })
const acctForm = reactive({
  provider: 'stripe',
  name: 'ws-stripe',
  merchant_id: '',
  currency: 'USD',
  secret_key: '',
  webhook_secret: '',
  mch_id: '',
  app_id: '',
  serial_no: '',
  api_v3_key: '',
  private_key_pem: '',
  platform_public_key_id: '',
  platform_public_key_pem: '',
})
const refundOpKeys = reactive<Record<string, string>>({})
const busyKey = ref('')
const generatedCode = ref('')
const notice = ref('')
const infoMsg = ref('')
const errorMsg = ref('')

async function load() {
  const [oRes, aRes, rRes, eRes] = await Promise.all([
    api<{ orders: any[] }>('/api/v1/payment/orders'),
    api<{ accounts: any[] }>('/api/v1/payment/accounts'),
    api<{ items: any[] }>('/api/v1/payment/reconciliation'),
    api<{ events: any[] }>('/api/v1/payment/events?limit=30'),
  ])
  orders.value = oRes.orders || []
  accounts.value = aRes.accounts || []
  reconciliationItems.value = rRes.items || []
  events.value = eRes.events || []
}

async function createPaymentAccount() {
  errorMsg.value = ''
  infoMsg.value = ''
  notice.value = ''
  const config: Record<string, any> = {}
  if (acctForm.merchant_id.trim()) config.merchant_id = acctForm.merchant_id.trim()
  if (acctForm.provider === 'stripe') {
    config.currency = acctForm.currency
    if (acctForm.secret_key.trim()) config.secret_key = acctForm.secret_key.trim()
    if (acctForm.webhook_secret.trim()) config.webhook_secret = acctForm.webhook_secret.trim()
  } else if (acctForm.provider === 'wechat') {
    config.mch_id = acctForm.mch_id.trim()
    config.app_id = acctForm.app_id.trim()
    config.serial_no = acctForm.serial_no.trim()
    config.api_v3_key = acctForm.api_v3_key.trim()
    config.private_key_pem = acctForm.private_key_pem.trim()
    if (acctForm.platform_public_key_id.trim()) config.platform_public_key_id = acctForm.platform_public_key_id.trim()
    if (acctForm.platform_public_key_pem.trim()) config.platform_public_key_pem = acctForm.platform_public_key_pem.trim()
  }

  try {
    await api('/api/v1/payment/accounts', {
      method: 'POST',
      body: JSON.stringify({
        provider: acctForm.provider,
        name: acctForm.name,
        config,
      }),
    })
    acctForm.secret_key = ''
    acctForm.webhook_secret = ''
    acctForm.api_v3_key = ''
    acctForm.private_key_pem = ''
    notice.value = isZh.value ? '支付账号已加密保存' : 'Payment account saved'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function toggleAccount(acct: any) {
  errorMsg.value = ''
  notice.value = ''
  try {
    await api(`/api/v1/payment/accounts/${acct.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ is_active: !acct.is_active }),
    })
    notice.value = isZh.value
      ? `渠道「${acct.name}」已${acct.is_active ? '停用' : '启用'}`
      : `Account ${acct.name} ${acct.is_active ? 'disabled' : 'enabled'}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

function webhookURL(acct: any) {
  const origin = import.meta.client ? window.location.origin : ''
  const target = acct.webhook_account_id || acct.id
  return `${origin}/api/v1/payment/webhooks/${acct.provider}/${target}`
}

onMounted(load)

async function creditUser() {
  errorMsg.value = ''
  infoMsg.value = ''
  notice.value = ''
  try {
    await api('/api/v1/billing/credit', {
      method: 'POST',
      body: JSON.stringify({
        user_id: creditForm.user_id || undefined,
        amount_nano_usd: Math.round(Number(creditForm.amount_usd) * 1_000_000_000),
        note: creditForm.note,
      }),
    })
    notice.value = isZh.value ? `人工充值成功：$${creditForm.amount_usd}` : `Manual credit applied: $${creditForm.amount_usd}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createPackage() {
  errorMsg.value = ''
  infoMsg.value = ''
  notice.value = ''
  try {
    await api('/api/v1/payment/packages', {
      method: 'POST',
      body: JSON.stringify({
        name: pkgForm.name,
        credit_nano_usd: Math.round(Number(pkgForm.credit_usd) * 1_000_000_000),
        price_minor: Math.round(Number(pkgForm.price_usd) * 100),
        currency: pkgForm.currency,
      }),
    })
    notice.value = isZh.value ? `套餐「${pkgForm.name}」已创建` : `Package ${pkgForm.name} created`
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createRedemptionCode() {
  errorMsg.value = ''
  try {
    const res = await api<{ code: string }>('/api/v1/billing/redemption-codes', {
      method: 'POST',
      body: JSON.stringify({
        credit_nano_usd: Math.round(Number(codeForm.credit_usd) * 1_000_000_000),
        max_uses: Number(codeForm.max_uses),
      }),
    })
    generatedCode.value = res.code
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function syncOrder(orderId: string) {
  errorMsg.value = ''
  infoMsg.value = ''
  notice.value = ''
  busyKey.value = `sync:${orderId}`
  try {
    const res = await api<{ order: any }>(`/api/v1/payment/orders/${orderId}/sync`, { method: 'POST' })
    notice.value = isZh.value ? `已同步订单状态：${res.order.status}` : `Synced order status: ${res.order.status}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    busyKey.value = ''
  }
}

async function markPaid(orderId: string) {
  errorMsg.value = ''
  infoMsg.value = ''
  notice.value = ''
  busyKey.value = `mark:${orderId}`
  try {
    await api(`/api/v1/payment/orders/${orderId}/mark-paid`, { method: 'POST' })
    notice.value = isZh.value ? '已人工确认入账' : 'Order manually marked paid'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    busyKey.value = ''
  }
}

async function refund(orderId: string) {
  errorMsg.value = ''
  infoMsg.value = ''
  notice.value = ''
  if (!refundOpKeys[orderId]) {
    refundOpKeys[orderId] = createOperationKey('rfop')
  }
  busyKey.value = `refund:${orderId}`
  try {
    const res = await api<{ pending?: boolean; order: any; refund: any; message?: string }>(`/api/v1/payment/orders/${orderId}/refund`, {
      method: 'POST',
      headers: {
        'Idempotency-Key': refundOpKeys[orderId],
      },
      body: JSON.stringify({}),
    })
    if (res.pending || res.refund?.status === 'pending') {
      infoMsg.value = isZh.value
        ? `退款等待渠道确认中（${res.refund?.operation_key || refundOpKeys[orderId]}），确认前不会扣减余额`
        : `Refund pending provider confirmation (${res.refund?.operation_key || refundOpKeys[orderId]}). Credits are not reversed until confirmed.`
    } else if (res.refund?.status === 'confirmed') {
      delete refundOpKeys[orderId]
      notice.value = isZh.value ? '退款已由原支付渠道确认并完成账本回冲' : 'Refund confirmed by provider and ledger reversed.'
    } else {
      errorMsg.value = res.refund?.error_message || res.message || 'Refund did not confirm.'
    }
    await load()
  } catch (e: any) {
    // Rotate operation key only on definitive failures? Keeping key lets user retry transient errors idempotently.
    errorMsg.value = e.message
    await load()
  } finally {
    busyKey.value = ''
  }
}

async function reconcileRefund(refundId: string) {
  errorMsg.value = ''
  infoMsg.value = ''
  notice.value = ''
  busyKey.value = `rec:${refundId}`
  try {
    const res = await api<{ pending?: boolean; refund: any; message?: string }>(`/api/v1/payment/refunds/${refundId}/reconcile`, {
      method: 'POST',
    })
    if (res.pending || res.refund?.status === 'pending') {
      infoMsg.value = isZh.value ? '退款仍处于渠道处理中' : 'Refund is still pending at provider.'
    } else if (res.refund?.status === 'confirmed') {
      notice.value = isZh.value ? '对账完成：退款已确认并更新账本' : 'Reconciled: refund confirmed and ledger updated.'
    }
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
    await load()
  } finally {
    busyKey.value = ''
  }
}
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '账务充值、套餐与订单管理' : 'Billing, Packages, Codes & Orders' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? 'PostgreSQL 强一致账本（nano-USD 整型结算），区分人工调账与原渠道验证支付/退款' : 'Authoritative PostgreSQL ledger with integer nano-USD accounting, verified checkout, and provider refunds.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="infoMsg" color="info" :title="infoMsg" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
    <UAlert v-if="generatedCode" color="info" :title="isZh ? '已生成兑换码（请复制保存）' : 'Generated Redemption Code'" :description="generatedCode" />

    <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
      <UCard>
        <template #header>
          <div class="flex items-center justify-between">
            <h2 class="font-semibold">{{ isZh ? '人工充值钱包' : 'Manual Wallet Top-up' }}</h2>
            <UBadge size="xs" color="neutral" variant="subtle">{{ isZh ? '人工调账' : 'Manual' }}</UBadge>
          </div>
        </template>
        <form class="space-y-3" @submit.prevent="creditUser">
          <UInput v-model="creditForm.user_id" :placeholder="isZh ? '用户 UUID（留空则充给自己）' : 'User ID (empty = self)'" class="w-full" />
          <UInput v-model.number="creditForm.amount_usd" type="number" step="0.01" :placeholder="isZh ? '金额 USD' : 'Amount USD'" class="w-full" />
          <UInput v-model="creditForm.note" :placeholder="isZh ? '备注' : 'Note'" class="w-full" />
          <UButton type="submit" block>{{ isZh ? '确认人工充值' : 'Manual Credit USD' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '新建额度套餐' : 'New Credit Package' }}</h2></template>
        <form class="space-y-3" @submit.prevent="createPackage">
          <UInput v-model="pkgForm.name" :placeholder="isZh ? '套餐名称' : 'Package Name'" class="w-full" />
          <UInput v-model.number="pkgForm.credit_usd" type="number" step="0.01" :placeholder="isZh ? '到账 USD' : 'Credit USD'" class="w-full" />
          <div class="grid grid-cols-2 gap-2">
            <UInput v-model.number="pkgForm.price_usd" type="number" step="0.01" :placeholder="isZh ? '售价' : 'Price'" class="w-full" />
            <select v-model="pkgForm.currency" class="console-select w-full">
              <option value="USD">USD</option>
              <option value="CNY">CNY</option>
            </select>
          </div>
          <UButton type="submit" block>{{ isZh ? '创建套餐' : 'Create Package' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '生成兑换码' : 'Generate Redemption Code' }}</h2></template>
        <form class="space-y-3" @submit.prevent="createRedemptionCode">
          <UInput v-model.number="codeForm.credit_usd" type="number" step="0.01" :placeholder="isZh ? '面额 USD' : 'Credit USD'" class="w-full" />
          <UInput v-model.number="codeForm.max_uses" type="number" :placeholder="isZh ? '可用次数' : 'Max Uses'" class="w-full" />
          <UButton type="submit" block>{{ isZh ? '生成兑换码' : 'Generate Code' }}</UButton>
        </form>
      </UCard>
    </div>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '支付渠道配置（Workspace 独立收款与 Webhook）' : 'Workspace Payment Accounts' }}</h2></template>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-6">
        <form class="space-y-3" @submit.prevent="createPaymentAccount">
          <select v-model="acctForm.provider" class="console-select w-full">
            <option value="stripe">Stripe</option>
            <option value="wechat">WeChat Pay 微信支付 (v3)</option>
            <option value="manual">Manual 人工核账</option>
          </select>
          <UInput v-model="acctForm.name" :placeholder="isZh ? '账号备注名' : 'Account Name'" required class="w-full" />

          <template v-if="acctForm.provider === 'stripe'">
            <div class="grid grid-cols-2 gap-2">
              <UInput v-model="acctForm.merchant_id" placeholder="Stripe Account (acct_... optional)" class="w-full" />
              <select v-model="acctForm.currency" class="console-select w-full">
                <option value="USD">USD</option>
                <option value="CNY">CNY</option>
              </select>
            </div>
            <UInput v-model="acctForm.secret_key" type="password" placeholder="Stripe Secret Key (sk_test_...)" class="w-full" />
            <UInput v-model="acctForm.webhook_secret" type="password" placeholder="Webhook Secret (whsec_...)" class="w-full" />
          </template>

          <template v-else-if="acctForm.provider === 'wechat'">
            <div class="grid grid-cols-2 gap-2">
              <UInput v-model="acctForm.mch_id" placeholder="MchID 商户号" class="w-full" />
              <UInput v-model="acctForm.app_id" placeholder="AppID" class="w-full" />
            </div>
            <div class="grid grid-cols-2 gap-2">
              <UInput v-model="acctForm.serial_no" placeholder="Cert Serial No" class="w-full" />
              <UInput v-model="acctForm.platform_public_key_id" placeholder="Platform PubKey ID" class="w-full" />
            </div>
            <UInput v-model="acctForm.api_v3_key" type="password" placeholder="APIv3 Key (32 chars)" class="w-full" />
            <textarea v-model="acctForm.private_key_pem" rows="2" class="console-input w-full font-mono text-xs" placeholder="Merchant Private Key PEM" />
            <textarea v-model="acctForm.platform_public_key_pem" rows="2" class="console-input w-full font-mono text-xs" placeholder="WeChat Platform Public Key PEM" />
          </template>

          <UButton type="submit" size="sm">{{ isZh ? '保存收款渠道（AES-GCM 加密）' : 'Save Payment Account' }}</UButton>
        </form>
        <div class="divide-y divide-slate-100 text-sm">
          <div v-for="a in accounts" :key="a.id" class="py-2.5 space-y-1">
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-2">
                <span class="font-medium">{{ a.name }}</span>
                <UBadge size="xs">{{ a.provider }}</UBadge>
                <UBadge size="xs" :color="a.is_active ? 'success' : 'neutral'" variant="subtle">{{ a.status || (a.is_active ? 'active' : 'disabled') }}</UBadge>
              </div>
              <UButton size="xs" variant="ghost" @click="toggleAccount(a)">
                {{ a.is_active ? (isZh ? '停用' : 'Disable') : (isZh ? '启用' : 'Enable') }}
              </UButton>
            </div>
            <div v-if="a.merchant_id" class="text-xs text-slate-500 font-mono">Merchant: {{ a.merchant_id }}</div>
            <div v-if="a.provider === 'stripe' || a.provider === 'wechat'" class="text-xs text-slate-500 font-mono break-all">
              Webhook: {{ webhookURL(a) }}
            </div>
          </div>
          <p v-if="!accounts.length" class="text-xs text-slate-400 py-4">{{ isZh ? '暂未配置收款账号' : 'No payment accounts yet.' }}</p>
        </div>
      </div>
    </UCard>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '充值订单列表' : 'Recharge Orders' }}</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left w-full">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '订单号' : 'Order No' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '渠道 / 商户' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '额度' : 'Credits' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '金额' : 'Price' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态 / 退款' : 'Status / Refund' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="o in orders" :key="o.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-mono text-xs">{{ o.order_no || o.id }}</td>
              <td class="px-4 py-3 text-xs">
                <div>{{ o.provider }}</div>
                <div v-if="o.merchant_id" class="font-mono text-[11px] text-slate-400">{{ o.merchant_id }}</div>
              </td>
              <td class="px-4 py-3 font-medium">{{ formatNanoUSD(o.credit_nano_usd) }}</td>
              <td class="px-4 py-3 text-xs">
                <div>{{ (o.price_minor / 100).toFixed(2) }} {{ o.currency }}</div>
                <div v-if="o.refunded_minor > 0" class="text-amber-700">
                  {{ isZh ? '已退' : 'Refunded' }}: {{ (o.refunded_minor / 100).toFixed(2) }} {{ o.currency }}
                </div>
              </td>
              <td class="px-4 py-3 space-y-1">
                <div class="flex flex-wrap gap-1">
                  <UBadge size="xs">{{ o.status }}</UBadge>
                  <UBadge
                    v-if="o.refund_status && o.refund_status !== 'none'"
                    size="xs"
                    :color="o.refund_status === 'failed' ? 'error' : o.refund_status === 'pending' ? 'warning' : 'neutral'"
                    variant="subtle"
                  >
                    refund:{{ o.refund_status }}
                  </UBadge>
                </div>
                <div v-if="o.refund_error" class="text-[11px] text-red-600 max-w-xs truncate">{{ o.refund_error }}</div>
              </td>
              <td class="px-4 py-3 text-right space-x-2 whitespace-nowrap">
                <UButton
                  v-if="o.provider !== 'manual' && o.status === 'pending'"
                  size="xs"
                  variant="soft"
                  :loading="busyKey === `sync:${o.id}`"
                  @click="syncOrder(o.id)"
                >
                  {{ isZh ? '同步' : 'Sync' }}
                </UButton>
                <UButton
                  v-if="o.status === 'pending' && o.provider === 'manual'"
                  size="xs"
                  :loading="busyKey === `mark:${o.id}`"
                  @click="markPaid(o.id)"
                >
                  {{ isZh ? '人工确认入账' : 'Manual Mark Paid' }}
                </UButton>
                <UButton
                  v-if="o.status === 'paid' && o.refund_status !== 'pending'"
                  size="xs"
                  color="error"
                  variant="soft"
                  :loading="busyKey === `refund:${o.id}`"
                  @click="refund(o.id)"
                >
                  {{ isZh ? '原路退款' : 'Refund' }}
                </UButton>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '异常退款与对账处理' : 'Refund Reconciliation Queue' }} ({{ reconciliationItems.length }})</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left w-full">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '订单号' : 'Order No' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '操作幂等键' : 'Operation Key' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '退款状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '错误信息' : 'Error' }}</th>
              <th class="px-4 py-2.5 text-right" />
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="item in reconciliationItems" :key="item.refund.id">
              <td class="px-4 py-2.5 font-mono text-xs">{{ item.order.order_no || item.order.id }}</td>
              <td class="px-4 py-2.5 font-mono text-xs">{{ item.refund.operation_key }}</td>
              <td class="px-4 py-2.5">
                <UBadge size="xs" :color="item.refund.status === 'failed' ? 'error' : 'warning'">{{ item.refund.status }}</UBadge>
              </td>
              <td class="px-4 py-2.5 text-xs text-red-600">{{ item.refund.error_message || '-' }}</td>
              <td class="px-4 py-2.5 text-right">
                <UButton
                  size="xs"
                  variant="soft"
                  :loading="busyKey === `rec:${item.refund.id}`"
                  @click="reconcileRefund(item.refund.id)"
                >
                  {{ isZh ? '对账核验' : 'Reconcile' }}
                </UButton>
              </td>
            </tr>
            <tr v-if="!reconciliationItems.length">
              <td colspan="5" class="px-4 py-6 text-center text-slate-400 text-xs">{{ isZh ? '暂无待处理异常退款' : 'No unresolved refunds.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '支付回调事件审计' : 'Recent Payment Events' }}</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left w-full">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '渠道 / 类型' : 'Event' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '外部事件 ID' : 'External ID' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '详情' : 'Message' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '时间' : 'Time' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="ev in events" :key="ev.id">
              <td class="px-4 py-2.5 text-xs">{{ ev.provider }} · {{ ev.event_type || '-' }}</td>
              <td class="px-4 py-2.5 font-mono text-xs">{{ ev.external_event_id }}</td>
              <td class="px-4 py-2.5"><UBadge size="xs" :color="ev.status === 'failed' ? 'error' : ev.status === 'applied' ? 'success' : 'neutral'" variant="subtle">{{ ev.status }}</UBadge></td>
              <td class="px-4 py-2.5 text-xs text-slate-500">{{ ev.error_message || '-' }}</td>
              <td class="px-4 py-2.5 text-xs text-slate-400">{{ new Date(ev.processed_at).toLocaleString() }}</td>
            </tr>
            <tr v-if="!events.length">
              <td colspan="5" class="px-4 py-6 text-center text-slate-400 text-xs">{{ isZh ? '暂无支付回调记录' : 'No payment events yet.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
