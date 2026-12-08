<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const orders = ref<any[]>([])
const creditForm = reactive({ user_id: '', amount_usd: 10, note: 'admin top-up' })
const pkgForm = reactive({ name: 'Starter $10', credit_usd: 10, price_usd: 10 })
const codeForm = reactive({ credit_usd: 5, max_uses: 1 })
const generatedCode = ref('')
const notice = ref('')
const errorMsg = ref('')

async function load() {
  const res = await api<{ orders: any[] }>('/api/v1/payment/orders')
  orders.value = res.orders || []
}

onMounted(load)

async function creditUser() {
  errorMsg.value = ''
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
    notice.value = isZh.value ? `充值成功：$${creditForm.amount_usd}` : `Credited $${creditForm.amount_usd}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createPackage() {
  errorMsg.value = ''
  notice.value = ''
  try {
    await api('/api/v1/payment/packages', {
      method: 'POST',
      body: JSON.stringify({
        name: pkgForm.name,
        credit_nano_usd: Math.round(Number(pkgForm.credit_usd) * 1_000_000_000),
        price_minor: Math.round(Number(pkgForm.price_usd) * 100),
        currency: 'USD',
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

async function markPaid(orderId: string) {
  await api(`/api/v1/payment/orders/${orderId}/mark-paid`, { method: 'POST' })
  await load()
}

async function refund(orderId: string) {
  await api(`/api/v1/payment/orders/${orderId}/refund`, { method: 'POST' })
  await load()
}
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '账务充值、套餐与订单管理' : 'Billing, Packages, Codes & Orders' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? 'PostgreSQL 强一致账本（nano-USD 整型结算），支持人工充值、兑换码与订单退款' : 'Authoritative PostgreSQL ledger with integer nano-USD accounting.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
    <UAlert v-if="generatedCode" color="info" :title="isZh ? '已生成兑换码（请复制保存）' : 'Generated Redemption Code'" :description="generatedCode" />

    <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '人工充值钱包' : 'Credit Wallet' }}</h2></template>
        <form class="space-y-3" @submit.prevent="creditUser">
          <UInput v-model="creditForm.user_id" :placeholder="isZh ? '用户 UUID（留空则充给自己）' : 'User ID (empty = self)'" class="w-full" />
          <UInput v-model.number="creditForm.amount_usd" type="number" step="0.01" :placeholder="isZh ? '金额 USD' : 'Amount USD'" class="w-full" />
          <UInput v-model="creditForm.note" :placeholder="isZh ? '备注' : 'Note'" class="w-full" />
          <UButton type="submit" block>{{ isZh ? '确认充值' : 'Credit USD' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '新建额度套餐' : 'New Credit Package' }}</h2></template>
        <form class="space-y-3" @submit.prevent="createPackage">
          <UInput v-model="pkgForm.name" :placeholder="isZh ? '套餐名称' : 'Package Name'" class="w-full" />
          <UInput v-model.number="pkgForm.credit_usd" type="number" step="0.01" :placeholder="isZh ? '到账 USD' : 'Credit USD'" class="w-full" />
          <UInput v-model.number="pkgForm.price_usd" type="number" step="0.01" :placeholder="isZh ? '售价 USD' : 'Price USD'" class="w-full" />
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
      <template #header><h2 class="font-semibold">{{ isZh ? '充值订单列表' : 'Recharge Orders' }}</h2></template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '订单号' : 'Order ID' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '渠道' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '额度' : 'Credits' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '金额' : 'Price' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5 text-right" />
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="o in orders" :key="o.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-mono text-xs">{{ o.id }}</td>
              <td class="px-4 py-3">{{ o.provider }}</td>
              <td class="px-4 py-3 font-medium">{{ formatNanoUSD(o.credit_nano_usd) }}</td>
              <td class="px-4 py-3">{{ (o.price_minor / 100).toFixed(2) }} {{ o.currency }}</td>
              <td class="px-4 py-3"><UBadge size="xs">{{ o.status }}</UBadge></td>
              <td class="px-4 py-3 text-right space-x-2">
                <UButton v-if="o.status === 'pending'" size="xs" @click="markPaid(o.id)">{{ isZh ? '确认入账' : 'Mark Paid' }}</UButton>
                <UButton v-if="o.status === 'paid'" size="xs" color="error" variant="soft" @click="refund(o.id)">{{ isZh ? '退款' : 'Refund' }}</UButton>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
