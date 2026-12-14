<script setup lang="ts">
import type { UseKeyOption } from '~/components/UseModelDialog.vue'

definePageMeta({ layout: 'portal' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const caps = ref<any[]>([])
const apiKeys = ref<any[]>([])
const hasSoloAuto = ref(false)
const searchQuery = ref('')
const copiedSlug = ref('')

// UseModelDialog state
const useOpen = ref(false)
const activeSlug = ref('solo-auto')
const activeKind = ref('model')

onMounted(async () => {
  const [cRes, kRes] = await Promise.all([
    api<{ capabilities: any[]; has_solo_auto: boolean }>('/api/v1/portal/capabilities'),
    api<{ api_keys: any[] }>('/api/v1/api-keys').catch(() => ({ api_keys: [] })),
  ])
  caps.value = cRes.capabilities || []
  hasSoloAuto.value = cRes.has_solo_auto
  apiKeys.value = kRes.api_keys || []
})

const keyOptions = computed<UseKeyOption[]>(() =>
  apiKeys.value
    .filter(k => k.is_active !== false)
    .map(k => ({
      id: k.id,
      name: k.name,
      key_prefix: k.key_prefix,
    })),
)

const modelOptions = computed(() => {
  const list: Array<{ slug: string; name?: string; kind?: string }> = []
  if (hasSoloAuto.value) {
    list.push({ slug: 'solo-auto', name: isZh.value ? '智能路由推荐' : 'Smart Router', kind: 'model' })
  }
  for (const c of caps.value) {
    list.push({ slug: c.slug, name: c.name, kind: c.kind })
  }
  return list
})

const filtered = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return caps.value
  return caps.value.filter(c => c.slug.toLowerCase().includes(q) || c.name.toLowerCase().includes(q))
})

function openUse(slug: string, kind = 'model') {
  activeSlug.value = slug
  activeKind.value = kind
  useOpen.value = true
}

async function copySlug(slug: string) {
  try {
    await navigator.clipboard.writeText(slug)
    copiedSlug.value = slug
    setTimeout(() => {
      if (copiedSlug.value === slug) copiedSlug.value = ''
    }, 1500)
  } catch {
    // ignore clipboard errors
  }
}
</script>

<template>
  <div class="space-y-6">
    <!-- Header -->
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '可用模型与能力目录' : 'Models & Capabilities' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '浏览当前开放的模型、Tool、MCP、Agent 与资费，点击「使用」获取多协议接入代码' : 'Browse available models, capabilities, tariffs, and multi-protocol setup.' }}
        </p>
      </div>
      <UInput v-model="searchQuery" icon="i-lucide-search" :placeholder="isZh ? '搜索模型名称...' : 'Search models...'" class="w-64" />
    </div>

    <!-- solo-auto Featured Banner (user-friendly, no internal T0-T3 jargon) -->
    <div
      v-if="hasSoloAuto"
      class="rounded-2xl border border-blue-200/80 bg-gradient-to-r from-blue-50/90 via-indigo-50/50 to-white p-5 shadow-xs"
    >
      <div class="flex flex-wrap items-center justify-between gap-4">
        <div class="flex items-start gap-3.5">
          <div class="w-10 h-10 rounded-xl bg-blue-600 text-white flex items-center justify-center shrink-0 shadow-xs">
            <UIcon name="i-lucide-sparkles" class="w-5 h-5" />
          </div>
          <div>
            <div class="flex items-center gap-2">
              <span class="font-mono font-bold text-base text-slate-900">solo-auto</span>
              <UBadge color="primary" variant="subtle" size="xs">{{ isZh ? '智能路由推荐' : 'Smart Router' }}</UBadge>
            </div>
            <p class="text-xs text-slate-600 mt-1">
              {{ isZh ? '根据每次请求的任务复杂度自动匹配最优模型，兼顾响应速度与性价比。' : 'Automatically selects the optimal model per request to balance speed and cost.' }}
            </p>
          </div>
        </div>
        <UButton size="sm" icon="i-lucide-code-2" @click="openUse('solo-auto', 'model')">
          {{ isZh ? '使用 / 接入' : 'Use Model' }}
        </UButton>
      </div>
    </div>

    <!-- Equal-Height Model Cards -->
    <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
      <div
        v-for="c in filtered"
        :key="c.id"
        class="flex flex-col justify-between rounded-2xl border border-slate-200/80 bg-white p-5 shadow-xs hover:border-blue-300/80 hover:shadow-sm transition-all"
      >
        <div>
          <!-- Card Title & Kind -->
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-1.5">
                <span class="font-mono font-semibold text-[15px] text-slate-900 truncate">{{ c.slug }}</span>
                <button
                  type="button"
                  class="text-slate-400 hover:text-slate-700 p-0.5 rounded transition-colors cursor-pointer shrink-0"
                  :title="isZh ? '复制模型 ID' : 'Copy model ID'"
                  @click="copySlug(c.slug)"
                >
                  <UIcon :name="copiedSlug === c.slug ? 'i-lucide-check' : 'i-lucide-copy'" class="w-3.5 h-3.5" />
                </button>
              </div>
              <div v-if="c.name && c.name !== c.slug" class="text-xs text-slate-500 mt-0.5 truncate">{{ c.name }}</div>
            </div>
            <UBadge size="xs" color="neutral" variant="subtle" class="shrink-0 uppercase">{{ c.kind }}</UBadge>
          </div>

          <!-- Pricing Box -->
          <div class="mt-4 rounded-xl bg-slate-50/90 border border-slate-100 px-3 py-2.5 text-xs">
            <template v-if="c.kind === 'model'">
              <div class="grid grid-cols-2 gap-x-3 gap-y-1.5">
                <div class="flex items-center justify-between">
                  <span class="text-slate-500">{{ isZh ? '输入' : 'Input' }}</span>
                  <span class="font-mono font-medium text-slate-800">{{ formatNanoUSD(c.input_price_nano_usd) }}/1M</span>
                </div>
                <div class="flex items-center justify-between">
                  <span class="text-slate-500">{{ isZh ? '输出' : 'Output' }}</span>
                  <span class="font-mono font-medium text-slate-800">{{ formatNanoUSD(c.output_price_nano_usd) }}/1M</span>
                </div>
                <template v-if="c.cache_read_price_nano_usd || c.cache_write_price_nano_usd">
                  <div class="flex items-center justify-between pt-1 border-t border-slate-200/70">
                    <span class="text-slate-400">{{ isZh ? '缓存读' : 'Cache R' }}</span>
                    <span class="font-mono text-slate-600">{{ formatNanoUSD(c.cache_read_price_nano_usd) }}/1M</span>
                  </div>
                  <div class="flex items-center justify-between pt-1 border-t border-slate-200/70">
                    <span class="text-slate-400">{{ isZh ? '缓存写' : 'Cache W' }}</span>
                    <span class="font-mono text-slate-600">{{ formatNanoUSD(c.cache_write_price_nano_usd) }}/1M</span>
                  </div>
                </template>
              </div>
            </template>
            <div v-else class="flex items-center justify-between">
              <span class="text-slate-500">{{ isZh ? '按次计费' : 'Unit Price' }}</span>
              <span class="font-mono font-medium text-slate-800">{{ formatNanoUSD(c.unit_price_nano_usd) }} / {{ c.pricing_unit }}</span>
            </div>
          </div>
        </div>

        <UButton size="sm" variant="soft" color="primary" block class="mt-4" icon="i-lucide-code-2" @click="openUse(c.slug, c.kind)">
          {{ isZh ? '使用' : 'Use' }}
        </UButton>
      </div>
    </div>

    <div v-if="!filtered.length" class="rounded-2xl border border-dashed border-slate-200 py-12 text-center text-sm text-slate-400">
      {{ isZh ? '暂无匹配的可用模型或能力' : 'No matching capabilities found.' }}
    </div>

    <UseModelDialog
      v-model:open="useOpen"
      :model-id="activeSlug"
      :kind="activeKind"
      :models="modelOptions"
      :keys="keyOptions"
    />
  </div>
</template>
