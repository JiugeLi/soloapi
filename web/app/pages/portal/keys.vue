<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const apiKeys = ref<any[]>([])
const form = reactive({ name: '', rpm_limit: '' as string | number, daily_usd: '' as string | number })
const createdSecret = ref('')
const errorMsg = ref('')

async function load() {
  const res = await api<{ api_keys: any[] }>('/api/v1/api-keys')
  apiKeys.value = res.api_keys || []
}

onMounted(load)

async function createKey() {
  errorMsg.value = ''
  createdSecret.value = ''
  try {
    const payload: any = { name: form.name || 'solomux-key' }
    if (form.rpm_limit !== '') payload.rpm_limit = Number(form.rpm_limit)
    if (form.daily_usd !== '') payload.daily_limit_nano_usd = Math.round(Number(form.daily_usd) * 1_000_000_000)
    const res = await api<{ key: string }>('/api/v1/api-keys', {
      method: 'POST',
      body: JSON.stringify(payload),
    })
    createdSecret.value = res.key
    form.name = ''
    form.rpm_limit = ''
    form.daily_usd = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function revokeKey(id: string) {
  await api(`/api/v1/api-keys/${id}`, { method: 'DELETE' })
  await load()
}
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? 'API 密钥管理' : 'API Keys' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '创建并管理用于调用 /v1/* 统一网关的 API Key' : 'Create and revoke Gateway API keys.' }}
      </p>
    </div>

    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
    <UAlert v-if="createdSecret" color="info" :title="isZh ? '请立即复制你的密钥（仅展示一次）' : 'Copy your new API Key (shown once)'" :description="createdSecret" />

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '创建新密钥' : 'Create API Key' }}</h2></template>
      <form class="grid grid-cols-1 md:grid-cols-4 gap-3" @submit.prevent="createKey">
        <UInput v-model="form.name" :placeholder="isZh ? '备注名称（如 prod-app）' : 'Key name'" required />
        <UInput v-model="form.rpm_limit" type="number" :placeholder="isZh ? 'RPM 限流（可选）' : 'RPM Limit (opt)'" />
        <UInput v-model="form.daily_usd" type="number" step="0.01" :placeholder="isZh ? '日限额 USD（可选）' : 'Daily Limit USD (opt)'" />
        <UButton type="submit" icon="i-lucide-plus">{{ isZh ? '生成密钥' : 'Create Key' }}</UButton>
      </form>
    </UCard>

    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '名称' : 'Name' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '前缀' : 'Prefix' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '限额策略' : 'Limits' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '最近使用' : 'Last Used' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Action' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="k in apiKeys" :key="k.id">
              <td class="px-4 py-3 font-medium">{{ k.name }}</td>
              <td class="px-4 py-3 font-mono text-xs text-slate-500">{{ k.key_prefix }}</td>
              <td class="px-4 py-3 text-xs text-slate-500">
                RPM: {{ k.rpm_limit || '∞' }} · Daily: {{ k.daily_limit_nano_usd ? formatNanoUSD(k.daily_limit_nano_usd) : '∞' }}
              </td>
              <td class="px-4 py-3 text-xs text-slate-400">{{ k.last_used_at ? new Date(k.last_used_at).toLocaleString() : '-' }}</td>
              <td class="px-4 py-3 text-right">
                <UButton size="xs" color="error" variant="ghost" @click="revokeKey(k.id)">{{ isZh ? '吊销' : 'Revoke' }}</UButton>
              </td>
            </tr>
            <tr v-if="!apiKeys.length">
              <td colspan="5" class="px-4 py-8 text-center text-slate-400">{{ isZh ? '暂无 API 密钥' : 'No API keys.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
