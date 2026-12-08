<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const orders = ref<any[]>([])
const creditForm = reactive({ user_id: '', amount_usd: 10, note: 'admin top-up' })
const pkgForm = reactive({ name: 'Starter $10', credit_usd: 10, price_usd: 10 })
const codeForm = reactive({ credit_usd: 5, max_uses: 1 })
const generatedCode = ref('')
const errorMsg = ref('')

async function load() {
  const res = await api<{ orders: any[] }>('/api/v1/payment/orders')
  orders.value = res.orders || []
}

onMounted(load)

async function creditUser() {
  errorMsg.value = ''
  try {
    await api('/api/v1/billing/credit', {
      method: 'POST',
      body: JSON.stringify({
        user_id: creditForm.user_id || undefined,
        amount_nano_usd: Math.round(Number(creditForm.amount_usd) * 1_000_000_000),
        note: creditForm.note,
      }),
    })
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createPackage() {
  errorMsg.value = ''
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
    <h1 class="text-2xl font-bold">Billing, Packages, Codes & Orders</h1>
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
    <UAlert v-if="generatedCode" color="info" title="Generated Redemption Code" :description="generatedCode" />

    <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">Credit Wallet</h2></template>
        <form class="space-y-3" @submit.prevent="creditUser">
          <UInput v-model="creditForm.user_id" placeholder="User ID (empty = self)" class="w-full" />
          <UInput v-model.number="creditForm.amount_usd" type="number" step="0.01" placeholder="Amount USD" class="w-full" />
          <UInput v-model="creditForm.note" placeholder="Note" class="w-full" />
          <UButton type="submit" block>Credit USD</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">New Credit Package</h2></template>
        <form class="space-y-3" @submit.prevent="createPackage">
          <UInput v-model="pkgForm.name" placeholder="Package Name" class="w-full" />
          <UInput v-model.number="pkgForm.credit_usd" type="number" step="0.01" placeholder="Credit USD" class="w-full" />
          <UInput v-model.number="pkgForm.price_usd" type="number" step="0.01" placeholder="Price USD" class="w-full" />
          <UButton type="submit" block>Create Package</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">Generate Redemption Code</h2></template>
        <form class="space-y-3" @submit.prevent="createRedemptionCode">
          <UInput v-model.number="codeForm.credit_usd" type="number" step="0.01" placeholder="Credit USD" class="w-full" />
          <UInput v-model.number="codeForm.max_uses" type="number" placeholder="Max Uses" class="w-full" />
          <UButton type="submit" block>Generate Code</UButton>
        </form>
      </UCard>
    </div>

    <UCard>
      <template #header><h2 class="font-semibold">Recharge Orders</h2></template>
      <div class="overflow-x-auto">
        <table class="w-full text-sm text-left">
          <thead class="text-xs text-gray-500 border-b">
            <tr>
              <th class="py-2">Order ID</th>
              <th class="py-2">Provider</th>
              <th class="py-2">Credits</th>
              <th class="py-2">Price</th>
              <th class="py-2">Status</th>
              <th class="py-2" />
            </tr>
          </thead>
          <tbody class="divide-y">
            <tr v-for="o in orders" :key="o.id">
              <td class="py-2 font-mono text-xs">{{ o.id }}</td>
              <td class="py-2">{{ o.provider }}</td>
              <td class="py-2">{{ formatNanoUSD(o.credit_nano_usd) }}</td>
              <td class="py-2">{{ (o.price_minor / 100).toFixed(2) }} {{ o.currency }}</td>
              <td class="py-2"><UBadge size="sm">{{ o.status }}</UBadge></td>
              <td class="py-2 text-right space-x-2">
                <UButton v-if="o.status === 'pending'" size="xs" @click="markPaid(o.id)">Mark Paid</UButton>
                <UButton v-if="o.status === 'paid'" size="xs" color="error" variant="soft" @click="refund(o.id)">Refund</UButton>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
