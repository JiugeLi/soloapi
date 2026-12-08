<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const capabilities = ref<any[]>([])
const prompt = ref('请设计一个支持高并发的 PostgreSQL 分布式账本架构，给出 Go 核心事务代码。')
const hasTools = ref(true)
const simResult = ref<any>(null)
const simLoading = ref(false)
const errorMsg = ref('')

const tierMeta = [
  { tier: 0, title: 'T0 · Fast', desc: '简单问答、打招呼、轻量翻译与快速分类' },
  { tier: 1, title: 'T1 · Balanced', desc: '日常写作、中等长度上下文与常规对话' },
  { tier: 2, title: 'T2 · Capable', desc: '长文本理解、工具调用与多轮复杂任务' },
  { tier: 3, title: 'T3 · Strong', desc: '架构设计、代码生成、复杂排错与深度推理' },
]

async function load() {
  const res = await api<{ capabilities: any[] }>('/api/v1/capabilities?kind=model')
  capabilities.value = res.capabilities || []
}

onMounted(load)

function modelsInTier(tier: number) {
  return capabilities.value.filter(c => c.solo_auto_tier === tier)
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
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '智能路由 (solo-auto)' : 'Smart Router (solo-auto)' }}</h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '当客户端传入 model: "solo-auto" 时，网关使用纯 CPU 毫秒级规则分类器匹配 T0–T3 档位模型并支持故障转移' : 'CPU-only T0–T3 complexity classifier for model: "solo-auto" with automatic failover.' }}
        </p>
      </div>
      <UButton to="/admin/models" variant="soft" icon="i-lucide-sparkles">
        {{ isZh ? '去模型广场调整档位' : 'Configure Tiers in Marketplace' }}
      </UButton>
    </div>

    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <!-- Tier Matrix -->
    <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-4">
      <UCard v-for="t in tierMeta" :key="t.tier">
        <template #header>
          <div class="flex items-center justify-between">
            <span class="font-semibold text-sm text-slate-900">{{ t.title }}</span>
            <UBadge size="xs" color="primary">{{ modelsInTier(t.tier).length }}</UBadge>
          </div>
        </template>
        <p class="text-xs text-slate-500 mb-3">{{ t.desc }}</p>
        <div class="space-y-2">
          <div v-for="m in modelsInTier(t.tier)" :key="m.id" class="border border-slate-200 rounded-lg p-2.5 text-xs bg-slate-50/50">
            <div class="flex items-center justify-between">
              <span class="font-mono font-semibold text-slate-900">{{ m.slug }}</span>
              <UBadge :color="m.is_enabled ? 'success' : 'neutral'" size="xs">{{ m.is_enabled ? 'ON' : 'OFF' }}</UBadge>
            </div>
            <div class="text-slate-500 mt-1">
              In {{ formatNanoUSD(m.input_price_nano_usd) }} / Out {{ formatNanoUSD(m.output_price_nano_usd) }}
            </div>
          </div>
          <div v-if="!modelsInTier(t.tier).length" class="text-xs text-slate-400 py-4 text-center border border-dashed rounded-lg">
            {{ isZh ? '暂未分配模型（将自动就近向上/向下回退）' : 'No model assigned (auto-fallback active)' }}
          </div>
        </div>
      </UCard>
    </div>

    <!-- Interactive Simulator -->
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
            <span v-else class="text-red-600">{{ isZh ? '当前无可用分层模型（请先为模型配置 solo-auto 档位与供应商路由）' : 'No available tiered model' }}</span>
          </div>
        </div>
      </div>
    </UCard>
  </div>
</template>
