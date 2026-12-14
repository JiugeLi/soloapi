<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const activeTab = ref<'pools' | 'solo-auto'>('pools')
const capabilities = ref<any[]>([])
const routes = ref<any[]>([])
const providers = ref<any[]>([])
const metricsByRouteId = ref<Record<string, any>>({})

const prompt = ref('请设计一个支持高并发的 PostgreSQL 分布式账本架构，给出 Go 核心事务代码。')
const hasTools = ref(true)
const simResult = ref<any>(null)
const simLoading = ref(false)
const errorMsg = ref('')
const notice = ref('')

// Selected model to add into each solo-auto tier
const tierPick = reactive<Record<number, string>>({ 0: '', 1: '', 2: '', 3: '' })

// Edit Route Modal (4-part procurement costs + protocol/priority/weight)
const editRouteOpen = ref(false)
const editingRoute = ref<any>(null)
const editRouteForm = reactive({
  upstream_model: '',
  upstream_path: '',
  upstream_protocol: 'auto',
  procurement_in_usd_per_1m: 0,
  procurement_out_usd_per_1m: 0,
  procurement_cache_read_usd_per_1m: 0,
  procurement_cache_write_usd_per_1m: 0,
  priority: 100,
  weight: 100,
  is_enabled: true,
})

// Add Route Modal
const addRouteOpen = ref(false)
const addRouteCap = ref<any>(null)
const addRouteForm = reactive({
  provider_id: '',
  upstream_model: '',
  upstream_protocol: 'auto',
  procurement_in_usd_per_1m: 0,
  procurement_out_usd_per_1m: 0,
  procurement_cache_read_usd_per_1m: 0,
  procurement_cache_write_usd_per_1m: 0,
  priority: 100,
  weight: 100,
})

// Merge Duplicate Models Modal
const mergeOpen = ref(false)
const mergeForm = reactive({
  source_capability_id: '',
  target_capability_id: '',
})
const merging = ref(false)

const tierMeta = [
  { tier: 0, title: 'T0 · Fast', desc: '简单问答、打招呼、轻量翻译与快速分类' },
  { tier: 1, title: 'T1 · Balanced', desc: '日常写作、中等长度上下文与常规对话' },
  { tier: 2, title: 'T2 · Capable', desc: '长文本理解、工具调用与多轮复杂任务' },
  { tier: 3, title: 'T3 · Strong', desc: '架构设计、代码生成、复杂排错与深度推理' },
]

async function load() {
  const [cRes, rRes, pRes, mRes] = await Promise.all([
    api<{ capabilities: any[] }>('/api/v1/capabilities?kind=model'),
    api<{ routes: any[] }>('/api/v1/routes'),
    api<{ providers: any[] }>('/api/v1/providers'),
    api<{ metrics: any[] }>('/api/v1/router/metrics').catch(() => ({ metrics: [] })),
  ])
  capabilities.value = cRes.capabilities || []
  routes.value = (rRes.routes || []).filter(r => r.capability_kind === 'model')
  providers.value = pRes.providers || []
  const mMap: Record<string, any> = {}
  for (const m of (mRes.metrics || [])) {
    mMap[m.route_id] = m
  }
  metricsByRouteId.value = mMap
  if (!addRouteForm.provider_id && providers.value.length) {
    addRouteForm.provider_id = providers.value[0].id
  }
  if (capabilities.value.length >= 2) {
    if (!mergeForm.source_capability_id) mergeForm.source_capability_id = capabilities.value[0].id
    if (!mergeForm.target_capability_id) mergeForm.target_capability_id = capabilities.value[1].id
  }
  for (const t of [0, 1, 2, 3]) {
    const avail = availableModelsForTier(t)
    if (avail.length && !avail.some(m => m.id === tierPick[t])) {
      tierPick[t] = avail[0].id
    } else if (!avail.length) {
      tierPick[t] = ''
    }
  }
}

onMounted(load)

const routesByCapId = computed(() => {
  const map: Record<string, any[]> = {}
  for (const r of routes.value) {
    const routes = (map[r.capability_id] ??= [])
    routes.push(r)
  }
  return map
})

function capTiers(c: any): number[] {
  if (Array.isArray(c.solo_auto_tiers) && c.solo_auto_tiers.length) return c.solo_auto_tiers
  if (c.solo_auto_tier !== null && c.solo_auto_tier !== undefined) return [c.solo_auto_tier]
  return []
}

function modelsInTier(tier: number) {
  return capabilities.value.filter(c => capTiers(c).includes(tier))
}

function availableModelsForTier(tier: number) {
  return capabilities.value.filter(c => !capTiers(c).includes(tier))
}

async function addModelToTier(tier: number) {
  const capId = tierPick[tier]
  const cap = capabilities.value.find(c => c.id === capId)
  if (!cap) return
  const next = Array.from(new Set([...capTiers(cap), tier])).sort((a, b) => a - b)
  errorMsg.value = ''
  try {
    await api(`/api/v1/capabilities/${cap.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ solo_auto_tiers: next }),
    })
    notice.value = isZh.value ? `已将「${cap.slug}」加入 T${tier} 路由档位` : `Added ${cap.slug} to T${tier}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function removeModelFromTier(cap: any, tier: number) {
  const next = capTiers(cap).filter(t => t !== tier)
  errorMsg.value = ''
  try {
    await api(`/api/v1/capabilities/${cap.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ solo_auto_tiers: next }),
    })
    notice.value = isZh.value ? `已从 T${tier} 移除「${cap.slug}」` : `Removed ${cap.slug} from T${tier}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function updateStrategy(cap: any, strategy: string) {
  errorMsg.value = ''
  try {
    await api(`/api/v1/capabilities/${cap.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ routing_strategy: strategy }),
    })
    cap.routing_strategy = strategy
    notice.value = isZh.value ? `已将「${cap.slug}」调度策略切换为 ${strategy}` : `Strategy updated to ${strategy}`
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

function openEditRoute(r: any) {
  editingRoute.value = r
  editRouteForm.upstream_model = r.upstream_model || ''
  editRouteForm.upstream_path = r.upstream_path || ''
  editRouteForm.upstream_protocol = r.upstream_protocol || 'auto'
  editRouteForm.procurement_in_usd_per_1m = Number(r.procurement_input_nano_usd || 0) / 1_000_000_000
  editRouteForm.procurement_out_usd_per_1m = Number(r.procurement_output_nano_usd || 0) / 1_000_000_000
  editRouteForm.procurement_cache_read_usd_per_1m = Number(r.procurement_cache_read_nano_usd || 0) / 1_000_000_000
  editRouteForm.procurement_cache_write_usd_per_1m = Number(r.procurement_cache_write_nano_usd || 0) / 1_000_000_000
  editRouteForm.priority = r.priority ?? 100
  editRouteForm.weight = r.weight ?? 100
  editRouteForm.is_enabled = Boolean(r.is_enabled)
  editRouteOpen.value = true
}

async function saveEditRoute() {
  if (!editingRoute.value) return
  errorMsg.value = ''
  try {
    await api(`/api/v1/routes/${editingRoute.value.id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        upstream_model: editRouteForm.upstream_model,
        upstream_path: editRouteForm.upstream_path,
        upstream_protocol: editRouteForm.upstream_protocol,
        procurement_input_nano_usd: Math.round(Number(editRouteForm.procurement_in_usd_per_1m) * 1_000_000_000),
        procurement_output_nano_usd: Math.round(Number(editRouteForm.procurement_out_usd_per_1m) * 1_000_000_000),
        procurement_cache_read_nano_usd: Math.round(Number(editRouteForm.procurement_cache_read_usd_per_1m) * 1_000_000_000),
        procurement_cache_write_nano_usd: Math.round(Number(editRouteForm.procurement_cache_write_usd_per_1m) * 1_000_000_000),
        priority: Number(editRouteForm.priority),
        weight: Number(editRouteForm.weight),
        is_enabled: editRouteForm.is_enabled,
      }),
    })
    editRouteOpen.value = false
    notice.value = isZh.value ? '路由 4 项成本与调度参数已保存' : 'Route updated'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

function openAddRoute(cap: any) {
  addRouteCap.value = cap
  addRouteForm.upstream_model = cap.slug
  addRouteForm.upstream_protocol = 'auto'
  addRouteForm.procurement_in_usd_per_1m = 0
  addRouteForm.procurement_out_usd_per_1m = 0
  addRouteForm.procurement_cache_read_usd_per_1m = 0
  addRouteForm.procurement_cache_write_usd_per_1m = 0
  addRouteForm.priority = 100
  addRouteForm.weight = 100
  addRouteOpen.value = true
}

async function submitAddRoute() {
  if (!addRouteCap.value || !addRouteForm.provider_id) return
  errorMsg.value = ''
  try {
    await api(`/api/v1/capabilities/${addRouteCap.value.id}/routes`, {
      method: 'POST',
      body: JSON.stringify({
        provider_id: addRouteForm.provider_id,
        upstream_model: addRouteForm.upstream_model,
        upstream_protocol: addRouteForm.upstream_protocol,
        procurement_input_nano_usd: Math.round(Number(addRouteForm.procurement_in_usd_per_1m) * 1_000_000_000),
        procurement_output_nano_usd: Math.round(Number(addRouteForm.procurement_out_usd_per_1m) * 1_000_000_000),
        procurement_cache_read_nano_usd: Math.round(Number(addRouteForm.procurement_cache_read_usd_per_1m) * 1_000_000_000),
        procurement_cache_write_nano_usd: Math.round(Number(addRouteForm.procurement_cache_write_usd_per_1m) * 1_000_000_000),
        priority: Number(addRouteForm.priority),
        weight: Number(addRouteForm.weight),
      }),
    })
    addRouteOpen.value = false
    notice.value = isZh.value ? `已追加供应商路由到「${addRouteCap.value.slug}」` : 'Route added'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function deleteRoute(id: string) {
  errorMsg.value = ''
  try {
    await api(`/api/v1/routes/${id}`, { method: 'DELETE' })
    notice.value = isZh.value ? '已移除该上游路由' : 'Route deleted'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function submitMerge() {
  if (!mergeForm.source_capability_id || !mergeForm.target_capability_id) return
  errorMsg.value = ''
  merging.value = true
  try {
    const res = await api<{ moved_routes: number }>('/api/v1/capabilities/merge', {
      method: 'POST',
      body: JSON.stringify(mergeForm),
    })
    mergeOpen.value = false
    notice.value = isZh.value
      ? `模型合并完成，已迁移 ${res.moved_routes} 条上游路由并清理重复模型`
      : `Merged models (${res.moved_routes} routes moved)`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    merging.value = false
  }
}

async function simulate() {
  errorMsg.value = ''
  simLoading.value = true
  try {
    simResult.value = await api('/api/v1/router/simulate', {
      method: 'POST',
      body: JSON.stringify({
        messages: [{ role: 'user', content: prompt.value }],
        has_tools: hasTools.value,
      }),
    })
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    simLoading.value = false
  }
}
</script>

<template>
  <div class="space-y-6">
    <!-- Header -->
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '路由与调度中心' : 'Routing & Pool Center' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '统一编排“模型路由池”（多供应商接入、4 项成本价、价格/延迟优先调度）以及 solo-auto 多档位分配（同一模型可同时属于多个等级）' : 'Manage multi-provider model pools, 4-part procurement costs, routing strategies, and multi-tier solo-auto placement.' }}
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <UButton variant="outline" color="neutral" icon="i-lucide-refresh-cw" @click="load">
          {{ isZh ? '刷新指标' : 'Refresh' }}
        </UButton>
        <UButton
          v-if="capabilities.length >= 2"
          variant="soft"
          color="primary"
          icon="i-lucide-git-merge"
          @click="mergeOpen = true"
        >
          {{ isZh ? '合并重复模型' : 'Merge Models' }}
        </UButton>
      </div>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <!-- Tabs -->
    <div class="flex gap-2 border-b border-slate-200 pb-3">
      <UButton
        :variant="activeTab === 'pools' ? 'solid' : 'outline'"
        :color="activeTab === 'pools' ? 'primary' : 'neutral'"
        icon="i-lucide-git-branch"
        @click="activeTab = 'pools'"
      >
        {{ isZh ? `模型路由池 (${capabilities.length})` : `Model Pools (${capabilities.length})` }}
      </UButton>
      <UButton
        :variant="activeTab === 'solo-auto' ? 'solid' : 'outline'"
        :color="activeTab === 'solo-auto' ? 'primary' : 'neutral'"
        icon="i-lucide-sparkles"
        @click="activeTab = 'solo-auto'"
      >
        {{ isZh ? 'solo-auto 多档位分配' : 'solo-auto Tiers' }}
      </UButton>
    </div>

    <!-- Tab 1: Model Routing Pools -->
    <div v-if="activeTab === 'pools'" class="space-y-4">
      <UCard v-for="c in capabilities" :key="c.id">
        <template #header>
          <div class="flex flex-wrap items-center justify-between gap-3">
            <div class="space-y-0.5">
              <div class="flex items-center gap-2 flex-wrap">
                <span class="font-mono font-bold text-base text-slate-900">{{ c.slug }}</span>
                <UBadge :color="c.is_enabled ? 'success' : 'neutral'" size="xs">
                  {{ c.is_enabled ? (isZh ? '已上架' : 'ON') : (isZh ? '已下架' : 'OFF') }}
                </UBadge>
                <UBadge v-for="t in capTiers(c)" :key="t" color="primary" size="xs">
                  T{{ t }}
                </UBadge>
                <span class="text-xs text-slate-500">
                  {{ isZh ? '对外售价：' : 'Tariff:' }} In {{ formatNanoUSD(c.input_price_nano_usd) }} · Out {{ formatNanoUSD(c.output_price_nano_usd) }}
                </span>
              </div>
              <div class="text-xs text-slate-400">{{ c.name }}</div>
            </div>

            <div class="flex flex-wrap items-center gap-2">
              <select
                :value="c.routing_strategy || 'priority'"
                class="console-select text-xs py-1.5"
                @change="updateStrategy(c, ($event.target as HTMLSelectElement).value)"
              >
                <option value="priority">priority ({{ isZh ? '优先级主备' : 'Priority' }})</option>
                <option value="price_first">price_first ({{ isZh ? '价格优先' : 'Lowest Cost' }})</option>
                <option value="latency_first">latency_first ({{ isZh ? '延迟优先 EWMA' : 'Lowest Latency' }})</option>
                <option value="weighted_rr">weighted_rr ({{ isZh ? '加权轮询' : 'Weighted RR' }})</option>
              </select>
              <UButton size="xs" variant="soft" icon="i-lucide-plus" @click="openAddRoute(c)">
                {{ isZh ? '追加上游供应商' : 'Add Provider' }}
              </UButton>
            </div>
          </div>
        </template>

        <div class="overflow-x-auto">
          <table class="w-full text-xs text-left">
            <thead class="bg-slate-50/80 text-slate-500 border-b border-slate-200">
              <tr>
                <th class="px-3 py-2">{{ isZh ? '上游供应商' : 'Provider' }}</th>
                <th class="px-3 py-2">{{ isZh ? '实际请求 Model ID' : 'Upstream Model' }}</th>
                <th class="px-3 py-2">{{ isZh ? '上游协议' : 'Protocol' }}</th>
                <th class="px-3 py-2">{{ isZh ? '采购成本 ($/1M · 含缓存)' : 'Procurement Cost ($/1M)' }}</th>
                <th class="px-3 py-2">{{ isZh ? '优先级 / 权重' : 'Priority / Weight' }}</th>
                <th class="px-3 py-2">{{ isZh ? '实时延迟 / 状态' : 'EWMA / Status' }}</th>
                <th class="px-3 py-2 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100">
              <tr v-for="r in (routesByCapId[c.id] || [])" :key="r.id" class="hover:bg-slate-50/60">
                <td class="px-3 py-2.5 font-medium text-slate-900">{{ r.provider_name }}</td>
                <td class="px-3 py-2.5 font-mono text-slate-700">{{ r.upstream_model || c.slug }}</td>
                <td class="px-3 py-2.5">
                  <UBadge size="xs" variant="subtle">{{ r.upstream_protocol || 'auto' }}</UBadge>
                </td>
                <td class="px-3 py-2.5 font-mono space-y-0.5">
                  <template v-if="r.procurement_input_nano_usd || r.procurement_output_nano_usd || r.procurement_cache_read_nano_usd || r.procurement_cache_write_nano_usd">
                    <div>In {{ formatNanoUSD(r.procurement_input_nano_usd) }} · Out {{ formatNanoUSD(r.procurement_output_nano_usd) }}</div>
                    <div class="text-[11px] text-slate-400">
                      {{ isZh ? '缓存读' : 'CR' }} {{ formatNanoUSD(r.procurement_cache_read_nano_usd) }} · {{ isZh ? '缓存写' : 'CW' }} {{ formatNanoUSD(r.procurement_cache_write_nano_usd) }}
                    </div>
                  </template>
                  <span v-else class="text-amber-600">{{ isZh ? '未配置成本价' : 'Unset' }}</span>
                </td>
                <td class="px-3 py-2.5">P{{ r.priority }} · W{{ r.weight }}</td>
                <td class="px-3 py-2.5 font-mono">
                  <div class="flex items-center gap-1.5">
                    <UBadge :color="r.is_enabled ? 'success' : 'neutral'" size="xs">{{ r.is_enabled ? 'ON' : 'OFF' }}</UBadge>
                    <span v-if="metricsByRouteId[r.id]" class="text-blue-600">
                      {{ metricsByRouteId[r.id].ewma_ttfb_ms }}ms ({{ metricsByRouteId[r.id].samples }}次/{{ metricsByRouteId[r.id].errors }}错)
                    </span>
                    <span v-else class="text-slate-400">-</span>
                  </div>
                </td>
                <td class="px-3 py-2.5 text-right space-x-1">
                  <UButton size="xs" variant="ghost" color="neutral" icon="i-lucide-pencil" @click="openEditRoute(r)">
                    {{ isZh ? '改成本/权重' : 'Edit' }}
                  </UButton>
                  <UButton size="xs" variant="ghost" color="error" icon="i-lucide-trash-2" @click="deleteRoute(r.id)" />
                </td>
              </tr>
              <tr v-if="!(routesByCapId[c.id] || []).length">
                <td colspan="7" class="px-3 py-6 text-center text-slate-400">
                  {{ isZh ? '该模型池暂无绑定供应商，点击右上角「追加上游供应商」即可添加' : 'No routes attached.' }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </UCard>

      <UCard v-if="!capabilities.length">
        <div class="py-10 text-center text-sm text-slate-400">
          {{ isZh ? '暂无模型，请先在「供应商管理」添加供应商并导入模型' : 'No models configured.' }}
        </div>
      </UCard>
    </div>

    <!-- Tab 2: solo-auto Multi-Tier Placement & Simulator -->
    <div v-else class="space-y-6">
      <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-4">
        <UCard v-for="t in tierMeta" :key="t.tier">
          <template #header>
            <div class="flex items-center justify-between">
              <span class="font-semibold text-sm text-slate-900">{{ t.title }}</span>
              <UBadge size="xs" color="primary">{{ modelsInTier(t.tier).length }}</UBadge>
            </div>
          </template>
          <p class="text-xs text-slate-500 mb-3">{{ t.desc }}</p>
          <div class="space-y-2 mb-3">
            <div v-for="m in modelsInTier(t.tier)" :key="m.id" class="border border-slate-200 rounded-lg p-2.5 text-xs bg-slate-50/50">
              <div class="flex items-center justify-between gap-1">
                <span class="font-mono font-semibold text-slate-900 truncate">{{ m.slug }}</span>
                <div class="flex items-center gap-1 shrink-0">
                  <UBadge :color="m.is_enabled ? 'success' : 'neutral'" size="xs">{{ m.is_enabled ? 'ON' : 'OFF' }}</UBadge>
                  <UButton size="xs" variant="ghost" color="error" icon="i-lucide-x" @click="removeModelFromTier(m, t.tier)" />
                </div>
              </div>
              <div class="text-slate-500 mt-1">
                In {{ formatNanoUSD(m.input_price_nano_usd) }} / Out {{ formatNanoUSD(m.output_price_nano_usd) }}
              </div>
            </div>
            <div v-if="!modelsInTier(t.tier).length" class="text-xs text-slate-400 py-4 text-center border border-dashed rounded-lg">
              {{ isZh ? '暂未分配模型（将自动就近回退）' : 'No model assigned (auto-fallback active)' }}
            </div>
          </div>

          <div v-if="availableModelsForTier(t.tier).length" class="flex gap-1.5 pt-2 border-t border-slate-100">
            <select v-model="tierPick[t.tier]" class="console-select text-xs flex-1 min-w-0 py-1">
              <option v-for="m in availableModelsForTier(t.tier)" :key="m.id" :value="m.id">{{ m.slug }}</option>
            </select>
            <UButton size="xs" icon="i-lucide-plus" @click="addModelToTier(t.tier)">
              {{ isZh ? '加入' : 'Add' }}
            </UButton>
          </div>
        </UCard>
      </div>

      <UCard>
        <template #header>
          <h2 class="font-semibold text-slate-900">{{ isZh ? '在线路由决策模拟器' : 'Live solo-auto Route Simulator' }}</h2>
        </template>
        <div class="space-y-4">
          <UTextarea v-model="prompt" :rows="3" :placeholder="isZh ? '输入一段测试提示词，查看 solo-auto 会将其分配到哪个档位与模型...' : 'Enter prompt...'" class="w-full" />
          <div class="flex flex-wrap items-center justify-between gap-3">
            <label class="flex items-center gap-2 text-sm cursor-pointer">
              <input v-model="hasTools" type="checkbox">
              <span>{{ isZh ? '请求携带 Function Calling / Tools' : 'Request includes tools' }}</span>
            </label>
            <UButton :loading="simLoading" icon="i-lucide-zap" @click="simulate">
              {{ isZh ? '模拟 solo-auto 路由决策' : 'Simulate Route' }}
            </UButton>
          </div>

          <div v-if="simResult" class="bg-slate-50 border border-slate-200 rounded-xl p-4 space-y-2 text-sm">
            <div class="flex flex-wrap items-center gap-3">
              <UBadge color="primary">Tier T{{ simResult.tier }}</UBadge>
              <span class="font-mono text-xs text-slate-600">{{ simResult.reason }}</span>
            </div>
            <div class="text-slate-900">
              {{ isZh ? '最终选中模型：' : 'Selected Model:' }}
              <span v-if="simResult.selected_model" class="font-mono font-bold text-blue-600">{{ simResult.selected_model.slug }}</span>
              <span v-else class="text-red-600">{{ isZh ? '当前无可用分层模型（请先在上方将模型加入对应 T0–T3 档位）' : 'No available tiered model' }}</span>
            </div>
          </div>
        </div>
      </UCard>
    </div>

    <!-- Modal: Edit Route 4-Part Cost & Settings -->
    <UModal v-model:open="editRouteOpen" :title="isZh ? `编辑路由成本：${editingRoute?.provider_name || ''}` : 'Edit Route'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="saveEditRoute">
          <UFormField :label="isZh ? '上游实际模型 ID (upstream_model)' : 'Upstream Model ID'">
            <UInput v-model="editRouteForm.upstream_model" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '上游协议' : 'Upstream Protocol'">
            <select v-model="editRouteForm.upstream_protocol" class="console-select w-full">
              <option value="auto">auto ({{ isZh ? '自动探测/降级' : 'Auto' }})</option>
              <option value="openai_chat">openai_chat (/chat/completions)</option>
              <option value="openai_responses">openai_responses (/responses)</option>
              <option value="anthropic_messages">anthropic_messages (/messages)</option>
            </select>
          </UFormField>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '采购输入成本 ($/1M)' : 'Procurement In ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '采购输出成本 ($/1M)' : 'Procurement Out ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存读取成本 ($/1M)' : 'Cache Read Cost ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存写入成本 ($/1M)' : 'Cache Write Cost ($/1M)'">
              <UInput v-model.number="editRouteForm.procurement_cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '优先级 (越小越优先)' : 'Priority'">
              <UInput v-model.number="editRouteForm.priority" type="number" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '加权轮询权重' : 'Weight'">
              <UInput v-model.number="editRouteForm.weight" type="number" class="w-full" />
            </UFormField>
          </div>
          <label class="flex items-center gap-2 text-sm cursor-pointer">
            <input v-model="editRouteForm.is_enabled" type="checkbox">
            <span>{{ isZh ? '启用该供应商路由' : 'Route Enabled' }}</span>
          </label>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="editRouteOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '保存修改' : 'Save' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Add Provider Route to Pool -->
    <UModal v-model:open="addRouteOpen" :title="isZh ? `为「${addRouteCap?.slug || ''}」追加供应商路由` : 'Add Provider Route'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="submitAddRoute">
          <UFormField :label="isZh ? '上游供应商' : 'Provider'">
            <select v-model="addRouteForm.provider_id" class="console-select w-full">
              <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }} ({{ p.protocol }})</option>
            </select>
          </UFormField>
          <UFormField :label="isZh ? '该供应商实际模型 ID (upstream_model)' : 'Upstream Model ID'">
            <UInput v-model="addRouteForm.upstream_model" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '上游协议' : 'Upstream Protocol'">
            <select v-model="addRouteForm.upstream_protocol" class="console-select w-full">
              <option value="auto">auto</option>
              <option value="openai_chat">openai_chat</option>
              <option value="openai_responses">openai_responses</option>
              <option value="anthropic_messages">anthropic_messages</option>
            </select>
          </UFormField>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '采购输入成本 ($/1M)' : 'Procurement In ($/1M)'">
              <UInput v-model.number="addRouteForm.procurement_in_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '采购输出成本 ($/1M)' : 'Procurement Out ($/1M)'">
              <UInput v-model.number="addRouteForm.procurement_out_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存读取成本 ($/1M)' : 'Cache Read Cost ($/1M)'">
              <UInput v-model.number="addRouteForm.procurement_cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存写入成本 ($/1M)' : 'Cache Write Cost ($/1M)'">
              <UInput v-model.number="addRouteForm.procurement_cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '优先级' : 'Priority'">
              <UInput v-model.number="addRouteForm.priority" type="number" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '权重' : 'Weight'">
              <UInput v-model.number="addRouteForm.weight" type="number" class="w-full" />
            </UFormField>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="addRouteOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '确认追加' : 'Add Route' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Merge Duplicate Models -->
    <UModal v-model:open="mergeOpen" :title="isZh ? '合并重复模型到同一路由池' : 'Merge Duplicate Models'">
      <template #body>
        <form class="space-y-4" @submit.prevent="submitMerge">
          <div class="text-xs text-slate-500">
            {{ isZh ? '将「源模型」的所有上游供应商路由迁移到「目标模型」中，并删除多余的源模型条目，模型广场将只保留目标模型。' : 'Move all upstream routes from Source Model into Target Model and remove Source Model.' }}
          </div>
          <UFormField :label="isZh ? '源模型（将被合并删除）' : 'Source Model (to merge & delete)'">
            <select v-model="mergeForm.source_capability_id" class="console-select w-full">
              <option v-for="c in capabilities" :key="c.id" :value="c.id">
                {{ c.slug }} ({{ (routesByCapId[c.id] || []).length }} 路由)
              </option>
            </select>
          </UFormField>
          <UFormField :label="isZh ? '目标模型池（对外保留的 Slug）' : 'Target Model Pool (kept)'">
            <select v-model="mergeForm.target_capability_id" class="console-select w-full">
              <option v-for="c in capabilities" :key="c.id" :value="c.id">
                {{ c.slug }} ({{ (routesByCapId[c.id] || []).length }} 路由)
              </option>
            </select>
          </UFormField>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="mergeOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="merging" icon="i-lucide-git-merge">{{ isZh ? '确认合并' : 'Merge' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>
  </div>
</template>
