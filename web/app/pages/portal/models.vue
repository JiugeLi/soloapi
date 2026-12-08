<script setup lang="ts">
definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const caps = ref<any[]>([])
const hasSoloAuto = ref(false)
const searchQuery = ref('')
const useOpen = ref(false)
const activeSlug = ref('solo-auto')
const codeTab = ref<'curl' | 'python' | 'js'>('curl')

onMounted(async () => {
  const res = await api<{ capabilities: any[]; has_solo_auto: boolean }>('/api/v1/portal/capabilities')
  caps.value = res.capabilities || []
  hasSoloAuto.value = res.has_solo_auto
})

const filtered = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return caps.value
  return caps.value.filter(c => c.slug.toLowerCase().includes(q) || c.name.toLowerCase().includes(q))
})

function openSnippet(slug: string) {
  activeSlug.value = slug
  useOpen.value = true
}

const snippet = computed(() => {
  const origin = import.meta.client ? window.location.origin : 'http://127.0.0.1:8080'
  if (codeTab.value === 'python') {
    return `from openai import OpenAI\nclient = OpenAI(base_url="${origin}/v1", api_key="sk-solo-YOUR_KEY")\nresp = client.chat.completions.create(model="${activeSlug.value}", messages=[{"role":"user","content":"Hello"}])\nprint(resp.choices[0].message.content)`
  }
  if (codeTab.value === 'js') {
    return `await fetch("${origin}/v1/chat/completions", {\n  method: "POST",\n  headers: { "Authorization": "Bearer sk-solo-YOUR_KEY", "Content-Type": "application/json" },\n  body: JSON.stringify({ model: "${activeSlug.value}", messages: [{ role: "user", content: "Hello" }] })\n});`
  }
  return `curl ${origin}/v1/chat/completions \\\n  -H "Authorization: Bearer sk-solo-YOUR_KEY" \\\n  -H "Content-Type: application/json" \\\n  -d '{"model":"${activeSlug.value}","messages":[{"role":"user","content":"Hello"}]}'`
})
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '可用模型与能力目录' : 'Models & Capabilities' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '查看当前空间开放的模型、Tool、MCP、Agent 及其公开资费' : 'Browse available models, tools, MCP servers, and published pricing.' }}
        </p>
      </div>
      <UInput v-model="searchQuery" icon="i-lucide-search" :placeholder="isZh ? '搜索模型名称...' : 'Search models...'" class="w-64" />
    </div>

    <UCard v-if="hasSoloAuto" class="border-blue-200 bg-blue-50/40">
      <div class="flex flex-wrap items-center justify-between gap-4">
        <div>
          <div class="flex items-center gap-2">
            <span class="font-mono font-bold text-blue-700">solo-auto</span>
            <UBadge color="primary" size="xs">{{ isZh ? '智能路由推荐' : 'Smart Router' }}</UBadge>
          </div>
          <p class="text-xs text-slate-600 mt-1">
            {{ isZh ? '根据请求复杂度自动路由至 T0–T3 档位最合适模型，兼顾速度与成本。' : 'Automatically selects the best T0-T3 model per request complexity.' }}
          </p>
        </div>
        <UButton size="sm" icon="i-lucide-code" @click="openSnippet('solo-auto')">
          {{ isZh ? '查看接入代码' : 'Code Snippet' }}
        </UButton>
      </div>
    </UCard>

    <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
      <UCard v-for="c in filtered" :key="c.id">
        <div class="flex items-start justify-between gap-2">
          <div>
            <div class="flex items-center gap-2">
              <UBadge size="xs" color="neutral">{{ c.kind }}</UBadge>
              <span class="font-mono font-semibold text-sm text-slate-900">{{ c.slug }}</span>
            </div>
            <div class="text-xs text-slate-500 mt-1">{{ c.name }}</div>
          </div>
          <UBadge v-if="c.solo_auto_tier !== null && c.solo_auto_tier !== undefined" size="xs" color="primary">
            T{{ c.solo_auto_tier }}
          </UBadge>
        </div>

        <div class="mt-4 text-xs text-slate-600">
          <div v-if="c.kind === 'model'">
            {{ isZh ? '输入' : 'In' }}: {{ formatNanoUSD(c.input_price_nano_usd) }}/1M · {{ isZh ? '输出' : 'Out' }}: {{ formatNanoUSD(c.output_price_nano_usd) }}/1M
          </div>
          <div v-else>
            {{ formatNanoUSD(c.unit_price_nano_usd) }} / {{ c.pricing_unit }}
          </div>
        </div>

        <UButton size="xs" variant="soft" block class="mt-4" icon="i-lucide-code" @click="openSnippet(c.slug)">
          {{ isZh ? '接入示例' : 'View Code' }}
        </UButton>
      </UCard>
    </div>

    <UModal v-model:open="useOpen" :title="`${isZh ? '接入示例' : 'Integration'}: ${activeSlug}`">
      <template #body>
        <div class="space-y-3">
          <div class="flex gap-1.5">
            <UButton size="xs" :variant="codeTab === 'curl' ? 'solid' : 'outline'" color="neutral" @click="codeTab = 'curl'">cURL</UButton>
            <UButton size="xs" :variant="codeTab === 'python' ? 'solid' : 'outline'" color="neutral" @click="codeTab = 'python'">Python</UButton>
            <UButton size="xs" :variant="codeTab === 'js' ? 'solid' : 'outline'" color="neutral" @click="codeTab = 'js'">Node.js</UButton>
          </div>
          <pre class="bg-slate-900 text-slate-100 text-xs p-3 rounded-lg overflow-x-auto whitespace-pre-wrap">{{ snippet }}</pre>
        </div>
      </template>
    </UModal>
  </div>
</template>
