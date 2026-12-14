<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const code = ref('')
const loading = ref(false)
const notice = ref('')
const errorMsg = ref('')
const history = ref<any[]>([])

async function load() {
  const res = await api<{ redemptions: any[] }>('/api/v1/billing/redemptions?limit=50')
  history.value = res.redemptions || []
}

onMounted(load)

async function redeem() {
  loading.value = true
  notice.value = ''
  errorMsg.value = ''
  try {
    const res = await api<{ credited_nano_usd: number }>('/api/v1/billing/redeem', {
      method: 'POST',
      body: JSON.stringify({ code: code.value }),
    })
    notice.value = isZh.value ? `兑换成功，到账 ${formatNanoUSD(res.credited_nano_usd)}` : `Redeemed ${formatNanoUSD(res.credited_nano_usd)}`
    code.value = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="space-y-6 max-w-3xl">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '兑换码充值' : 'Redeem Code' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '输入 SOLO-... 兑换码即可原子入账到当前账号钱包' : 'Enter a SOLO-... code to credit your wallet immediately.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <UCard>
      <form class="flex gap-3" @submit.prevent="redeem">
        <UInput v-model="code" placeholder="SOLO-..." required class="flex-1" />
        <UButton type="submit" :loading="loading" icon="i-lucide-gift">{{ isZh ? '立即兑换' : 'Redeem' }}</UButton>
      </form>
    </UCard>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '兑换历史' : 'Redemption History' }}</h2></template>
      <div class="divide-y divide-slate-100 text-sm">
        <div v-for="h in history" :key="h.id" class="py-2.5 flex items-center justify-between gap-3">
          <div class="space-y-0.5">
            <span class="font-medium text-emerald-600">+{{ formatNanoUSD(h.credit_nano_usd) }}</span>
            <span v-if="h.code_hint" class="ml-2 font-mono text-xs text-slate-500">{{ h.code_hint }}</span>
          </div>
          <span class="text-xs text-slate-400">{{ new Date(h.redeemed_at).toLocaleString() }}</span>
        </div>
        <p v-if="!history.length" class="text-xs text-slate-400 py-6 text-center">{{ isZh ? '暂无兑换记录' : 'No redemptions yet.' }}</p>
      </div>
    </UCard>
  </div>
</template>
