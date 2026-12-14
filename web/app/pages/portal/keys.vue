<script setup lang="ts">
import type { UseKeyOption, UseModelOption } from '~/components/UseModelDialog.vue'

definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const apiKeys = ref<any[]>([])
const portalModels = ref<UseModelOption[]>([])
const rawKeysById = ref<Record<string, string>>({})

const form = reactive({
  name: '',
  rpm_limit: '' as string | number,
  daily_usd: '' as string | number,
  allowed_models: '',
  expires_at: '',
})
const justCreated = ref<{ id: string; name: string; raw_key: string } | null>(null)
const copiedCreated = ref(false)
const errorMsg = ref('')
const rotatingId = ref('')
const togglingId = ref('')

// UseModelDialog state
const useOpen = ref(false)
const selectedKeyId = ref('')
const initialRawKey = ref('')

async function load() {
  const [kRes, cRes] = await Promise.all([
    api<{ api_keys: any[] }>('/api/v1/api-keys'),
    api<{ capabilities: any[]; has_solo_auto: boolean }>('/api/v1/portal/capabilities').catch(() => ({ capabilities: [], has_solo_auto: false })),
  ])
  apiKeys.value = kRes.api_keys || []

  const list: UseModelOption[] = []
  if (cRes.has_solo_auto) {
    list.push({ slug: 'solo-auto', name: isZh.value ? '智能路由推荐' : 'Smart Router', kind: 'model' })
  }
  for (const c of (cRes.capabilities || [])) {
    if (c.kind === 'model') {
      list.push({ slug: c.slug, name: c.name, kind: c.kind })
    }
  }
  portalModels.value = list
}

onMounted(load)

const keyOptions = computed<UseKeyOption[]>(() =>
  apiKeys.value
    .filter(k => k.is_active !== false)
    .map(k => ({
      id: k.id,
      name: k.name,
      key_prefix: k.key_prefix,
      raw_key: rawKeysById.value[k.id],
    })),
)

async function createKey() {
  errorMsg.value = ''
  justCreated.value = null
  try {
    const payload: any = { name: form.name || 'soloapi-key' }
    if (form.rpm_limit !== '') payload.rpm_limit = Number(form.rpm_limit)
    if (form.daily_usd !== '') payload.daily_limit_nano_usd = Math.round(Number(form.daily_usd) * 1_000_000_000)
    const allowed = form.allowed_models
      .split(',')
      .map(s => s.trim())
      .filter(Boolean)
    if (allowed.length) payload.allowed_models = allowed
    if (form.expires_at) {
      const dt = new Date(form.expires_at)
      if (!Number.isNaN(dt.getTime())) {
        payload.expires_at = dt.toISOString()
      }
    }
    const res = await api<{ id: string; name: string; key: string }>('/api/v1/api-keys', {
      method: 'POST',
      body: JSON.stringify(payload),
    })
    rawKeysById.value = { ...rawKeysById.value, [res.id]: res.key }
    justCreated.value = { id: res.id, name: res.name, raw_key: res.key }
    form.name = ''
    form.rpm_limit = ''
    form.daily_usd = ''
    form.allowed_models = ''
    form.expires_at = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function rotateKey(id: string) {
  errorMsg.value = ''
  rotatingId.value = id
  try {
    const res = await api<{ id: string; name: string; key: string }>(`/api/v1/api-keys/${id}/rotate`, {
      method: 'POST',
    })
    rawKeysById.value = { ...rawKeysById.value, [res.id]: res.key }
    justCreated.value = { id: res.id, name: res.name, raw_key: res.key }
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    rotatingId.value = ''
  }
}

async function toggleKeyActive(k: any) {
  errorMsg.value = ''
  togglingId.value = k.id
  try {
    await api(`/api/v1/api-keys/${k.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ is_active: !k.is_active }),
    })
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    togglingId.value = ''
  }
}

async function copyCreatedKey() {
  if (!justCreated.value) return
  try {
    await navigator.clipboard.writeText(justCreated.value.raw_key)
    copiedCreated.value = true
    setTimeout(() => {
      copiedCreated.value = false
    }, 1500)
  } catch {
    // ignore clipboard fallback
  }
}

function openUseForKey(keyId?: string, rawKey?: string) {
  selectedKeyId.value = keyId || keyOptions.value[0]?.id || ''
  initialRawKey.value = rawKey || (selectedKeyId.value ? rawKeysById.value[selectedKeyId.value] || '' : '')
  useOpen.value = true
}

async function revokeKey(id: string) {
  await api(`/api/v1/api-keys/${id}`, { method: 'DELETE' })
  if (justCreated.value?.id === id) justCreated.value = null
  await load()
}
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? 'API 密钥管理' : 'API Keys' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '创建并管理用于调用 /v1/* 统一网关的 API Key；生成后可点击「使用」查看三协议接入配置' : 'Create and use Gateway API keys across Responses, Chat Completions, and Anthropic protocols.' }}
        </p>
      </div>
      <UButton
        v-if="keyOptions.length"
        variant="outline"
        color="neutral"
        icon="i-lucide-code-2"
        @click="openUseForKey()"
      >
        {{ isZh ? '使用 / 接入指南' : 'Use / Connect' }}
      </UButton>
    </div>

    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <!-- Just-Created Secret Banner with Copy + Immediate Use Button (mirrors legacy UserKeyManagementView) -->
    <div v-if="justCreated" class="rounded-xl border border-emerald-200 bg-emerald-50/80 p-4 space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="text-sm font-semibold text-emerald-900">
          {{ isZh ? `密钥「${justCreated.name}」创建成功（完整明文仅展示一次，请立即保存或使用）` : `Key "${justCreated.name}" created (shown once)` }}
        </div>
        <div class="flex items-center gap-2">
          <UButton size="xs" variant="outline" color="neutral" :icon="copiedCreated ? 'i-lucide-check' : 'i-lucide-copy'" @click="copyCreatedKey">
            {{ copiedCreated ? (isZh ? '已复制' : 'Copied') : (isZh ? '复制密钥' : 'Copy Key') }}
          </UButton>
          <UButton size="xs" color="primary" icon="i-lucide-code-2" @click="openUseForKey(justCreated.id, justCreated.raw_key)">
            {{ isZh ? '立即使用' : 'Use Now' }}
          </UButton>
        </div>
      </div>
      <code class="block w-full break-all rounded-lg bg-white px-3 py-2 text-xs font-mono text-slate-900 border border-emerald-200">
        {{ justCreated.raw_key }}
      </code>
    </div>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '创建新密钥' : 'Create API Key' }}</h2></template>
      <form class="grid grid-cols-1 md:grid-cols-3 gap-3" @submit.prevent="createKey">
        <UInput v-model="form.name" :placeholder="isZh ? '备注名称（如 prod-app）' : 'Key name'" required />
        <UInput v-model.number="form.rpm_limit" type="number" :placeholder="isZh ? 'RPM 限流（可选）' : 'RPM Limit (opt)'" />
        <UInput v-model.number="form.daily_usd" type="number" min="0" step="0.01" :placeholder="isZh ? '日限额 USD（可选）' : 'Daily Limit USD (opt)'" />
        <UInput v-model="form.allowed_models" :placeholder="isZh ? '允许模型白名单，逗号分隔（如 gpt-4o, solo-auto）' : 'Allowed models (comma-separated, opt)'" />
        <UInput v-model="form.expires_at" type="datetime-local" :title="isZh ? '过期时间（可选）' : 'Expires at (optional)'" />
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
              <th class="px-4 py-2.5">{{ isZh ? '限额与作用域' : 'Limits & Scope' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '最近使用 / 过期' : 'Last Used / Expires' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Action' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="k in apiKeys" :key="k.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-medium text-slate-900">
                <div class="flex items-center gap-2">
                  <span>{{ k.name }}</span>
                  <UBadge :color="k.is_active ? 'success' : 'neutral'" size="xs">
                    {{ k.is_active ? (isZh ? '启用' : 'Active') : (isZh ? '已停用' : 'Disabled') }}
                  </UBadge>
                </div>
              </td>
              <td class="px-4 py-3 font-mono text-xs text-slate-500">{{ k.key_prefix }}</td>
              <td class="px-4 py-3 text-xs text-slate-500 space-y-1">
                <div>RPM: {{ k.rpm_limit || '∞' }} · Daily: {{ k.daily_limit_nano_usd == null ? '∞' : formatNanoUSD(k.daily_limit_nano_usd) }}</div>
                <div v-if="k.allowed_models?.length" class="font-mono text-[11px] text-slate-600">
                  {{ isZh ? '模型白名单' : 'Models' }}: {{ k.allowed_models.join(', ') }}
                </div>
              </td>
              <td class="px-4 py-3 text-xs text-slate-400 space-y-0.5">
                <div>{{ isZh ? '使用' : 'Used' }}: {{ k.last_used_at ? new Date(k.last_used_at).toLocaleString() : '-' }}</div>
                <div v-if="k.expires_at">{{ isZh ? '过期' : 'Exp' }}: {{ new Date(k.expires_at).toLocaleString() }}</div>
              </td>
              <td class="px-4 py-3 text-right space-x-1.5 whitespace-nowrap">
                <UButton size="xs" variant="soft" color="primary" icon="i-lucide-code-2" :disabled="!k.is_active" @click="openUseForKey(k.id)">
                  {{ isZh ? '使用' : 'Use' }}
                </UButton>
                <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-refresh-cw" :loading="rotatingId === k.id" @click="rotateKey(k.id)">
                  {{ isZh ? '轮换' : 'Rotate' }}
                </UButton>
                <UButton size="xs" variant="ghost" :color="k.is_active ? 'warning' : 'success'" :loading="togglingId === k.id" @click="toggleKeyActive(k)">
                  {{ k.is_active ? (isZh ? '停用' : 'Disable') : (isZh ? '启用' : 'Enable') }}
                </UButton>
                <UButton size="xs" color="error" variant="ghost" @click="revokeKey(k.id)">{{ isZh ? '吊销' : 'Revoke' }}</UButton>
              </td>
            </tr>
            <tr v-if="!apiKeys.length">
              <td colspan="5" class="px-4 py-8 text-center text-slate-400">{{ isZh ? '暂无 API 密钥，点击上方「生成密钥」即可开始接入' : 'No API keys.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <UseModelDialog
      v-model:open="useOpen"
      :models="portalModels"
      :keys="keyOptions"
      :selected-key-id="selectedKeyId"
      :initial-raw-key="initialRawKey"
    />
  </div>
</template>
