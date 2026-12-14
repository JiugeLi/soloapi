<script setup lang="ts">
import type { ProviderKeyInput } from '~/components/ProviderKeyFields.vue'

definePageMeta({ layout: 'admin' })

const { api } = useSoloApi()
const { isZh } = useI18nText()

const presets = [
  { key: 'openai', name: 'OpenAI', protocol: 'openai', base_url: 'https://api.openai.com', desc: 'GPT-4o / o3 官方或标准兼容接口' },
  { key: 'deepseek', name: 'DeepSeek', protocol: 'openai', base_url: 'https://api.deepseek.com', desc: 'DeepSeek V3 / R1 推理与对话' },
  { key: 'anthropic', name: 'Anthropic', protocol: 'anthropic', base_url: 'https://api.anthropic.com', desc: 'Claude Sonnet / Opus 原生 Messages' },
  { key: 'openrouter', name: 'OpenRouter', protocol: 'openai', base_url: 'https://openrouter.ai/api/v1', desc: '多模型聚合路由接口' },
  { key: 'siliconflow', name: 'SiliconFlow 硅基流动', protocol: 'openai', base_url: 'https://api.siliconflow.cn/v1', desc: '国内高速开源大模型推理' },
  { key: 'bailian', name: '阿里云百炼', protocol: 'openai', base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1', desc: 'Qwen / 通义千问系列模型' },
  { key: 'tool-http', name: '外部 Tool 服务', protocol: 'http', base_url: 'https://example.com', desc: 'HTTP/Multipart 工具（附带 HMAC 签名）' },
  { key: 'mcp-srv', name: 'MCP Server', protocol: 'mcp', base_url: 'https://example.com/mcp', desc: 'Streamable HTTP JSON-RPC MCP' },
]

const providers = ref<any[]>([])
const capabilities = ref<any[]>([])
const routes = ref<any[]>([])
const errorMsg = ref('')
const notice = ref('')

// Create Provider Modal
const provModalOpen = ref(false)
const provForm = reactive({ slug: '', name: '', protocol: 'openai', base_url: '' })
const providerKeys = ref<ProviderKeyInput[]>([])
const savingProv = ref(false)

// Edit Provider Modal
const editModalOpen = ref(false)
const editProv = ref<any>(null)
const editForm = reactive({ slug: '', name: '', base_url: '', is_enabled: true })
const newProviderKeys = ref<ProviderKeyInput[]>([])
const removedProviderKeys = ref<string[]>([])
const savingEdit = ref(false)

// Probe Result & Import Model Modal
const testingId = ref('')
const testResult = ref<{ provider: any; result: any } | null>(null)
const importingModel = ref('')
const importModalOpen = ref(false)
const importSaving = ref(false)
const importForm = reactive({
  provider_id: '',
  provider_name: '',
  provider_protocol: 'openai',
  provider_base_url: '',
  upstream_model: '',
  pricing_source: 'unknown' as 'upstream_api' | 'reference' | 'unknown',
  mode: 'new' as 'merge' | 'new',
  target_capability_id: '',
  new_slug: '',
  new_name: '',
  sell_in_usd_per_1m: 1.0,
  sell_out_usd_per_1m: 2.0,
  procurement_in_usd_per_1m: 0,
  procurement_out_usd_per_1m: 0,
  procurement_cache_read_usd_per_1m: 0,
  procurement_cache_write_usd_per_1m: 0,
  upstream_protocol: 'auto',
  priority: 100,
  weight: 100,
})

// Bind Route Modal
const routeModalOpen = ref(false)
const routeForm = reactive({
  capability_id: '',
  provider_id: '',
  upstream_model: '',
  upstream_path: '',
  upstream_protocol: 'auto',
  procurement_in_usd_per_1m: 0,
  procurement_out_usd_per_1m: 0,
  procurement_cache_read_usd_per_1m: 0,
  procurement_cache_write_usd_per_1m: 0,
  priority: 100,
})

// Edit Route Mapping Modal
const editRouteModalOpen = ref(false)
const editingRoute = ref<any>(null)
const editRouteSaving = ref(false)
const editRouteForm = reactive({
  public_slug: '',
  upstream_model: '',
  upstream_path: '',
  upstream_protocol: 'auto',
  procurement_in_usd_per_1m: 0,
  procurement_out_usd_per_1m: 0,
  procurement_cache_read_usd_per_1m: 0,
  procurement_cache_write_usd_per_1m: 0,
  priority: 100,
})

async function load() {
  const [pRes, cRes, rRes] = await Promise.all([
    api<{ providers: any[] }>('/api/v1/providers'),
    api<{ capabilities: any[] }>('/api/v1/capabilities'),
    api<{ routes: any[] }>('/api/v1/routes'),
  ])
  providers.value = pRes.providers || []
  capabilities.value = cRes.capabilities || []
  routes.value = rRes.routes || []
  if (!routeForm.provider_id && providers.value.length) routeForm.provider_id = providers.value[0].id
  if (!routeForm.capability_id && capabilities.value.length) routeForm.capability_id = capabilities.value[0].id
}

onMounted(load)

function openPreset(preset: typeof presets[number]) {
  provForm.slug = preset.key + '-' + Math.random().toString(36).slice(2, 5)
  provForm.name = preset.name
  provForm.protocol = preset.protocol
  provForm.base_url = preset.base_url
  errorMsg.value = ''
  providerKeys.value = [{ name: '', api_key: '' }]
  provModalOpen.value = true
}

function openBlankProvider() {
  provForm.slug = ''
  provForm.name = ''
  provForm.protocol = 'openai'
  provForm.base_url = ''
  errorMsg.value = ''
  providerKeys.value = [{ name: '', api_key: '' }]
  provModalOpen.value = true
}

async function saveProvider() {
  errorMsg.value = ''
  savingProv.value = true
  try {
    await api('/api/v1/providers', {
      method: 'POST',
      body: JSON.stringify({
        ...provForm,
        credentials: providerKeys.value.filter(key => key.name.trim() || key.api_key.trim()),
      }),
    })
    providerKeys.value = []
    provModalOpen.value = false
    notice.value = isZh.value ? `供应商「${provForm.name}」已加密保存` : `Provider ${provForm.name} saved`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    savingProv.value = false
  }
}

function openEditProvider(p: any) {
  editProv.value = p
  editForm.slug = p.slug
  editForm.name = p.name
  editForm.base_url = p.base_url
  errorMsg.value = ''
  newProviderKeys.value = []
  removedProviderKeys.value = []
  editForm.is_enabled = p.is_enabled
  editModalOpen.value = true
}

async function updateProvider() {
  if (!editProv.value || savingEdit.value) return
  errorMsg.value = ''
  savingEdit.value = true
  try {
    await api(`/api/v1/providers/${editProv.value.id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        ...(editForm.slug !== editProv.value.slug ? { slug: editForm.slug } : {}),
        name: editForm.name,
        base_url: editForm.base_url,
        is_enabled: editForm.is_enabled,
        add_credentials: newProviderKeys.value.filter(key => key.name.trim() || key.api_key.trim()),
        remove_credential_ids: removedProviderKeys.value,
      }),
    })
    newProviderKeys.value = []
    removedProviderKeys.value = []
    editModalOpen.value = false
    notice.value = isZh.value ? `供应商「${editForm.name}」已更新` : 'Provider updated'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    savingEdit.value = false
  }
}

async function toggleProviderEnabled(p: any) {
  await api(`/api/v1/providers/${p.id}`, {
    method: 'PATCH',
    body: JSON.stringify({ is_enabled: !p.is_enabled }),
  })
  await load()
}

const resettingId = ref('')
async function resetCooldown(prov: any) {
  resettingId.value = prov.id
  errorMsg.value = ''
  try {
    await api(`/api/v1/providers/${prov.id}/reset-cooldown`, { method: 'POST' })
    notice.value = isZh.value ? `已解除供应商「${prov.name}」冷却状态` : `Cleared cooldown for ${prov.name}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    resettingId.value = ''
  }
}

function isProviderInCooldown(p: any) {
  if (p.health_status === 'cooldown') return true
  if (p.cooldown_until && new Date(p.cooldown_until).getTime() > Date.now()) return true
  return false
}

async function testProvider(prov: any) {
  testingId.value = prov.id
  errorMsg.value = ''
  try {
    const res = await api(`/api/v1/providers/${prov.id}/test`, { method: 'POST' })
    testResult.value = { provider: prov, result: res }
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    testingId.value = ''
  }
}

const modelCapabilities = computed(() => capabilities.value.filter(c => c.kind === 'model'))

const probeDetailMap = computed(() => {
  const m: Record<string, any> = {}
  for (const d of (testResult.value?.result?.model_details || [])) {
    m[d.id] = d
  }
  return m
})

function openImportModal(prov: any, modelId: string) {
  const detail = probeDetailMap.value[modelId]
  const exact = modelCapabilities.value.find(c => c.slug === modelId)

  importForm.provider_id = prov.id
  importForm.provider_name = prov.name
  importForm.provider_protocol = prov.protocol
  importForm.provider_base_url = prov.base_url
  importForm.upstream_model = modelId
  importForm.pricing_source = detail?.pricing_source || 'unknown'
  importForm.procurement_in_usd_per_1m = Number(detail?.input_usd_per_1m || 0)
  importForm.procurement_out_usd_per_1m = Number(detail?.output_usd_per_1m || 0)
  importForm.procurement_cache_read_usd_per_1m = Number(detail?.cache_read_usd_per_1m || 0)
  importForm.procurement_cache_write_usd_per_1m = Number(detail?.cache_write_usd_per_1m || 0)
  importForm.upstream_protocol = 'auto'
  importForm.priority = 100
  importForm.weight = 100

  if (exact) {
    importForm.mode = 'merge'
    importForm.target_capability_id = exact.id
  } else if (modelCapabilities.value.length > 0) {
    importForm.mode = 'new'
    importForm.target_capability_id = modelCapabilities.value[0].id
  } else {
    importForm.mode = 'new'
    importForm.target_capability_id = ''
  }
  importForm.new_slug = modelId
  importForm.new_name = modelId
  importForm.sell_in_usd_per_1m = importForm.procurement_in_usd_per_1m > 0
    ? Number((importForm.procurement_in_usd_per_1m * 1.5).toFixed(4))
    : 1.0
  importForm.sell_out_usd_per_1m = importForm.procurement_out_usd_per_1m > 0
    ? Number((importForm.procurement_out_usd_per_1m * 1.5).toFixed(4))
    : 2.0
  importModalOpen.value = true
}

async function submitImportModel() {
  errorMsg.value = ''
  importSaving.value = true
  try {
    let capId = importForm.target_capability_id
    let targetSlug = ''

    if (importForm.mode === 'merge') {
      const target = modelCapabilities.value.find(c => c.id === capId)
      if (!target) {
        errorMsg.value = isZh.value ? '请选择要并入的目标模型池' : 'Select target model'
        return
      }
      targetSlug = target.slug
    } else {
      const desiredSlug = importForm.new_slug.trim()
      if (!desiredSlug) {
        errorMsg.value = isZh.value ? '请填写对外请求 Slug' : 'Slug required'
        return
      }
      // If slug already exists, automatically merge into existing model pool instead of creating duplicate!
      const existing = modelCapabilities.value.find(c => c.slug === desiredSlug)
      if (existing) {
        capId = existing.id
        targetSlug = existing.slug
      } else {
        const created = await api<any>('/api/v1/capabilities', {
          method: 'POST',
          body: JSON.stringify({
            kind: 'model',
            slug: desiredSlug,
            name: importForm.new_name.trim() || desiredSlug,
            input_price_nano_usd: Math.round(Number(importForm.sell_in_usd_per_1m) * 1_000_000_000),
            output_price_nano_usd: Math.round(Number(importForm.sell_out_usd_per_1m) * 1_000_000_000),
            cache_read_price_nano_usd: Math.round(Number(importForm.procurement_cache_read_usd_per_1m) * 1.5 * 1_000_000_000),
            cache_write_price_nano_usd: Math.round(Number(importForm.procurement_cache_write_usd_per_1m) * 1.5 * 1_000_000_000),
            routing_strategy: 'priority',
          }),
        })
        capId = created.id
        targetSlug = created.slug
      }
    }

    await api(`/api/v1/capabilities/${capId}/routes`, {
      method: 'POST',
      body: JSON.stringify({
        provider_id: importForm.provider_id,
        upstream_model: importForm.upstream_model,
        upstream_path: '',
        upstream_protocol: importForm.upstream_protocol,
        procurement_input_nano_usd: Math.round(Number(importForm.procurement_in_usd_per_1m) * 1_000_000_000),
        procurement_output_nano_usd: Math.round(Number(importForm.procurement_out_usd_per_1m) * 1_000_000_000),
        procurement_cache_read_nano_usd: Math.round(Number(importForm.procurement_cache_read_usd_per_1m) * 1_000_000_000),
        procurement_cache_write_nano_usd: Math.round(Number(importForm.procurement_cache_write_usd_per_1m) * 1_000_000_000),
        priority: Number(importForm.priority),
        weight: Number(importForm.weight),
      }),
    })

    importModalOpen.value = false
    notice.value = isZh.value
      ? `已将上游「${importForm.upstream_model}」接入模型池「${targetSlug}」`
      : `Bound ${importForm.upstream_model} -> ${targetSlug}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    importSaving.value = false
  }
}

async function deleteProvider(id: string) {
  await api(`/api/v1/providers/${id}`, { method: 'DELETE' })
  await load()
}

async function saveRoute() {
  errorMsg.value = ''
  try {
    await api(`/api/v1/capabilities/${routeForm.capability_id}/routes`, {
      method: 'POST',
      body: JSON.stringify({
        provider_id: routeForm.provider_id,
        upstream_model: routeForm.upstream_model,
        upstream_path: routeForm.upstream_path,
        upstream_protocol: routeForm.upstream_protocol,
        procurement_input_nano_usd: Math.round(Number(routeForm.procurement_in_usd_per_1m) * 1_000_000_000),
        procurement_output_nano_usd: Math.round(Number(routeForm.procurement_out_usd_per_1m) * 1_000_000_000),
        procurement_cache_read_nano_usd: Math.round(Number(routeForm.procurement_cache_read_usd_per_1m) * 1_000_000_000),
        procurement_cache_write_nano_usd: Math.round(Number(routeForm.procurement_cache_write_usd_per_1m) * 1_000_000_000),
        priority: Number(routeForm.priority),
      }),
    })
    routeModalOpen.value = false
    notice.value = isZh.value ? '路由绑定成功' : 'Route bound'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

function openEditRouteMapping(r: any) {
  editingRoute.value = r
  editRouteForm.public_slug = r.capability_slug || ''
  editRouteForm.upstream_model = r.upstream_model || ''
  editRouteForm.upstream_path = r.upstream_path || ''
  editRouteForm.upstream_protocol = r.upstream_protocol || 'auto'
  editRouteForm.procurement_in_usd_per_1m = Number(r.procurement_input_nano_usd || 0) / 1_000_000_000
  editRouteForm.procurement_out_usd_per_1m = Number(r.procurement_output_nano_usd || 0) / 1_000_000_000
  editRouteForm.procurement_cache_read_usd_per_1m = Number(r.procurement_cache_read_nano_usd || 0) / 1_000_000_000
  editRouteForm.procurement_cache_write_usd_per_1m = Number(r.procurement_cache_write_nano_usd || 0) / 1_000_000_000
  editRouteForm.priority = r.priority ?? 100
  editRouteModalOpen.value = true
}

async function saveEditRouteMapping() {
  if (!editingRoute.value) return
  const r = editingRoute.value
  const desiredSlug = editRouteForm.public_slug.trim()
  if (!desiredSlug) {
    errorMsg.value = isZh.value ? '对外调用模型 ID 不能为空' : 'Public slug is required'
    return
  }
  errorMsg.value = ''
  editRouteSaving.value = true
  try {
    const existingTarget = capabilities.value.find(c => c.kind === r.capability_kind && c.slug === desiredSlug)
    let reboundCapID: string | undefined
    if (existingTarget && existingTarget.id !== r.capability_id) {
      reboundCapID = existingTarget.id
    } else if (desiredSlug !== r.capability_slug) {
      await api(`/api/v1/capabilities/${r.capability_id}`, {
        method: 'PATCH',
        body: JSON.stringify({
          slug: desiredSlug,
          name: desiredSlug,
        }),
      })
    }

    await api(`/api/v1/routes/${r.id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        ...(reboundCapID ? { capability_id: reboundCapID } : {}),
        upstream_model: editRouteForm.upstream_model.trim(),
        upstream_path: editRouteForm.upstream_path.trim(),
        upstream_protocol: editRouteForm.upstream_protocol,
        procurement_input_nano_usd: Math.round(Number(editRouteForm.procurement_in_usd_per_1m) * 1_000_000_000),
        procurement_output_nano_usd: Math.round(Number(editRouteForm.procurement_out_usd_per_1m) * 1_000_000_000),
        procurement_cache_read_nano_usd: Math.round(Number(editRouteForm.procurement_cache_read_usd_per_1m) * 1_000_000_000),
        procurement_cache_write_nano_usd: Math.round(Number(editRouteForm.procurement_cache_write_usd_per_1m) * 1_000_000_000),
        priority: Number(editRouteForm.priority),
      }),
    })

    editRouteModalOpen.value = false
    notice.value = isZh.value ? `已更新路由映射（对外调用 ID：${desiredSlug}）` : `Route mapping updated (${desiredSlug})`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    editRouteSaving.value = false
  }
}

async function deleteRouteMapping(id: string) {
  errorMsg.value = ''
  try {
    await api(`/api/v1/routes/${id}`, { method: 'DELETE' })
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6">
    <!-- Header -->
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '供应商管理' : 'Provider Management' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '接入并管理上游大模型/Tool/MCP 供应商，AES-256-GCM 加密密钥并实时探测可用模型' : 'Manage upstream providers, encrypted credentials, and route bindings.' }}
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <UButton to="/admin/models" variant="outline" color="neutral" icon="i-lucide-sparkles">
          {{ isZh ? '前往模型广场' : 'Model Marketplace' }}
        </UButton>
        <UButton variant="soft" icon="i-lucide-git-branch" @click="routeModalOpen = true">
          {{ isZh ? '绑定路由' : 'Bind Route' }}
        </UButton>
        <UButton icon="i-lucide-plus" @click="openBlankProvider">
          {{ isZh ? '添加供应商' : 'Add Provider' }}
        </UButton>
      </div>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <!-- Quick Presets -->
    <UCard>
      <template #header>
        <div class="flex items-center justify-between">
          <h2 class="font-semibold text-slate-900">{{ isZh ? '快速接入预设供应商' : 'Quick Provider Presets' }}</h2>
          <span class="text-xs text-slate-400">{{ isZh ? '点击卡片即可预填协议与接口地址' : 'Click any preset to configure' }}</span>
        </div>
      </template>
      <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
        <button
          v-for="p in presets"
          :key="p.key"
          type="button"
          class="text-left border border-slate-200 rounded-xl p-3.5 hover:border-blue-500 hover:bg-blue-50/40 transition-colors cursor-pointer"
          @click="openPreset(p)"
        >
          <div class="flex items-center justify-between">
            <span class="font-semibold text-sm text-slate-900">{{ p.name }}</span>
            <UBadge size="xs" variant="subtle">{{ p.protocol }}</UBadge>
          </div>
          <p class="text-xs text-slate-500 mt-1.5 line-clamp-2">{{ p.desc }}</p>
        </button>
      </div>
    </UCard>

    <!-- Probe Result -->
    <UCard v-if="testResult">
      <template #header>
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2 flex-wrap">
            <UBadge :color="testResult.result.ok ? 'success' : 'error'">
              {{ testResult.result.ok ? (isZh ? '连通成功' : 'Healthy') : (isZh ? '连通失败' : 'Failed') }}
            </UBadge>
            <span class="font-semibold text-sm">{{ testResult.provider.name }}</span>
            <span class="text-xs text-slate-500">HTTP {{ testResult.result.status_code }} · {{ testResult.result.latency_ms }} ms</span>
            <UBadge
              v-for="dp in (testResult.result.detected_protocols || [])"
              :key="dp"
              size="xs"
              color="primary"
              variant="subtle"
            >
              {{ dp }}
            </UBadge>
          </div>
          <UButton size="xs" variant="ghost" icon="i-lucide-x" @click="testResult = null" />
        </div>
      </template>
      <div v-if="testResult.result.error" class="text-sm text-red-600 font-mono">{{ testResult.result.error }}</div>
      <div v-if="testResult.result.models?.length" class="space-y-2">
        <div class="text-xs text-slate-500">
          {{ isZh ? `探测到 ${testResult.result.models.length} 个上游模型（点击后可选择「并入已有模型池」或「新建对外模型」并确认成本价）：` : `Discovered ${testResult.result.models.length} models (click to map & set procurement cost):` }}
        </div>
        <div class="flex flex-wrap gap-2 max-h-48 overflow-y-auto">
          <UButton
            v-for="m in testResult.result.models.slice(0, 60)"
            :key="m"
            size="xs"
            variant="outline"
            icon="i-lucide-download"
            @click="openImportModal(testResult.provider, m)"
          >
            <span>{{ m }}</span>
            <span
              v-if="probeDetailMap[m]?.pricing_source && probeDetailMap[m].pricing_source !== 'unknown'"
              class="ml-1 text-[10px] opacity-75"
            >
              (${{ probeDetailMap[m].input_usd_per_1m }}/{{ probeDetailMap[m].output_usd_per_1m }})
            </span>
          </UButton>
        </div>
      </div>
    </UCard>

    <!-- Providers Table -->
    <UCard>
      <template #header>
        <h2 class="font-semibold text-slate-900">{{ isZh ? '已接入供应商' : 'Configured Providers' }} ({{ providers.length }})</h2>
      </template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '名称 / Slug' : 'Name / Slug' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '协议' : 'Protocol' }}</th>
              <th class="px-4 py-2.5">Base URL</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态 / 密钥' : 'Status' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="p in providers" :key="p.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3">
                <div class="font-medium text-slate-900">{{ p.name }}</div>
                <div class="text-xs font-mono text-slate-400">{{ p.slug }}</div>
              </td>
              <td class="px-4 py-3">
                <div class="flex flex-wrap gap-1 items-center">
                  <UBadge size="xs" variant="subtle">{{ p.protocol }}</UBadge>
                  <UBadge
                    v-for="dp in (p.config?.detected_protocols || [])"
                    :key="dp"
                    size="xs"
                    color="info"
                    variant="outline"
                  >
                    {{ dp }}
                  </UBadge>
                </div>
              </td>
              <td class="px-4 py-3 font-mono text-xs text-slate-600">{{ p.base_url }}</td>
              <td class="px-4 py-3 space-x-1.5">
                <UBadge :color="p.is_enabled ? 'success' : 'neutral'" size="xs">{{ p.is_enabled ? (isZh ? '启用' : 'Enabled') : (isZh ? '停用' : 'Disabled') }}</UBadge>
                <UBadge :color="p.health_status === 'healthy' ? 'info' : 'warning'" size="xs">{{ p.health_status }}</UBadge>
                <UBadge v-if="p.credentials?.length" color="neutral" variant="outline" size="xs">
                  {{ isZh ? `${p.credentials.length} 个密钥` : `${p.credentials.length} API key${p.credentials.length === 1 ? '' : 's'}` }}
                </UBadge>
              </td>
              <td class="px-4 py-3 text-right space-x-1.5">
                <UButton
                  v-if="isProviderInCooldown(p)"
                  size="xs"
                  variant="soft"
                  color="warning"
                  :loading="resettingId === p.id"
                  icon="i-lucide-rotate-ccw"
                  @click="resetCooldown(p)"
                >
                  {{ isZh ? '解除冷却' : 'Reset Cooldown' }}
                </UButton>
                <UButton size="xs" variant="soft" :loading="testingId === p.id" icon="i-lucide-activity" @click="testProvider(p)">
                  {{ isZh ? '测活 & 拉取模型' : 'Test & Probe' }}
                </UButton>
                <UButton size="xs" variant="ghost" color="neutral" icon="i-lucide-pencil" :aria-label="isZh ? '编辑供应商' : 'Edit provider'" @click="openEditProvider(p)" />
                <UButton size="xs" variant="ghost" :color="p.is_enabled ? 'warning' : 'success'" :icon="p.is_enabled ? 'i-lucide-power-off' : 'i-lucide-power'" @click="toggleProviderEnabled(p)" />
                <UButton size="xs" color="error" variant="ghost" icon="i-lucide-trash-2" @click="deleteProvider(p.id)" />
              </td>
            </tr>
            <tr v-if="!providers.length">
              <td colspan="5" class="px-4 py-8 text-center text-slate-400">
                {{ isZh ? '暂无供应商，点击上方预设卡片即可快速接入' : 'No providers yet.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Active Routes Table -->
    <UCard>
      <template #header>
        <h2 class="font-semibold text-slate-900">{{ isZh ? '路由映射列表' : 'Active Route Bindings' }} ({{ routes.length }})</h2>
      </template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '对外调用模型 ID' : 'Public Model ID' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '目标供应商' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '上游模型名' : 'Upstream Model' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '上游路径' : 'Path' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '优先级' : 'Priority' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="r in routes" :key="r.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-mono text-xs font-medium text-slate-900">{{ r.capability_kind }}:{{ r.capability_slug }}</td>
              <td class="px-4 py-3">{{ r.provider_name }}</td>
              <td class="px-4 py-3 font-mono text-xs">{{ r.upstream_model || '-' }}</td>
              <td class="px-4 py-3 font-mono text-xs text-slate-500">{{ r.upstream_path || '-' }}</td>
              <td class="px-4 py-3"><UBadge size="xs" variant="subtle">P{{ r.priority }}</UBadge></td>
              <td class="px-4 py-3 text-right space-x-1 whitespace-nowrap">
                <UButton size="xs" variant="ghost" color="neutral" icon="i-lucide-pencil" @click="openEditRouteMapping(r)">
                  {{ isZh ? '修改' : 'Edit' }}
                </UButton>
                <UButton size="xs" variant="ghost" color="error" icon="i-lucide-trash-2" @click="deleteRouteMapping(r.id)" />
              </td>
            </tr>
            <tr v-if="!routes.length">
              <td colspan="6" class="px-4 py-8 text-center text-slate-400">
                {{ isZh ? '暂无路由绑定，测活供应商后点击探测到的模型即可自动绑定' : 'No routes bound yet.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Modal: Add Provider -->
    <UModal v-model:open="provModalOpen" :title="isZh ? '添加供应商' : 'Add Provider'">
      <template #body>
        <form class="space-y-4" @submit.prevent="saveProvider">
          <UFormField :label="isZh ? '供应商标识 (Slug)' : 'Slug'">
            <UInput v-model="provForm.slug" placeholder="deepseek-main" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '显示名称' : 'Name'">
            <UInput v-model="provForm.name" placeholder="DeepSeek" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '协议类型' : 'Protocol'">
            <select v-model="provForm.protocol" class="console-select w-full">
              <option value="openai">openai (OpenAI Chat / Compatible)</option>
              <option value="anthropic">anthropic (Claude Messages)</option>
              <option value="http">http (Tool / Agent)</option>
              <option value="mcp">mcp (Streamable HTTP)</option>
            </select>
          </UFormField>
          <UFormField label="Base URL">
            <UInput v-model="provForm.base_url" placeholder="https://api.deepseek.com" required class="w-full" />
          </UFormField>
          <ProviderKeyFields v-model="providerKeys" />
          <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="provModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="savingProv">{{ isZh ? '保存供应商' : 'Save' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Edit Provider -->
    <UModal v-model:open="editModalOpen" :title="isZh ? '编辑供应商' : 'Edit Provider'">
      <template #body>
        <form class="space-y-4" @submit.prevent="updateProvider">
          <UFormField :label="isZh ? '供应商 Slug' : 'Supplier slug'">
            <UInput v-model="editForm.slug" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '显示名称' : 'Name'">
            <UInput v-model="editForm.name" required class="w-full" />
          </UFormField>
          <UFormField label="Base URL">
            <UInput v-model="editForm.base_url" required class="w-full" />
          </UFormField>
          <fieldset v-if="editProv?.credentials?.length" class="space-y-2">
            <legend class="text-sm font-medium">{{ isZh ? '现有上游密钥' : 'Saved upstream API keys' }}</legend>
            <label v-for="key in editProv.credentials" :key="key.id" class="flex items-center justify-between gap-2 text-sm">
              <span>{{ key.name }} <span class="text-xs text-slate-500">· {{ key.id.slice(-6) }}</span></span>
              <span class="flex items-center gap-2">
                <input v-model="removedProviderKeys" type="checkbox" :value="key.id">
                {{ isZh ? '保存时移除' : 'Remove on save' }}
              </span>
            </label>
          </fieldset>
          <ProviderKeyFields v-model="newProviderKeys" />
          <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
          <label class="flex items-center gap-2 text-sm cursor-pointer">
            <input v-model="editForm.is_enabled" type="checkbox">
            <span>{{ isZh ? '启用该供应商' : 'Provider Enabled' }}</span>
          </label>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="editModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="savingEdit">{{ isZh ? '保存修改' : 'Update' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Bind Route -->
    <UModal v-model:open="routeModalOpen" :title="isZh ? '绑定能力路由' : 'Bind Route'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="saveRoute">
          <UFormField :label="isZh ? '选择能力' : 'Capability'">
            <select v-model="routeForm.capability_id" class="console-select w-full">
              <option v-for="c in capabilities" :key="c.id" :value="c.id">{{ c.kind }}:{{ c.slug }}</option>
            </select>
          </UFormField>
          <UFormField :label="isZh ? '目标供应商' : 'Provider'">
            <select v-model="routeForm.provider_id" class="console-select w-full">
              <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }} ({{ p.protocol }})</option>
            </select>
          </UFormField>
          <UFormField :label="isZh ? '上游模型名' : 'Upstream Model'">
            <UInput v-model="routeForm.upstream_model" placeholder="deepseek-chat" class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '上游协议' : 'Upstream Protocol'">
            <select v-model="routeForm.upstream_protocol" class="console-select w-full">
              <option value="auto">auto ({{ isZh ? '自动探测/降级' : 'Auto' }})</option>
              <option value="openai_chat">openai_chat</option>
              <option value="openai_responses">openai_responses</option>
              <option value="anthropic_messages">anthropic_messages</option>
            </select>
          </UFormField>
          <div class="grid grid-cols-2 gap-2.5">
            <UFormField :label="isZh ? '采购输入价 ($/1M)' : 'Procurement In ($/1M)'">
              <UInput v-model.number="routeForm.procurement_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '采购输出价 ($/1M)' : 'Procurement Out ($/1M)'">
              <UInput v-model.number="routeForm.procurement_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '采购缓存读取 ($/1M)' : 'Cache Read ($/1M)'">
              <UInput v-model.number="routeForm.procurement_cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '采购缓存写入 ($/1M)' : 'Cache Write ($/1M)'">
              <UInput v-model.number="routeForm.procurement_cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
          <UFormField :label="isZh ? '优先级（数值越小越优先）' : 'Priority'">
            <UInput v-model.number="routeForm.priority" type="number" class="w-full" />
          </UFormField>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="routeModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '确认绑定' : 'Bind' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Import Discovered Model with Merge + Cost Detection -->
    <UModal v-model:open="importModalOpen" :title="isZh ? '导入上游模型并配置成本价' : 'Import Model & Procurement Cost'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="submitImportModel">
          <div class="rounded-lg bg-slate-50 border border-slate-200 p-3 text-xs space-y-1">
            <div class="flex items-center justify-between">
              <span class="text-slate-500">{{ isZh ? '上游供应商' : 'Provider' }}: <strong class="text-slate-800">{{ importForm.provider_name }}</strong></span>
              <UBadge
                size="xs"
                :color="importForm.pricing_source === 'upstream_api' ? 'success' : importForm.pricing_source === 'reference' ? 'info' : 'warning'"
                variant="subtle"
              >
                {{
                  importForm.pricing_source === 'upstream_api'
                    ? (isZh ? '上游接口自动抓取成本' : 'Detected from upstream')
                    : importForm.pricing_source === 'reference'
                      ? (isZh ? '已匹配参考采购价' : 'Reference price matched')
                      : (isZh ? '无公开价 · 请手动核对成本' : 'Manual cost required')
                }}
              </UBadge>
            </div>
            <div class="font-mono text-slate-700 break-all">upstream_model: {{ importForm.upstream_model }}</div>
          </div>

          <div class="flex gap-2">
            <UButton
              type="button"
              size="xs"
              :variant="importForm.mode === 'merge' ? 'solid' : 'outline'"
              :disabled="!modelCapabilities.length"
              @click="importForm.mode = 'merge'"
            >
              {{ isZh ? '并入已有模型池（推荐多供应商聚合）' : 'Merge into Existing Model' }}
            </UButton>
            <UButton
              type="button"
              size="xs"
              :variant="importForm.mode === 'new' ? 'solid' : 'outline'"
              @click="importForm.mode = 'new'"
            >
              {{ isZh ? '新建对外请求名' : 'Create New Model Slug' }}
            </UButton>
          </div>

          <UFormField v-if="importForm.mode === 'merge'" :label="isZh ? '选择目标对外模型（Slug）' : 'Target Model Pool'">
            <select v-model="importForm.target_capability_id" class="console-select w-full">
              <option v-for="c in modelCapabilities" :key="c.id" :value="c.id">{{ c.slug }} ({{ c.name }})</option>
            </select>
          </UFormField>

          <template v-else>
            <UFormField :label="isZh ? '对外请求名 Slug（同名自动并入同一路由池）' : 'Public Request Slug'">
              <UInput v-model="importForm.new_slug" placeholder="例如 deepseek-flash / deepseek-v3" required class="w-full" />
            </UFormField>
            <div class="grid grid-cols-2 gap-2.5">
              <UFormField :label="isZh ? '输入对外售价 ($/1M)' : 'Sell Input ($/1M)'">
                <UInput v-model.number="importForm.sell_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
              </UFormField>
              <UFormField :label="isZh ? '输出对外售价 ($/1M)' : 'Sell Output ($/1M)'">
                <UInput v-model.number="importForm.sell_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
              </UFormField>
            </div>
          </template>

          <div class="grid grid-cols-2 gap-2.5">
            <UFormField :label="isZh ? '该供应商输入成本 ($/1M)' : 'Procurement In ($/1M)'">
              <UInput v-model.number="importForm.procurement_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '该供应商输出成本 ($/1M)' : 'Procurement Out ($/1M)'">
              <UInput v-model.number="importForm.procurement_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存读取成本 ($/1M)' : 'Cache Read Cost ($/1M)'">
              <UInput v-model.number="importForm.procurement_cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存写入成本 ($/1M)' : 'Cache Write Cost ($/1M)'">
              <UInput v-model.number="importForm.procurement_cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>

          <div class="grid grid-cols-3 gap-2.5">
            <UFormField :label="isZh ? '上游协议' : 'Protocol'">
              <select v-model="importForm.upstream_protocol" class="console-select w-full">
                <option value="auto">auto</option>
                <option value="openai_chat">openai_chat</option>
                <option value="openai_responses">openai_responses</option>
                <option value="anthropic_messages">anthropic_messages</option>
              </select>
            </UFormField>
            <UFormField :label="isZh ? '优先级' : 'Priority'">
              <UInput v-model.number="importForm.priority" type="number" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '权重' : 'Weight'">
              <UInput v-model.number="importForm.weight" type="number" class="w-full" />
            </UFormField>
          </div>

          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="importModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="importSaving" icon="i-lucide-check">
              {{ importForm.mode === 'merge' ? (isZh ? '确认并入路由池' : 'Merge Route') : (isZh ? '确认导入并绑定' : 'Import & Bind') }}
            </UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Edit Route Mapping (Public Model ID + Upstream Config + Costs) -->
    <UModal v-model:open="editRouteModalOpen" :title="isZh ? `编辑路由映射：${editingRoute?.provider_name || ''}` : 'Edit Route Mapping'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="saveEditRouteMapping">
          <UFormField :label="isZh ? '对外调用模型 ID (Slug)' : 'Public Model ID (Slug)'">
            <UInput v-model="editRouteForm.public_slug" placeholder="例如 deepseek-flash / qwen3-4b" required class="w-full font-mono" />
          </UFormField>
          <UFormField :label="isZh ? '上游实际模型 ID (upstream_model)' : 'Upstream Model ID'">
            <UInput v-model="editRouteForm.upstream_model" class="w-full font-mono" />
          </UFormField>
          <div class="grid grid-cols-2 gap-2.5">
            <UFormField :label="isZh ? '上游协议' : 'Protocol'">
              <select v-model="editRouteForm.upstream_protocol" class="console-select w-full">
                <option value="auto">auto</option>
                <option value="openai_chat">openai_chat</option>
                <option value="openai_responses">openai_responses</option>
                <option value="anthropic_messages">anthropic_messages</option>
              </select>
            </UFormField>
            <UFormField :label="isZh ? '优先级' : 'Priority'">
              <UInput v-model.number="editRouteForm.priority" type="number" class="w-full" />
            </UFormField>
          </div>
          <UFormField :label="isZh ? '上游路径（留空则按协议自动选择）' : 'Upstream Path'">
            <UInput v-model="editRouteForm.upstream_path" placeholder="/v1/chat/completions" class="w-full font-mono" />
          </UFormField>
          <div class="grid grid-cols-2 gap-2.5">
            <UFormField :label="isZh ? '输入成本 ($/1M)' : 'Procurement In ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '输出成本 ($/1M)' : 'Procurement Out ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存读取 ($/1M)' : 'Cache Read ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存写入 ($/1M)' : 'Cache Write ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="editRouteModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="editRouteSaving">{{ isZh ? '保存修改' : 'Save' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>
  </div>
</template>
