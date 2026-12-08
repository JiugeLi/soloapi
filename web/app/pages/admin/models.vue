<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const capabilities = ref<any[]>([])
const routes = ref<any[]>([])
const searchQuery = ref('')
const kindFilter = ref<'all' | 'model' | 'tool' | 'mcp' | 'agent'>('all')
const errorMsg = ref('')
const notice = ref('')

// Create Modal
const createOpen = ref(false)
const createForm = reactive({
  kind: 'model',
  slug: '',
  name: '',
  input_usd_per_1m: 1.0,
  output_usd_per_1m: 2.0,
  unit_usd: 0.0,
  procurement_usd_per_1m: 0.5,
  solo_auto_tier: '' as string | number,
})

// Edit Modal
const editOpen = ref(false)
const editingCap = ref<any>(null)
const editForm = reactive({
  name: '',
  input_usd_per_1m: 0,
  output_usd_per_1m: 0,
  unit_usd: 0,
  procurement_usd_per_1m: 0,
  solo_auto_tier: '' as string | number,
  is_enabled: true,
})

// Use / Debug Dialog (mirrors original UseModelDialog)
const useOpen = ref(false)
const useCap = ref<any>(null)
const useTab = ref<'curl' | 'python' | 'js'>('curl')
const apiKeys = ref<any[]>([])
const testKey = ref('')
const testPrompt = ref('你好，请简单介绍你自己。')
const testLoading = ref(false)
const testReply = ref('')

async function load() {
  const [cRes, rRes, kRes] = await Promise.all([
    api<{ capabilities: any[] }>('/api/v1/capabilities'),
    api<{ routes: any[] }>('/api/v1/routes'),
    api<{ api_keys: any[] }>('/api/v1/api-keys'),
  ])
  capabilities.value = cRes.capabilities || []
  routes.value = rRes.routes || []
  apiKeys.value = kRes.api_keys || []
}

onMounted(load)

const routesByCapId = computed(() => {
  const map: Record<string, any[]> = {}
  for (const r of routes.value) {
    if (!map[r.capability_id]) map[r.capability_id] = []
    map[r.capability_id].push(r)
  }
  return map
})

const filtered = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return capabilities.value.filter((c) => {
    if (kindFilter.value !== 'all' && c.kind !== kindFilter.value) return false
    if (!q) return true
    return c.slug.toLowerCase().includes(q) || c.name.toLowerCase().includes(q)
  })
})

const stats = computed(() => {
  const total = capabilities.value.length
  const enabled = capabilities.value.filter(c => c.is_enabled).length
  const soloAutoCount = capabilities.value.filter(c => c.kind === 'model' && c.solo_auto_tier !== null && c.solo_auto_tier !== undefined).length
  return { total, enabled, soloAutoCount }
})

async function createCapability() {
  errorMsg.value = ''
  try {
    const tier = createForm.solo_auto_tier === '' ? null : Number(createForm.solo_auto_tier)
    await api('/api/v1/capabilities', {
      method: 'POST',
      body: JSON.stringify({
        kind: createForm.kind,
        slug: createForm.slug,
        name: createForm.name || createForm.slug,
        input_price_nano_usd: Math.round(Number(createForm.input_usd_per_1m) * 1_000_000_000),
        output_price_nano_usd: Math.round(Number(createForm.output_usd_per_1m) * 1_000_000_000),
        unit_price_nano_usd: Math.round(Number(createForm.unit_usd) * 1_000_000_000),
        procurement_nano_usd: Math.round(Number(createForm.procurement_usd_per_1m) * 1_000_000_000),
        solo_auto_tier: tier,
      }),
    })
    createOpen.value = false
    createForm.slug = ''
    createForm.name = ''
    notice.value = isZh.value ? '模型/能力已加入模型广场' : 'Capability added'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

function openEdit(c: any) {
  editingCap.value = c
  editForm.name = c.name
  editForm.input_usd_per_1m = Number(c.input_price_nano_usd || 0) / 1_000_000_000
  editForm.output_usd_per_1m = Number(c.output_price_nano_usd || 0) / 1_000_000_000
  editForm.unit_usd = Number(c.unit_price_nano_usd || 0) / 1_000_000_000
  editForm.procurement_usd_per_1m = Number(c.procurement_nano_usd || 0) / 1_000_000_000
  editForm.solo_auto_tier = c.solo_auto_tier === null || c.solo_auto_tier === undefined ? '' : c.solo_auto_tier
  editForm.is_enabled = c.is_enabled
  editOpen.value = true
}

async function saveEdit() {
  if (!editingCap.value) return
  errorMsg.value = ''
  try {
    const tier = editForm.solo_auto_tier === '' ? null : Number(editForm.solo_auto_tier)
    await api(`/api/v1/capabilities/${editingCap.value.id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        name: editForm.name,
        input_price_nano_usd: Math.round(Number(editForm.input_usd_per_1m) * 1_000_000_000),
        output_price_nano_usd: Math.round(Number(editForm.output_usd_per_1m) * 1_000_000_000),
        unit_price_nano_usd: Math.round(Number(editForm.unit_usd) * 1_000_000_000),
        procurement_nano_usd: Math.round(Number(editForm.procurement_usd_per_1m) * 1_000_000_000),
        solo_auto_tier: tier,
        is_enabled: editForm.is_enabled,
      }),
    })
    editOpen.value = false
    notice.value = isZh.value ? `已更新「${editingCap.value.slug}」定价与路由档位` : 'Updated capability'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function toggleEnabled(c: any) {
  await api(`/api/v1/capabilities/${c.id}`, {
    method: 'PATCH',
    body: JSON.stringify({ is_enabled: !c.is_enabled }),
  })
  await load()
}

async function removeCapability(id: string) {
  await api(`/api/v1/capabilities/${id}`, { method: 'DELETE' })
  await load()
}

function openUseDialog(c: any) {
  useCap.value = c
  testReply.value = ''
  useOpen.value = true
}

const curlSnippet = computed(() => {
  if (!useCap.value) return ''
  const origin = import.meta.client ? window.location.origin : 'http://127.0.0.1:8080'
  const key = testKey.value || 'sk-solo-YOUR_API_KEY'
  if (useCap.value.kind === 'model') {
    return `curl ${origin}/v1/chat/completions \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"${useCap.value.slug}","messages":[{"role":"user","content":"Hello"}]}'`
  }
  return `curl ${origin}/v1/capabilities/${useCap.value.slug}/invoke \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"query":"hello"}'`
})

const pythonSnippet = computed(() => {
  if (!useCap.value) return ''
  const origin = import.meta.client ? window.location.origin : 'http://127.0.0.1:8080'
  const key = testKey.value || 'sk-solo-YOUR_API_KEY'
  return `from openai import OpenAI
client = OpenAI(base_url="${origin}/v1", api_key="${key}")
resp = client.chat.completions.create(
    model="${useCap.value.slug}",
    messages=[{"role": "user", "content": "Hello"}]
)
print(resp.choices[0].message.content)`
})

const jsSnippet = computed(() => {
  if (!useCap.value) return ''
  const origin = import.meta.client ? window.location.origin : 'http://127.0.0.1:8080'
  const key = testKey.value || 'sk-solo-YOUR_API_KEY'
  return `const res = await fetch("${origin}/v1/chat/completions", {
  method: "POST",
  headers: { "Authorization": "Bearer ${key}", "Content-Type": "application/json" },
  body: JSON.stringify({ model: "${useCap.value.slug}", messages: [{ role: "user", content: "Hello" }] })
});
console.log(await res.json());`
})

const activeSnippet = computed(() => useTab.value === 'python' ? pythonSnippet.value : useTab.value === 'js' ? jsSnippet.value : curlSnippet.value)

async function runLiveTest() {
  if (!useCap.value || !testKey.value.trim()) {
    testReply.value = isZh.value ? '请先在 SoloMux 门户创建一个 sk-solo-... Key 并填入上方输入框' : 'Please enter an API Key'
    return
  }
  testLoading.value = true
  testReply.value = ''
  try {
    const url = useCap.value.kind === 'model' ? '/v1/chat/completions' : `/v1/capabilities/${useCap.value.slug}/invoke`
    const payload = useCap.value.kind === 'model'
      ? { model: useCap.value.slug, messages: [{ role: 'user', content: testPrompt.value }] }
      : { input: testPrompt.value }
    const res = await fetch(url, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'Authorization': `Bearer ${testKey.value.trim()}`,
      },
      body: JSON.stringify(payload),
    })
    const text = await res.text()
    testReply.value = `HTTP ${res.status}\n\n${text}`
  } catch (e: any) {
    testReply.value = e.message
  } finally {
    testLoading.value = false
  }
}
</script>

<template>
  <div class="space-y-6">
    <!-- Header -->
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '模型广场与统一能力定价' : 'Model Marketplace & Pricing' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '集中管理平台发布的模型/Tool/MCP/Agent 定价、solo-auto 智能路由档位、启停状态与在线调试' : 'Manage published models/capabilities, USD tariffs, solo-auto tiers, and live test calls.' }}
        </p>
      </div>
      <div class="flex gap-2">
        <UButton to="/admin/providers" variant="outline" color="neutral" icon="i-lucide-boxes">
          {{ isZh ? '供应商管理' : 'Providers' }}
        </UButton>
        <UButton icon="i-lucide-plus" @click="createOpen = true">
          {{ isZh ? '新增模型 / 能力' : 'New Model / Capability' }}
        </UButton>
      </div>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <!-- Summary KPIs -->
    <div class="grid grid-cols-1 sm:grid-cols-3 gap-4">
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '已收录模型与能力' : 'Total Catalog Items' }}</div>
        <div class="text-2xl font-bold text-slate-900 mt-1">{{ stats.total }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '当前启用上架' : 'Active / Enabled' }}</div>
        <div class="text-2xl font-bold text-emerald-600 mt-1">{{ stats.enabled }}</div>
      </UCard>
      <UCard>
        <div class="text-xs text-slate-500">{{ isZh ? '参与 solo-auto 智能路由模型' : 'solo-auto Tiered Models' }}</div>
        <div class="text-2xl font-bold text-blue-600 mt-1">{{ stats.soloAutoCount }}</div>
      </UCard>
    </div>

    <!-- Filter Bar -->
    <UCard>
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex flex-wrap gap-1.5">
          <UButton
            v-for="k in (['all', 'model', 'tool', 'mcp', 'agent'] as const)"
            :key="k"
            size="xs"
            :variant="kindFilter === k ? 'solid' : 'outline'"
            :color="kindFilter === k ? 'primary' : 'neutral'"
            @click="kindFilter = k"
          >
            {{ k === 'all' ? (isZh ? '全部' : 'All') : k.toUpperCase() }}
          </UButton>
        </div>
        <UInput v-model="searchQuery" icon="i-lucide-search" :placeholder="isZh ? '搜索模型或能力名称...' : 'Search model slug...'" class="w-64" />
      </div>
    </UCard>

    <!-- Marketplace Table -->
    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '模型 / 能力' : 'Model / Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '关联供应商' : 'Providers' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? 'solo-auto 档位' : 'solo-auto' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '售价 (USD)' : 'Published Tariff' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="c in filtered" :key="c.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3">
                <div class="flex items-center gap-2">
                  <UBadge size="xs" color="neutral" variant="subtle">{{ c.kind }}</UBadge>
                  <span class="font-semibold font-mono text-slate-900">{{ c.slug }}</span>
                </div>
                <div class="text-xs text-slate-400 mt-0.5">{{ c.name }}</div>
              </td>
              <td class="px-4 py-3">
                <div class="flex flex-wrap gap-1">
                  <UBadge v-for="r in (routesByCapId[c.id] || [])" :key="r.id" size="xs" variant="outline">
                    {{ r.provider_name }}
                  </UBadge>
                  <span v-if="!(routesByCapId[c.id] || []).length" class="text-xs text-amber-600">
                    {{ isZh ? '未绑定路由' : 'No route' }}
                  </span>
                </div>
              </td>
              <td class="px-4 py-3">
                <UBadge v-if="c.solo_auto_tier !== null && c.solo_auto_tier !== undefined" color="primary" size="xs">
                  T{{ c.solo_auto_tier }}
                </UBadge>
                <span v-else class="text-xs text-slate-400">-</span>
              </td>
              <td class="px-4 py-3 text-xs">
                <div v-if="c.kind === 'model'">
                  In {{ formatNanoUSD(c.input_price_nano_usd) }}/1M · Out {{ formatNanoUSD(c.output_price_nano_usd) }}/1M
                </div>
                <div v-else>
                  {{ formatNanoUSD(c.unit_price_nano_usd) }} / {{ c.pricing_unit }}
                </div>
              </td>
              <td class="px-4 py-3">
                <UBadge :color="c.is_enabled ? 'success' : 'neutral'" size="xs">
                  {{ c.is_enabled ? (isZh ? '已上架' : 'Enabled') : (isZh ? '已下架' : 'Disabled') }}
                </UBadge>
              </td>
              <td class="px-4 py-3 text-right space-x-1.5">
                <UButton size="xs" variant="soft" color="primary" icon="i-lucide-play" @click="openUseDialog(c)">
                  {{ isZh ? '使用 / 测试' : 'Use' }}
                </UButton>
                <UButton size="xs" variant="ghost" color="neutral" icon="i-lucide-pencil" @click="openEdit(c)" />
                <UButton size="xs" variant="ghost" :color="c.is_enabled ? 'warning' : 'success'" :icon="c.is_enabled ? 'i-lucide-power-off' : 'i-lucide-power'" @click="toggleEnabled(c)" />
                <UButton size="xs" variant="ghost" color="error" icon="i-lucide-trash-2" @click="removeCapability(c.id)" />
              </td>
            </tr>
            <tr v-if="!filtered.length">
              <td colspan="6" class="px-4 py-10 text-center text-slate-400">
                {{ isZh ? '暂无匹配模型，请先在「供应商管理」测活并一键导入上游模型，或点击右上角「新增模型 / 能力」' : 'No matching capabilities.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Create Modal -->
    <UModal v-model:open="createOpen" :title="isZh ? '新增模型 / 能力' : 'Create Capability'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="createCapability">
          <UFormField :label="isZh ? '能力类型' : 'Kind'">
            <select v-model="createForm.kind" class="console-select w-full">
              <option value="model">model</option>
              <option value="tool">tool</option>
              <option value="mcp">mcp</option>
              <option value="agent">agent</option>
            </select>
          </UFormField>
          <UFormField :label="isZh ? '对外调用 Slug' : 'Slug'">
            <UInput v-model="createForm.slug" placeholder="deepseek-chat / gpt-4o" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '展示名称' : 'Display Name'">
            <UInput v-model="createForm.name" placeholder="DeepSeek V3" class="w-full" />
          </UFormField>
          <div v-if="createForm.kind === 'model'" class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '输入售价 ($ / 1M tokens)' : 'Input USD / 1M'">
              <UInput v-model.number="createForm.input_usd_per_1m" type="number" step="0.001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '输出售价 ($ / 1M tokens)' : 'Output USD / 1M'">
              <UInput v-model.number="createForm.output_usd_per_1m" type="number" step="0.001" class="w-full" />
            </UFormField>
          </div>
          <UFormField v-else :label="isZh ? '单次调用售价 ($)' : 'Unit Price USD'">
            <UInput v-model.number="createForm.unit_usd" type="number" step="0.0001" class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? 'solo-auto 智能路由档位' : 'solo-auto Tier'">
            <select v-model="createForm.solo_auto_tier" class="console-select w-full">
              <option value="">{{ isZh ? '不加入 solo-auto' : 'None' }}</option>
              <option :value="0">T0 (Fast / 简单问答)</option>
              <option :value="1">T1 (Balanced / 日常任务)</option>
              <option :value="2">T2 (Capable / 较复杂推理)</option>
              <option :value="3">T3 (Strong / 架构与代码)</option>
            </select>
          </UFormField>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="createOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '保存' : 'Create' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Edit Pricing & Tier Modal -->
    <UModal v-model:open="editOpen" :title="isZh ? `编辑模型定价：${editingCap?.slug || ''}` : 'Edit Pricing'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="saveEdit">
          <UFormField :label="isZh ? '展示名称' : 'Name'">
            <UInput v-model="editForm.name" required class="w-full" />
          </UFormField>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '输入售价 ($ / 1M)' : 'Input USD / 1M'">
              <UInput v-model.number="editForm.input_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '输出售价 ($ / 1M)' : 'Output USD / 1M'">
              <UInput v-model.number="editForm.output_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '采购成本 ($ / 1M)' : 'Procurement USD / 1M'">
              <UInput v-model.number="editForm.procurement_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '单次计费 ($)' : 'Unit USD'">
              <UInput v-model.number="editForm.unit_usd" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
          <UFormField :label="isZh ? 'solo-auto 智能路由档位' : 'solo-auto Tier'">
            <select v-model="editForm.solo_auto_tier" class="console-select w-full">
              <option value="">{{ isZh ? '不加入 solo-auto' : 'None' }}</option>
              <option :value="0">T0 (Fast)</option>
              <option :value="1">T1 (Balanced)</option>
              <option :value="2">T2 (Capable)</option>
              <option :value="3">T3 (Strong)</option>
            </select>
          </UFormField>
          <label class="flex items-center gap-2 text-sm cursor-pointer">
            <input v-model="editForm.is_enabled" type="checkbox">
            <span>{{ isZh ? '启用并对外可见' : 'Enabled' }}</span>
          </label>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="editOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '保存更新' : 'Save' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Use / Debug Modal -->
    <UModal v-model:open="useOpen" :title="isZh ? `调用调试：${useCap?.slug || ''}` : `Use ${useCap?.slug || ''}`">
      <template #body>
        <div class="space-y-4">
          <div>
            <div class="flex gap-1.5 mb-2">
              <UButton size="xs" :variant="useTab === 'curl' ? 'solid' : 'outline'" color="neutral" @click="useTab = 'curl'">cURL</UButton>
              <UButton size="xs" :variant="useTab === 'python' ? 'solid' : 'outline'" color="neutral" @click="useTab = 'python'">Python SDK</UButton>
              <UButton size="xs" :variant="useTab === 'js' ? 'solid' : 'outline'" color="neutral" @click="useTab = 'js'">Node.js</UButton>
            </div>
            <pre class="bg-slate-900 text-slate-100 text-xs p-3 rounded-lg overflow-x-auto whitespace-pre-wrap">{{ activeSnippet }}</pre>
          </div>
          <UFormField :label="isZh ? `输入 Gateway API Key（你当前有 ${apiKeys.length} 个有效 Key）` : 'Gateway API Key'">
            <UInput v-model="testKey" placeholder="sk-solo-..." class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '测试输入' : 'Test Prompt'">
            <UTextarea v-model="testPrompt" :rows="2" class="w-full" />
          </UFormField>
          <UButton block :loading="testLoading" icon="i-lucide-send" @click="runLiveTest">
            {{ isZh ? '立即发送真实请求测试' : 'Run Live Request' }}
          </UButton>
          <pre v-if="testReply" class="bg-slate-900 text-emerald-300 text-xs p-3 rounded-lg overflow-x-auto max-h-56 whitespace-pre-wrap">{{ testReply }}</pre>
        </div>
      </template>
    </UModal>
  </div>
</template>
