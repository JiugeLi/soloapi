<script setup lang="ts">
import type { ProviderKeyInput } from '~/components/ProviderKeyFields.vue'

definePageMeta({ layout: 'admin' })

const { api } = useSoloApi()
const { isZh } = useI18nText()

const presets = [
  { key: 'bailian', englishName: 'Alibaba Cloud', name: '阿里云百炼', base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1' },
  { key: 'deepseek', name: 'DeepSeek', base_url: 'https://api.deepseek.com' },
  { key: 'google', name: 'Google Gemini', base_url: 'https://generativelanguage.googleapis.com/v1beta/openai' },
  { key: 'openai', name: 'OpenAI', base_url: 'https://api.openai.com' },
  { key: 'openrouter', name: 'OpenRouter', base_url: 'https://openrouter.ai/api/v1' },
  { key: 'siliconflow', englishName: 'SiliconFlow', name: 'SiliconFlow 硅基流动', base_url: 'https://api.siliconflow.cn/v1' },
]
const groups = computed(() => [
  { value: 'openai', label: isZh.value ? '模型' : 'Models', icon: 'i-lucide-layers' },
  { value: 'http', label: 'Tool / Agent', icon: 'i-lucide-globe' },
  { value: 'mcp', label: 'MCP', icon: 'i-lucide-plug' },
])
const filter = ref('all')
const search = ref('')
const expanded = ref('')
const pending = ref(true)
const modelSearch = ref('')
function group(p: any) {
  return p.protocol.startsWith('openai') ? 'openai' : p.protocol
}
function mark(p: any) {
  let host = ''
  try { host = new URL(p.base_url).hostname } catch { /* Existing incomplete address */ }
  if (host === 'api.deepseek.com') return { icon: 'i-lucide-waves', color: 'bg-blue-50 text-blue-600' }
  if (host === 'generativelanguage.googleapis.com') return { icon: 'i-lucide-sparkle', color: 'bg-indigo-50 text-indigo-600' }
  if (host === 'dashscope.aliyuncs.com') return { icon: 'i-lucide-cloud', color: 'bg-orange-50 text-orange-600' }
  return { icon: groups.value.find(g => g.value === group(p))?.icon || 'i-lucide-box', color: 'bg-stone-100 text-stone-700' }
}

const providers = ref<any[]>([])
const capabilities = ref<any[]>([])
const routes = ref<any[]>([])
const errorMsg = ref('')
const notice = ref('')

// Create Provider Modal
const provModalOpen = ref(false)
const selectedPreset = ref('custom')
const presetOptions = computed(() => [
  { value: 'custom', label: isZh.value ? '自定义' : 'Custom' },
  ...presets.map(p => ({ value: p.key, label: isZh.value ? p.name : (p.englishName || p.name) })),
])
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
const importModalOpen = ref(false)
const discovered = ref(false)
const importSaving = ref(false)
const importForm = reactive({
  provider_id: '',
  provider_name: '',
  upstream_model: '',
  pricing_source: 'unknown' as 'upstream_api' | 'reference' | 'unknown',
  mode: 'new' as 'merge' | 'new',
  target_capability_id: '',
  new_slug: '',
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
    api<{ capabilities: any[] }>('/api/v1/capabilities?kind=model'),
    api<{ routes: any[] }>('/api/v1/routes'),
  ])
  providers.value = pRes.providers || []
  capabilities.value = cRes.capabilities || []
  routes.value = rRes.routes || []
}
onMounted(async () => {
  try { await load() } catch (e: any) { errorMsg.value = e.message }
  finally { pending.value = false }
})
const filtered = computed(() => providers.value.filter(p =>
  (filter.value === 'all' || group(p) === filter.value)
  && [p.name, p.slug, p.base_url].join(' ').toLowerCase().includes(search.value.trim().toLowerCase())))
const byProvider = computed(() => {
  const map: Record<string, any[]> = {}
  for (const route of routes.value) (map[route.provider_id] ??= []).push(route)
  return map
})
function uses(p: any) {
  return byProvider.value[p.id] || []
}
function setGroup(value: string) {
  if (provForm.protocol === value) return
  applyPreset('custom')
  provForm.protocol = value
}
function capabilityLink(p: any, kind: string) {
  return { path: '/admin/capabilities', query: { provider: p.id, kind } }
}

function applyPreset(key: string) {
  const preset = presets.find(p => p.key === key)
  selectedPreset.value = key
  provForm.slug = preset?.key || ''
  if (preset) {
    let index = 2
    while (providers.value.some(p => p.slug === provForm.slug)) provForm.slug = preset.key + '-' + index++
  }
  provForm.name = preset ? (isZh.value ? preset.name : preset.englishName || preset.name) : ''
  provForm.protocol = 'openai'
  provForm.base_url = preset?.base_url ?? ''
  errorMsg.value = ''
  // Never carry credentials over to another provider endpoint.
  providerKeys.value = [{ name: '', api_key: '' }]
}

function openBlankProvider() {
  applyPreset('custom')
  if (filter.value !== 'all') setGroup(filter.value)
  provModalOpen.value = true
}

async function saveProvider() {
  errorMsg.value = ''
  savingProv.value = true
  try {
    const created = await api<{ id: string }>('/api/v1/providers', {
      method: 'POST',
      body: JSON.stringify({
        ...provForm,
        credentials: providerKeys.value.filter(key => key.name.trim() || key.api_key.trim()),
      }),
    })
    providerKeys.value = []
    search.value = ''
    filter.value = 'all'
    expanded.value = created.id
    provModalOpen.value = false
    notice.value = ''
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
  if (testingId.value) return
  testResult.value = null
  modelSearch.value = ''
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



const probeDetailMap = computed(() => {
  const m: Record<string, any> = {}
  for (const d of (testResult.value?.result?.model_details || [])) {
    m[d.id] = d
  }
  return m
})

function openImportModal(prov: any, modelId: string) {
  errorMsg.value = ''
  const detail = testResult.value?.provider.id === prov.id ? probeDetailMap.value[modelId] : undefined
  discovered.value = !!modelId
  const exact = capabilities.value.find(c => c.slug === modelId)

  importForm.provider_id = prov.id
  importForm.provider_name = prov.name
  importForm.upstream_model = modelId
  importForm.pricing_source = detail?.pricing_source || 'unknown'
  importForm.procurement_in_usd_per_1m = Number(detail?.input_usd_per_1m || 0)
  importForm.procurement_out_usd_per_1m = Number(detail?.output_usd_per_1m || 0)
  importForm.procurement_cache_read_usd_per_1m = Number(detail?.cache_read_usd_per_1m || 0)
  importForm.procurement_cache_write_usd_per_1m = Number(detail?.cache_write_usd_per_1m || 0)
  importForm.upstream_protocol = ['openai_chat', 'openai_responses'].includes(prov.protocol) ? prov.protocol : 'auto'
  importForm.priority = 100
  importForm.weight = 100

  if (exact) {
    importForm.mode = 'merge'
    importForm.target_capability_id = exact.id
  } else if (capabilities.value.length > 0) {
    importForm.mode = 'new'
    importForm.target_capability_id = capabilities.value[0].id
  } else {
    importForm.mode = 'new'
    importForm.target_capability_id = ''
  }
  importForm.new_slug = modelId
  importForm.sell_in_usd_per_1m = importForm.procurement_in_usd_per_1m > 0
    ? Number((importForm.procurement_in_usd_per_1m * 1.5).toFixed(4))
    : 1.0
  importForm.sell_out_usd_per_1m = importForm.procurement_out_usd_per_1m > 0
    ? Number((importForm.procurement_out_usd_per_1m * 1.5).toFixed(4))
    : 2.0
  testResult.value = null
  importModalOpen.value = true
}

watch(() => importForm.upstream_model, (next, prev) => {
  if (!discovered.value && importForm.new_slug === prev) importForm.new_slug = next
})
watch(provModalOpen, (open) => { if (!open) providerKeys.value = [] })
watch(editModalOpen, (open) => { if (!open) newProviderKeys.value = [] })

async function submitImportModel() {
  errorMsg.value = ''
  if (!importForm.upstream_model.trim()) {
    errorMsg.value = isZh.value ? '请输入上游模型 ID' : 'Enter an upstream model ID'
    return
  }
  importSaving.value = true
  try {
    let capId = importForm.target_capability_id
    let targetSlug = ''

    if (importForm.mode === 'merge') {
      const target = capabilities.value.find(c => c.id === capId)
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
      const existing = capabilities.value.find(c => c.slug === desiredSlug)
      if (existing) {
        capId = existing.id
        targetSlug = existing.slug
      } else {
        const created = await api<any>('/api/v1/capabilities', {
          method: 'POST',
          body: JSON.stringify({
            kind: 'model',
            slug: desiredSlug,
            name: desiredSlug,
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
    expanded.value = importForm.provider_id
    notice.value = isZh.value ? `已关联 ${targetSlug}` : `Linked ${targetSlug}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    importSaving.value = false
  }
}

async function deleteProvider(id: string) {
  if (!window.confirm(isZh.value ? '删除供应商及其路由？' : 'Delete provider and its routes?')) return
  try {
    await api(`/api/v1/providers/${id}`, { method: 'DELETE' })
    await load()
  } catch (e: any) { errorMsg.value = e.message }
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
  if (!window.confirm(isZh.value ? '移除该路由？' : 'Remove this route?')) return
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
    <div class="flex items-center justify-between gap-3">
      <h1 class="text-xl font-semibold">{{ isZh ? '供应商' : 'Providers' }}</h1>
      <UButton icon="i-lucide-plus" @click="openBlankProvider">{{ isZh ? '添加供应商' : 'Add Provider' }}</UButton>
    </div>
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex gap-1 rounded-xl bg-stone-200/60 p-1">
        <button v-for="g in [{ value: 'all', label: isZh ? '全部' : 'All' }, ...groups]" :key="g.value"
          class="px-2.5 sm:px-3 py-1.5 text-sm rounded-lg cursor-pointer" :aria-pressed="filter === g.value"
          :class="filter === g.value ? 'bg-white shadow-xs text-stone-950' : 'text-stone-500 hover:text-stone-900'"
          @click="filter = g.value">{{ g.label }}</button>
      </div>
      <UInput v-model="search" icon="i-lucide-search" :placeholder="isZh ? '搜索供应商' : 'Search providers'" class="w-full sm:w-60" />
    </div>
    <UAlert v-if="notice" color="success" :title="notice" close @update:open="notice = ''" />
    <UAlert v-if="errorMsg && !provModalOpen && !editModalOpen && !importModalOpen && !editRouteModalOpen" color="error" :title="errorMsg" />
    <div class="bg-white border border-stone-200 rounded-2xl divide-y divide-stone-100 overflow-hidden">
      <section v-for="p in filtered" :key="p.id">
        <div class="flex flex-wrap items-center gap-3 px-4 sm:px-5 py-4">
          <button class="flex items-center gap-3 text-left flex-1 min-w-0 cursor-pointer group" :aria-expanded="expanded === p.id"
            @click="expanded = expanded === p.id ? '' : p.id">
            <span class="size-10 shrink-0 inline-grid place-items-center rounded-xl" :class="mark(p).color">
              <UIcon :name="mark(p).icon" class="size-5" />
            </span>
            <span class="min-w-0">
              <span class="flex items-center gap-1.5">
                <span class="truncate text-sm font-semibold group-hover:text-orange-700">{{ p.name }}</span>
                <UIcon name="i-lucide-chevron-down" class="size-3.5 shrink-0 text-stone-400 transition-transform" :class="{ 'rotate-180': expanded === p.id }" />
              </span>
              <span class="block truncate text-xs text-stone-500 mt-1" :title="p.base_url">{{ p.base_url }}</span>
            </span>
          </button>
          <span class="hidden lg:block w-28 text-xs text-stone-500">{{ groups.find(g => g.value === group(p))?.label }}</span>
          <span class="flex items-center gap-1.5 text-xs sm:w-20" :class="!p.is_enabled ? 'text-stone-400' : isProviderInCooldown(p) || p.health_status === 'degraded' ? 'text-amber-700' : 'text-emerald-700'">
            <span class="size-1.5 rounded-full bg-current" />
            {{ !p.is_enabled ? (isZh ? '已停用' : 'Disabled') : isProviderInCooldown(p) ? (isZh ? '冷却中' : 'Cooldown') : p.health_status === 'degraded' ? (isZh ? '异常' : 'Degraded') : (isZh ? '已启用' : 'Enabled') }}
          </span>
          <div class="flex items-center justify-end gap-1 w-full sm:w-64 shrink-0">
            <button class="mr-auto text-xs text-stone-500 hover:text-orange-700 cursor-pointer tabular-nums" @click="expanded = expanded === p.id ? '' : p.id">
              {{ isZh ? `关联 ${uses(p).length}` : `${uses(p).length} linked` }}
            </button>
            <UButton size="sm" variant="ghost" color="neutral" :disabled="!!testingId || !p.is_enabled" :loading="testingId === p.id" @click="testProvider(p)">
              {{ group(p) === 'openai' ? (isZh ? '发现模型' : 'Discover') : (isZh ? '测试' : 'Test') }}
            </UButton>
            <UButton v-if="group(p) === 'openai'" size="sm" variant="soft" :disabled="!p.is_enabled" @click="openImportModal(p, '')">{{ isZh ? '添加模型' : 'Add model' }}</UButton>
            <UButton v-else-if="p.protocol === 'mcp'" size="sm" variant="soft" :disabled="!p.is_enabled" :to="capabilityLink(p, 'mcp')">{{ isZh ? '添加 MCP' : 'Add MCP' }}</UButton>
            <template v-else>
              <UButton v-for="kind in ['tool','agent']" :key="kind" size="sm" variant="soft" :disabled="!p.is_enabled" :to="capabilityLink(p, kind)">{{ kind === 'tool' ? 'Tool' : 'Agent' }}</UButton>
            </template>
            <UButton color="neutral" size="sm" variant="ghost" icon="i-lucide-settings-2" :aria-label="isZh ? '编辑供应商' : 'Edit provider'" @click="openEditProvider(p)" />
          </div>
        </div>
        <div v-if="expanded === p.id" class="px-4 sm:px-6 py-3 bg-stone-50 border-t border-stone-100 text-sm">
          <div class="flex flex-wrap gap-2 items-center text-xs text-stone-500">
            <span class="break-all">{{ p.slug }}</span>
            <span>· {{ p.credentials?.length || 0 }} {{ isZh ? '个密钥' : 'keys' }}</span>
            <span class="flex-1" />
            <UButton v-if="isProviderInCooldown(p)" size="xs" variant="soft" :loading="resettingId === p.id" @click="resetCooldown(p)">{{ isZh ? '解除冷却' : 'Reset cooldown' }}</UButton>
            <UButton size="xs" color="neutral" variant="ghost" @click="toggleProviderEnabled(p)">{{ p.is_enabled ? (isZh ? '停用' : 'Disable') : (isZh ? '启用' : 'Enable') }}</UButton>
            <UButton size="xs" color="error" variant="ghost" @click="deleteProvider(p.id)">{{ isZh ? '删除' : 'Delete' }}</UButton>
          </div>
          <div v-for="r in uses(p)" :key="r.id" class="flex items-center gap-2 border-t border-stone-200 mt-2 pt-2">
            <span class="uppercase text-[10px] text-stone-500">{{ r.capability_kind }}</span>
            <span class="truncate font-medium">{{ r.capability_slug }}</span>
            <span class="truncate flex-1 text-xs text-stone-500">{{ r.upstream_model || r.upstream_path }}</span>
            <span v-if="!r.is_enabled" class="text-xs text-stone-500">{{ isZh ? '停用' : 'Disabled' }}</span>
            <UButton v-if="r.capability_kind === 'model'" size="xs" color="neutral" variant="ghost" @click="openEditRouteMapping(r)">{{ isZh ? '编辑' : 'Edit' }}</UButton>
            <UButton v-else size="xs" color="neutral" variant="ghost" :to="{path:'/admin/capabilities',query:{binding:r.capability_id}}">{{ isZh ? '路由' : 'Routes' }}</UButton>
            <UButton size="xs" variant="ghost" color="error" icon="i-lucide-unlink" :aria-label="isZh ? '解绑' : 'Unlink'" @click="deleteRouteMapping(r.id)" />
          </div>
        </div>
      </section>
      <div v-if="!pending && !filtered.length" class="text-center py-14 text-sm text-stone-500">{{ search ? (isZh ? '没有匹配项' : 'No matches') : (isZh ? '暂无供应商' : 'No providers yet') }}</div>
    </div>

    <!-- Probe Result -->
    <UModal :open="!!testResult" :title="testResult?.provider.name" @update:open="testResult = null">
      <template #body>
      <div v-if="testResult" class="space-y-3">
        <div class="flex items-center gap-2">
          <UBadge :color="testResult.result.ok ? 'success' : 'error'">
            {{ testResult.result.ok ? (isZh ? '连接成功' : 'Connected') : (isZh ? '连接失败' : 'Failed') }}
          </UBadge>
          <span class="text-xs text-stone-500">{{ testResult.result.latency_ms }} ms</span>
        </div>
      <div v-if="testResult.result.error" class="text-sm text-red-600 font-mono">{{ testResult.result.error }}</div>
      <div v-if="testResult.result.models?.length" class="space-y-2">
        <div class="text-xs text-slate-500">
          {{ isZh ? `发现 ${testResult.result.models.length} 个模型` : `Discovered ${testResult.result.models.length} models` }}
        </div>
        <UInput v-if="testResult.result.models.length > 8" v-model="modelSearch" icon="i-lucide-search" :placeholder="isZh ? '搜索模型' : 'Search models'" class="w-full" />
        <div class="flex flex-wrap gap-2 max-h-64 overflow-y-auto">
          <UButton
            v-for="m in testResult.result.models.filter((id: string) => id.toLowerCase().includes(modelSearch.toLowerCase()))"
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
      </div>
      </template>
    </UModal>

    <!-- Modal: Add Provider -->
    <UModal v-model:open="provModalOpen" :title="isZh ? '添加供应商' : 'Add Provider'">
      <template #body>
        <form class="space-y-4" @submit.prevent="saveProvider">
          <div class="flex gap-1 p-1 rounded-xl bg-stone-100">
            <button v-for="g in groups" :key="g.value" type="button" :disabled="savingProv" :aria-pressed="provForm.protocol === g.value"
              class="flex-1 flex justify-center items-center gap-1.5 py-2 rounded-lg text-sm font-medium cursor-pointer"
              :class="provForm.protocol === g.value ? 'bg-white text-stone-950 shadow-xs' : 'text-stone-500'"
              @click="setGroup(g.value)">
              <UIcon :name="g.icon" class="size-4 hidden sm:block" />{{ g.label }}
            </button>
          </div>
          <UFormField v-if="provForm.protocol === 'openai'" :label="isZh ? '预设' : 'Preset'">
            <USelect
              :model-value="selectedPreset"
              :items="presetOptions"
              :disabled="savingProv"
              class="w-full"
              @update:model-value="applyPreset"
            />
          </UFormField>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '名称' : 'Name'">
              <UInput v-model="provForm.name" required class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '标识' : 'Slug'">
              <UInput v-model="provForm.slug" placeholder="my-provider" required class="w-full" />
            </UFormField>
          </div>
          <UFormField :label="provForm.protocol === 'mcp' ? (isZh ? 'MCP 服务器 URL' : 'MCP server URL') : 'Base URL'">
            <UInput v-model="provForm.base_url" type="url" :placeholder="provForm.protocol === 'mcp' ? 'https://example.com/mcp' : 'https://api.example.com'" required class="w-full" />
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
          <UFormField :label="editProv?.protocol === 'mcp' ? (isZh ? 'MCP 服务器 URL' : 'MCP server URL') : 'Base URL'">
            <UInput v-model="editForm.base_url" type="url" required class="w-full" />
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

    <!-- Modal: Import Discovered Model with Merge + Cost Detection -->
    <UModal v-model:open="importModalOpen" :title="isZh ? '添加模型' : 'Add model'">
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
                    ? (isZh ? '上游报价' : 'Detected from upstream')
                    : importForm.pricing_source === 'reference'
                      ? (isZh ? '已匹配参考采购价' : 'Reference price matched')
                      : (isZh ? '无公开价 · 请手动核对成本' : 'Manual cost required')
                }}
              </UBadge>
            </div>
            <UInput v-model.trim="importForm.upstream_model" :readonly="discovered" required :placeholder="isZh ? '上游模型 ID' : 'Upstream model ID'" class="w-full" />
          </div>

          <div class="flex gap-2">
            <UButton
              type="button"
              size="xs"
              :variant="importForm.mode === 'merge' ? 'solid' : 'outline'"
              :disabled="!capabilities.length"
              @click="importForm.mode = 'merge'"
            >
              {{ isZh ? '加入模型池' : 'Existing model' }}
            </UButton>
            <UButton
              type="button"
              size="xs"
              :variant="importForm.mode === 'new' ? 'solid' : 'outline'"
              @click="importForm.mode = 'new'"
            >
              {{ isZh ? '新建模型' : 'New model' }}
            </UButton>
          </div>

          <UFormField v-if="importForm.mode === 'merge'" :label="isZh ? '目标模型' : 'Target Model Pool'">
            <select v-model="importForm.target_capability_id" class="console-select w-full">
              <option v-for="c in capabilities" :key="c.id" :value="c.id">{{ c.slug }} ({{ c.name }})</option>
            </select>
          </UFormField>

          <template v-else>
            <UFormField :label="isZh ? '对外模型 ID' : 'Public Request Slug'">
              <UInput v-model="importForm.new_slug" placeholder="例如 deepseek-flash / deepseek-v3" required class="w-full" />
            </UFormField>
            <div class="grid grid-cols-2 gap-2.5">
              <UFormField :label="isZh ? '输入售价 ($/1M)' : 'Sell Input ($/1M)'">
                <UInput v-model.number="importForm.sell_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
              </UFormField>
              <UFormField :label="isZh ? '输出售价 ($/1M)' : 'Sell Output ($/1M)'">
                <UInput v-model.number="importForm.sell_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
              </UFormField>
            </div>
          </template>

          <div class="grid grid-cols-2 gap-2.5">
            <UFormField :label="isZh ? '输入成本 ($/1M)' : 'Procurement In ($/1M)'">
              <UInput v-model.number="importForm.procurement_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '输出成本 ($/1M)' : 'Procurement Out ($/1M)'">
              <UInput v-model.number="importForm.procurement_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存读取成本 ($/1M)' : 'Cache Read Cost ($/1M)'">
              <UInput v-model.number="importForm.procurement_cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存写入成本 ($/1M)' : 'Cache Write Cost ($/1M)'">
              <UInput v-model.number="importForm.procurement_cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>

          <details>
            <summary class="cursor-pointer text-sm text-stone-600">{{ isZh ? '路由设置' : 'Routing options' }}</summary>
          <div class="grid grid-cols-3 gap-2.5 mt-3">
            <UFormField :label="isZh ? '上游协议' : 'Protocol'">
              <select v-model="importForm.upstream_protocol" class="console-select w-full">
                <option value="auto">auto</option>
                <option value="openai_chat">openai_chat</option>
                <option value="openai_responses">openai_responses</option>
              </select>
            </UFormField>
            <UFormField :label="isZh ? '优先级' : 'Priority'">
              <UInput v-model.number="importForm.priority" type="number" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '权重' : 'Weight'">
              <UInput v-model.number="importForm.weight" type="number" class="w-full" />
            </UFormField>
          </div>

          </details>
          <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="importModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="importSaving" icon="i-lucide-check">
              {{ isZh ? '保存' : 'Save' }}
            </UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Edit Route Mapping (Public Model ID + Upstream Config + Costs) -->
    <UModal v-model:open="editRouteModalOpen" :title="isZh ? `编辑路由映射：${editingRoute?.provider_name || ''}` : 'Edit Route Mapping'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="saveEditRouteMapping">
          <UFormField :label="isZh ? '对外模型 ID' : 'Public model ID'">
            <UInput v-model="editRouteForm.public_slug" placeholder="例如 deepseek-flash / qwen3-4b" required class="w-full font-mono" />
          </UFormField>
          <UFormField :label="isZh ? '上游模型 ID' : 'Upstream Model ID'">
            <UInput v-model="editRouteForm.upstream_model" class="w-full font-mono" />
          </UFormField>
          <div class="grid grid-cols-2 gap-2.5">
            <UFormField :label="isZh ? '上游协议' : 'Protocol'">
              <select v-model="editRouteForm.upstream_protocol" class="console-select w-full">
                <option value="auto">auto</option>
                <option value="openai_chat">openai_chat</option>
                <option value="openai_responses">openai_responses</option>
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
          <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="editRouteModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="editRouteSaving">{{ isZh ? '保存修改' : 'Save' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>
  </div>
</template>
