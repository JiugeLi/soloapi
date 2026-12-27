<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const capabilities = ref<any[]>([])
const routes = ref<any[]>([])
const searchQuery = ref('')
const errorMsg = ref('')
const notice = ref('')

// Create Modal
const createOpen = ref(false)
const createForm = reactive({
  slug: '',
  input_usd_per_1m: 1.0,
  output_usd_per_1m: 2.0,
  cache_read_usd_per_1m: 0.25,
  cache_write_usd_per_1m: 1.0,
})

// Edit Modal (Pure Marketplace Selling Tariff & Status)
const editOpen = ref(false)
const editingCap = ref<any>(null)
const editForm = reactive({
  slug: '',
  input_usd_per_1m: 0,
  output_usd_per_1m: 0,
  cache_read_usd_per_1m: 0,
  cache_write_usd_per_1m: 0,
  is_enabled: true,
})

// Use / Debug Dialog
const useOpen = ref(false)
const useCap = ref<any>(null)
const useTab = ref<'curl' | 'python' | 'js'>('curl')
const useProtocol = ref<'openai_chat' | 'openai_responses'>('openai_chat')
const apiKeys = ref<any[]>([])
const testKey = ref('')
const testPrompt = ref('你好，请简单介绍你自己。')
const testLoading = ref(false)
const testReply = ref('')

async function load() {
  const [cRes, rRes, kRes] = await Promise.all([
    api<{ capabilities: any[] }>('/api/v1/capabilities?kind=model'),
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
    const routes = (map[r.capability_id] ??= [])
    routes.push(r)
  }
  return map
})

const filtered = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return capabilities.value.filter((c) => {
    if (!q) return true
    return c.slug.toLowerCase().includes(q) || c.name.toLowerCase().includes(q)
  })
})

const stats = computed(() => {
  const total = capabilities.value.length
  const enabled = capabilities.value.filter(c => c.is_enabled).length
  const multiProviderCount = capabilities.value.filter(c => (routesByCapId.value[c.id] || []).length > 1).length
  return { total, enabled, multiProviderCount }
})

async function createCapability() {
  errorMsg.value = ''
  try {
    await api('/api/v1/capabilities', {
      method: 'POST',
      body: JSON.stringify({
        kind: 'model',
        slug: createForm.slug,
        name: createForm.slug,
        input_price_nano_usd: Math.round(Number(createForm.input_usd_per_1m) * 1_000_000_000),
        output_price_nano_usd: Math.round(Number(createForm.output_usd_per_1m) * 1_000_000_000),
        cache_read_price_nano_usd: Math.round(Number(createForm.cache_read_usd_per_1m) * 1_000_000_000),
        cache_write_price_nano_usd: Math.round(Number(createForm.cache_write_usd_per_1m) * 1_000_000_000),
      }),
    })
    createOpen.value = false
    createForm.slug = ''
    notice.value = isZh.value ? '已添加模型' : 'Model added'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

function openEdit(c: any) {
  editingCap.value = c
  editForm.slug = c.slug
  editForm.input_usd_per_1m = Number(c.input_price_nano_usd || 0) / 1_000_000_000
  editForm.output_usd_per_1m = Number(c.output_price_nano_usd || 0) / 1_000_000_000
  editForm.cache_read_usd_per_1m = Number(c.cache_read_price_nano_usd || 0) / 1_000_000_000
  editForm.cache_write_usd_per_1m = Number(c.cache_write_price_nano_usd || 0) / 1_000_000_000
  editForm.is_enabled = c.is_enabled
  editOpen.value = true
}

async function saveEdit() {
  if (!editingCap.value) return
  errorMsg.value = ''
  try {
    await api(`/api/v1/capabilities/${editingCap.value.id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        slug: editForm.slug,
        name: editForm.slug,
        input_price_nano_usd: Math.round(Number(editForm.input_usd_per_1m) * 1_000_000_000),
        output_price_nano_usd: Math.round(Number(editForm.output_usd_per_1m) * 1_000_000_000),
        cache_read_price_nano_usd: Math.round(Number(editForm.cache_read_usd_per_1m) * 1_000_000_000),
        cache_write_price_nano_usd: Math.round(Number(editForm.cache_write_usd_per_1m) * 1_000_000_000),
        is_enabled: editForm.is_enabled,
      }),
    })
    editOpen.value = false
    notice.value = isZh.value ? `已更新「${editingCap.value.slug}」对外定价` : 'Updated pricing'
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
  testKey.value = ''
  useCap.value = c
  testReply.value = ''
  useOpen.value = true
}

const curlSnippet = computed(() => {
  if (!useCap.value) return ''
  const origin = import.meta.client ? window.location.origin : 'http://127.0.0.1:8080'
  const key = testKey.value || 'sk-solo-YOUR_API_KEY'
  if (useProtocol.value === 'openai_responses') {
    return `curl ${origin}/v1/responses \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"${useCap.value.slug}","input":"Hello"}'`
  }
  return `curl ${origin}/v1/chat/completions \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"${useCap.value.slug}","messages":[{"role":"user","content":"Hello"}]}'`
})

const pythonSnippet = computed(() => {
  if (!useCap.value) return ''
  const origin = import.meta.client ? window.location.origin : 'http://127.0.0.1:8080'
  const key = testKey.value || 'sk-solo-YOUR_API_KEY'
  if (useProtocol.value === 'openai_responses') {
    return `from openai import OpenAI
client = OpenAI(base_url="${origin}/v1", api_key="${key}")
resp = client.responses.create(model="${useCap.value.slug}", input="Hello")
print(resp.output_text)`
  }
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
  const responses = useProtocol.value === 'openai_responses'
  const input = responses ? 'input: "Hello"' : 'messages: [{ role: "user", content: "Hello" }]'
  return `const res = await fetch("${origin}/v1/${responses ? 'responses' : 'chat/completions'}", {
  method: "POST",
  headers: { "Authorization": "Bearer ${key}", "Content-Type": "application/json" },
  body: JSON.stringify({ model: "${useCap.value.slug}", ${input} })
});
console.log(await res.json());`
})

const activeSnippet = computed(() => useTab.value === 'python' ? pythonSnippet.value : useTab.value === 'js' ? jsSnippet.value : curlSnippet.value)

async function runLiveTest() {
  if (!useCap.value || !testKey.value.trim()) {
    testReply.value = isZh.value ? '请输入 API Key' : 'Please enter an API Key'
    return
  }
  testLoading.value = true
  testReply.value = ''
  try {
    const responses = useProtocol.value === 'openai_responses'
    const url = responses ? '/v1/responses' : '/v1/chat/completions'
    const model = useCap.value.slug
    const payload = responses ? { model, input: testPrompt.value } : { model, messages: [{ role: 'user', content: testPrompt.value }] }
    const headers = { 'Content-Type': 'application/json', Authorization: `Bearer ${testKey.value.trim()}` }
    const res = await fetch(url, { method: 'POST', headers, body: JSON.stringify(payload) })
    const prov = res.headers.get('X-SoloAPI-Provider') || '-'
    const upProto = res.headers.get('X-SoloAPI-Upstream-Protocol') || '-'
    const text = await res.text()
    testReply.value = `HTTP ${res.status} · provider=${prov} · upstream_protocol=${upProto}\n\n${text}`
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
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '模型' : 'Models' }}</h1>
      </div>
      <div class="flex gap-2">
        <UButton to="/admin/router" variant="outline" color="neutral" icon="i-lucide-route">
          {{ isZh ? '路由' : 'Routing' }}
        </UButton>
        <UButton icon="i-lucide-plus" @click="createOpen = true">
          {{ isZh ? '添加模型' : 'Add model' }}
        </UButton>
      </div>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex gap-4 text-sm text-stone-500">
        <span>{{ isZh ? '全部' : 'Total' }} <b class="text-stone-900">{{ stats.total }}</b></span>
        <span>{{ isZh ? '启用' : 'Enabled' }} <b class="text-stone-900">{{ stats.enabled }}</b></span>
        <span>{{ isZh ? '多供应商' : 'Multi-provider' }} <b class="text-stone-900">{{ stats.multiProviderCount }}</b></span>
      </div>
      <UInput v-model="searchQuery" icon="i-lucide-search" :placeholder="isZh ? '搜索模型' : 'Search models'" class="w-full sm:w-60" />
    </div>

    <!-- Marketplace Table -->
    <UCard>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '模型 ID' : 'Model' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '路由' : 'Pool Size' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '售价 / 1M' : 'Price / 1M' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '状态' : 'Status' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="c in filtered" :key="c.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3">
                <div class="flex items-center gap-2">
                  <span class="font-semibold font-mono text-slate-900">{{ c.slug }}</span>
                </div>
                <div v-if="c.name !== c.slug" class="text-xs text-slate-400 mt-0.5">{{ c.name }}</div>
              </td>
              <td class="px-4 py-3">
                <NuxtLink to="/admin/router" class="inline-flex items-center gap-1.5 text-xs text-orange-700 hover:underline">
                  <UBadge :color="(routesByCapId[c.id] || []).length ? 'info' : 'warning'" size="xs" variant="subtle">
                    {{ (routesByCapId[c.id] || []).length }} {{ isZh ? '条' : 'routes' }}
                  </UBadge>
                </NuxtLink>
              </td>
              <td class="px-4 py-3 text-xs space-y-0.5">
                  <div>In {{ formatNanoUSD(c.input_price_nano_usd) }} · Out {{ formatNanoUSD(c.output_price_nano_usd) }}</div>
                  <div v-if="c.cache_read_price_nano_usd || c.cache_write_price_nano_usd" class="text-slate-400">
                    {{ isZh ? '缓存读' : 'CacheR' }} {{ formatNanoUSD(c.cache_read_price_nano_usd) }} · {{ isZh ? '缓存写' : 'CacheW' }} {{ formatNanoUSD(c.cache_write_price_nano_usd) }}
                  </div>
              </td>
              <td class="px-4 py-3">
                <UBadge :color="c.is_enabled ? 'success' : 'neutral'" size="xs">
                  {{ c.is_enabled ? (isZh ? '已上架' : 'Enabled') : (isZh ? '已下架' : 'Disabled') }}
                </UBadge>
              </td>
              <td class="px-4 py-3 text-right space-x-1.5 whitespace-nowrap">
                <UButton size="xs" variant="soft" color="primary" icon="i-lucide-play" @click="openUseDialog(c)">
                  {{ isZh ? '测试' : 'Use' }}
                </UButton>
                <UButton size="xs" variant="ghost" color="neutral" icon="i-lucide-pencil" @click="openEdit(c)" />
                <UButton size="xs" variant="ghost" :color="c.is_enabled ? 'warning' : 'success'" :icon="c.is_enabled ? 'i-lucide-power-off' : 'i-lucide-power'" @click="toggleEnabled(c)" />
                <UButton size="xs" variant="ghost" color="error" icon="i-lucide-trash-2" @click="removeCapability(c.id)" />
              </td>
            </tr>
            <tr v-if="!filtered.length">
              <td colspan="5" class="px-4 py-10 text-center text-slate-400">
                {{ isZh ? '未找到匹配项' : 'No matching models.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>

    <!-- Create Modal -->
    <UModal v-model:open="createOpen" :title="isZh ? '添加模型' : 'Add model'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="createCapability">
          <UFormField :label="isZh ? '对外模型 ID' : 'Public model ID'">
            <UInput v-model="createForm.slug" placeholder="deepseek-flash / gpt-4o" required class="w-full font-mono" />
          </UFormField>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '输入售价 ($ / 1M)' : 'Input USD / 1M'">
              <UInput v-model.number="createForm.input_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '输出售价 ($ / 1M)' : 'Output USD / 1M'">
              <UInput v-model.number="createForm.output_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存读取售价 ($ / 1M)' : 'Cache Read ($ / 1M)'">
              <UInput v-model.number="createForm.cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存写入售价 ($ / 1M)' : 'Cache Write ($ / 1M)'">
              <UInput v-model.number="createForm.cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="createOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '保存' : 'Create' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Edit Published Pricing Modal -->
    <UModal v-model:open="editOpen" :title="isZh ? `编辑对外定价：${editingCap?.slug || ''}` : 'Edit Tariff'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="saveEdit">
          <UFormField :label="isZh ? '对外模型 ID' : 'Public model ID'">
            <UInput v-model="editForm.slug" required class="w-full font-mono" />
          </UFormField>
          <div class="grid grid-cols-2 gap-3">
            <UFormField :label="isZh ? '输入售价 ($ / 1M)' : 'Input USD / 1M'">
              <UInput v-model.number="editForm.input_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '输出售价 ($ / 1M)' : 'Output USD / 1M'">
              <UInput v-model.number="editForm.output_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存读取售价 ($ / 1M)' : 'Cache Read ($ / 1M)'">
              <UInput v-model.number="editForm.cache_read_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '缓存写入售价 ($ / 1M)' : 'Cache Write ($ / 1M)'">
              <UInput v-model.number="editForm.cache_write_usd_per_1m" type="number" step="0.0001" class="w-full" />
            </UFormField>
          </div>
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
          <div class="flex flex-wrap gap-1.5">
            <UButton size="xs" :variant="useProtocol === 'openai_chat' ? 'solid' : 'outline'" @click="useProtocol = 'openai_chat'">Chat Completions</UButton>
            <UButton size="xs" :variant="useProtocol === 'openai_responses' ? 'solid' : 'outline'" @click="useProtocol = 'openai_responses'">Responses API</UButton>
          </div>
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
            {{ isZh ? '发送请求' : 'Run Live Request' }}
          </UButton>
          <pre v-if="testReply" class="bg-slate-900 text-emerald-300 text-xs p-3 rounded-lg overflow-x-auto max-h-56 whitespace-pre-wrap">{{ testReply }}</pre>
        </div>
      </template>
    </UModal>
  </div>
</template>
