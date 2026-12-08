<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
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

// Provider modal
const provModalOpen = ref(false)
const provForm = reactive({ slug: '', name: '', protocol: 'openai', base_url: '', api_key: '' })
const savingProv = ref(false)

// Test probe state
const testingId = ref('')
const testResult = ref<{ provider: any; result: any } | null>(null)
const importingModel = ref('')

// Capability modal
const capModalOpen = ref(false)
const capForm = reactive({
  kind: 'model',
  slug: '',
  name: '',
  input_price_nano_usd: 1_000_000_000,
  output_price_nano_usd: 2_000_000_000,
  unit_price_nano_usd: 0,
  solo_auto_tier: '' as string | number,
})

// Route modal
const routeModalOpen = ref(false)
const routeForm = reactive({ capability_id: '', provider_id: '', upstream_model: '', upstream_path: '', priority: 100 })

// Playground modal
const playModalOpen = ref(false)
const playForm = reactive({ api_key: '', model: 'solo-auto', prompt: '你好，请用一句话介绍 SoloAPI。' })
const playLoading = ref(false)
const playReply = ref('')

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
  provForm.api_key = ''
  provModalOpen.value = true
}

function openBlankProvider() {
  provForm.slug = ''
  provForm.name = ''
  provForm.protocol = 'openai'
  provForm.base_url = ''
  provForm.api_key = ''
  provModalOpen.value = true
}

async function saveProvider() {
  errorMsg.value = ''
  savingProv.value = true
  try {
    await api('/api/v1/providers', { method: 'POST', body: JSON.stringify(provForm) })
    provModalOpen.value = false
    notice.value = isZh.value ? `供应商「${provForm.name}」已加密保存` : `Provider ${provForm.name} saved`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    savingProv.value = false
  }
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

async function quickImportModel(prov: any, modelId: string) {
  importingModel.value = modelId
  errorMsg.value = ''
  try {
    let cap = capabilities.value.find(c => c.kind === 'model' && c.slug === modelId)
    if (!cap) {
      cap = await api('/api/v1/capabilities', {
        method: 'POST',
        body: JSON.stringify({
          kind: 'model',
          slug: modelId,
          name: modelId,
          input_price_nano_usd: 1_000_000_000,
          output_price_nano_usd: 2_000_000_000,
          solo_auto_tier: 1,
        }),
      })
    }
    const path = prov.protocol === 'anthropic'
      ? '/v1/messages'
      : prov.base_url.endsWith('/v1') ? '/chat/completions' : '/v1/chat/completions'
    await api(`/api/v1/capabilities/${cap.id}/routes`, {
      method: 'POST',
      body: JSON.stringify({
        provider_id: prov.id,
        upstream_model: modelId,
        upstream_path: path,
        priority: 100,
      }),
    })
    notice.value = isZh.value ? `已导入模型 ${modelId} 并绑定到 ${prov.name}` : `Imported ${modelId} -> ${prov.name}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    importingModel.value = ''
  }
}

async function deleteProvider(id: string) {
  await api(`/api/v1/providers/${id}`, { method: 'DELETE' })
  await load()
}

async function saveCapability() {
  errorMsg.value = ''
  try {
    const tier = capForm.solo_auto_tier === '' ? null : Number(capForm.solo_auto_tier)
    await api('/api/v1/capabilities', {
      method: 'POST',
      body: JSON.stringify({
        kind: capForm.kind,
        slug: capForm.slug,
        name: capForm.name,
        input_price_nano_usd: Number(capForm.input_price_nano_usd),
        output_price_nano_usd: Number(capForm.output_price_nano_usd),
        unit_price_nano_usd: Number(capForm.unit_price_nano_usd),
        solo_auto_tier: tier,
      }),
    })
    capModalOpen.value = false
    capForm.slug = ''
    capForm.name = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function deleteCapability(id: string) {
  await api(`/api/v1/capabilities/${id}`, { method: 'DELETE' })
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

async function runPlayground() {
  playLoading.value = true
  playReply.value = ''
  try {
    const res = await fetch('/v1/chat/completions', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'Authorization': `Bearer ${playForm.api_key.trim()}`,
      },
      body: JSON.stringify({
        model: playForm.model,
        messages: [{ role: 'user', content: playForm.prompt }],
      }),
    })
    const text = await res.text()
    playReply.value = `HTTP ${res.status}\nRouted Model: ${res.headers.get('X-SoloAPI-Route-Model') || playForm.model}\n\n${text}`
  } catch (e: any) {
    playReply.value = e.message
  } finally {
    playLoading.value = false
  }
}
</script>

<template>
  <div class="space-y-6">
    <!-- Header -->
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold text-slate-900">
          {{ isZh ? '供应商、能力目录与 solo-auto 路由' : 'Providers, Capabilities & solo-auto Routes' }}
        </h1>
        <p class="text-sm text-slate-500 mt-0.5">
          {{ isZh ? '统一管理大模型、Tool、MCP 与外部 Agent 上游；支持连通性探测与一键导入模型' : 'Unified upstream providers, encrypted secrets, capability catalog, and solo-auto routing.' }}
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <UButton variant="outline" color="neutral" icon="i-lucide-play" @click="playModalOpen = true">
          {{ isZh ? '网关在线测试' : 'Gateway Playground' }}
        </UButton>
        <UButton variant="soft" icon="i-lucide-layers" @click="capModalOpen = true">
          {{ isZh ? '新增能力' : 'New Capability' }}
        </UButton>
        <UButton variant="soft" icon="i-lucide-git-branch" @click="routeModalOpen = true">
          {{ isZh ? '绑定路由' : 'Bind Route' }}
        </UButton>
        <UButton icon="i-lucide-plus" @click="openBlankProvider">
          {{ isZh ? '自定义供应商' : 'Add Provider' }}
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
          <span class="text-xs text-slate-400">{{ isZh ? '点击卡片即可预填配置并填入 API Key' : 'Click any preset to configure' }}</span>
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

    <!-- Probe Result Drawer / Card -->
    <UCard v-if="testResult">
      <template #header>
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <UBadge :color="testResult.result.ok ? 'success' : 'error'">
              {{ testResult.result.ok ? '连通成功' : '连通失败' }}
            </UBadge>
            <span class="font-semibold text-sm">{{ testResult.provider.name }}</span>
            <span class="text-xs text-slate-500">HTTP {{ testResult.result.status_code }} · {{ testResult.result.latency_ms }} ms</span>
          </div>
          <UButton size="xs" variant="ghost" icon="i-lucide-x" @click="testResult = null" />
        </div>
      </template>
      <div v-if="testResult.result.error" class="text-sm text-red-600 font-mono">{{ testResult.result.error }}</div>
      <div v-if="testResult.result.models?.length" class="space-y-2">
        <div class="text-xs text-slate-500">
          {{ isZh ? `探测到 ${testResult.result.models.length} 个上游模型（点击一键导入能力并绑定路由）：` : `Discovered ${testResult.result.models.length} upstream models:` }}
        </div>
        <div class="flex flex-wrap gap-2 max-h-48 overflow-y-auto">
          <UButton
            v-for="m in testResult.result.models.slice(0, 40)"
            :key="m"
            size="xs"
            variant="outline"
            :loading="importingModel === m"
            icon="i-lucide-download"
            @click="quickImportModel(testResult.provider, m)"
          >
            {{ m }}
          </UButton>
        </div>
      </div>
    </UCard>

    <!-- Providers List -->
    <UCard>
      <template #header>
        <h2 class="font-semibold text-slate-900">{{ isZh ? '已配置供应商' : 'Configured Providers' }} ({{ providers.length }})</h2>
      </template>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '名称 / Slug' : 'Name / Slug' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '协议' : 'Protocol' }}</th>
              <th class="px-4 py-2.5">Base URL</th>
              <th class="px-4 py-2.5">{{ isZh ? '密钥 / 状态' : 'Secret / Health' }}</th>
              <th class="px-4 py-2.5 text-right">{{ isZh ? '操作' : 'Actions' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="p in providers" :key="p.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3">
                <div class="font-medium text-slate-900">{{ p.name }}</div>
                <div class="text-xs font-mono text-slate-400">{{ p.slug }}</div>
              </td>
              <td class="px-4 py-3"><UBadge size="xs" variant="subtle">{{ p.protocol }}</UBadge></td>
              <td class="px-4 py-3 font-mono text-xs text-slate-600">{{ p.base_url }}</td>
              <td class="px-4 py-3 space-x-1.5">
                <UBadge :color="p.has_secret ? 'info' : 'neutral'" size="xs">{{ p.has_secret ? 'AES-GCM' : 'No Key' }}</UBadge>
                <UBadge :color="p.health_status === 'healthy' ? 'success' : 'warning'" size="xs">{{ p.health_status }}</UBadge>
              </td>
              <td class="px-4 py-3 text-right space-x-2">
                <UButton size="xs" variant="soft" :loading="testingId === p.id" icon="i-lucide-activity" @click="testProvider(p)">
                  {{ isZh ? '测试 & 拉取模型' : 'Test & Probe' }}
                </UButton>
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

    <!-- Capabilities & Routes -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <UCard>
        <template #header>
          <h2 class="font-semibold text-slate-900">{{ isZh ? '能力目录' : 'Capabilities' }} ({{ capabilities.length }})</h2>
        </template>
        <div class="divide-y divide-slate-100">
          <div v-for="c in capabilities" :key="c.id" class="py-3 flex items-center justify-between text-sm">
            <div>
              <div class="flex items-center gap-2">
                <UBadge size="xs" color="neutral">{{ c.kind }}</UBadge>
                <span class="font-medium font-mono">{{ c.slug }}</span>
                <UBadge v-if="c.solo_auto_tier !== null && c.solo_auto_tier !== undefined" color="primary" size="xs">
                  solo-auto T{{ c.solo_auto_tier }}
                </UBadge>
              </div>
              <div class="text-xs text-slate-500 mt-1">
                In {{ formatNanoUSD(c.input_price_nano_usd) }}/1M · Out {{ formatNanoUSD(c.output_price_nano_usd) }}/1M · Unit {{ formatNanoUSD(c.unit_price_nano_usd) }}
              </div>
            </div>
            <UButton size="xs" color="error" variant="ghost" icon="i-lucide-trash-2" @click="deleteCapability(c.id)" />
          </div>
          <p v-if="!capabilities.length" class="text-sm text-slate-400 py-6 text-center">
            {{ isZh ? '暂无能力条目' : 'No capabilities yet.' }}
          </p>
        </div>
      </UCard>

      <UCard>
        <template #header>
          <h2 class="font-semibold text-slate-900">{{ isZh ? '已绑定路由' : 'Active Routes' }} ({{ routes.length }})</h2>
        </template>
        <div class="divide-y divide-slate-100">
          <div v-for="r in routes" :key="r.id" class="py-3 flex items-center justify-between text-sm">
            <div>
              <div class="font-mono text-xs font-medium text-slate-900">
                {{ r.capability_kind }}:{{ r.capability_slug }} → {{ r.provider_name }}
              </div>
              <div class="text-xs text-slate-500 mt-0.5">
                upstream_model: {{ r.upstream_model || '-' }} · path: {{ r.upstream_path || '-' }}
              </div>
            </div>
            <UBadge size="xs" variant="subtle">P{{ r.priority }}</UBadge>
          </div>
          <p v-if="!routes.length" class="text-sm text-slate-400 py-6 text-center">
            {{ isZh ? '暂无路由绑定' : 'No routes bound yet.' }}
          </p>
        </div>
      </UCard>
    </div>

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
          <UFormField :label="isZh ? '上游 API Key（AES-256-GCM 加密保存）' : 'Upstream API Key'">
            <UInput v-model="provForm.api_key" type="password" placeholder="sk-..." class="w-full" />
          </UFormField>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="provModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit" :loading="savingProv">{{ isZh ? '保存供应商' : 'Save Provider' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <!-- Modal: Add Capability -->
    <UModal v-model:open="capModalOpen" :title="isZh ? '新增能力' : 'Create Capability'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="saveCapability">
          <UFormField :label="isZh ? '能力类型' : 'Kind'">
            <select v-model="capForm.kind" class="console-select w-full">
              <option value="model">model</option>
              <option value="tool">tool</option>
              <option value="mcp">mcp</option>
              <option value="agent">agent</option>
            </select>
          </UFormField>
          <UFormField :label="isZh ? '能力 Slug' : 'Slug'">
            <UInput v-model="capForm.slug" placeholder="gpt-4o-mini / web.search" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '显示名称' : 'Name'">
            <UInput v-model="capForm.name" required class="w-full" />
          </UFormField>
          <div class="grid grid-cols-2 gap-3">
            <UFormField label="Input nano-USD / 1M">
              <UInput v-model.number="capForm.input_price_nano_usd" type="number" class="w-full" />
            </UFormField>
            <UFormField label="Output nano-USD / 1M">
              <UInput v-model.number="capForm.output_price_nano_usd" type="number" class="w-full" />
            </UFormField>
          </div>
          <UFormField :label="isZh ? '单次计费 nano-USD（Tool/MCP/Agent）' : 'Unit Price nano-USD'">
            <UInput v-model.number="capForm.unit_price_nano_usd" type="number" class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? 'solo-auto 智能路由档位' : 'solo-auto Tier'">
            <select v-model="capForm.solo_auto_tier" class="console-select w-full">
              <option value="">{{ isZh ? '不参与 solo-auto' : 'None' }}</option>
              <option :value="0">T0 (Fast / Cheap)</option>
              <option :value="1">T1 (Balanced)</option>
              <option :value="2">T2 (Capable)</option>
              <option :value="3">T3 (Strong / Complex)</option>
            </select>
          </UFormField>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="capModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '创建能力' : 'Create' }}</UButton>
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
          <UFormField :label="isZh ? '上游路径' : 'Upstream Path'">
            <UInput v-model="routeForm.upstream_path" placeholder="/v1/chat/completions" class="w-full" />
          </UFormField>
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

    <!-- Modal: Gateway Playground -->
    <UModal v-model:open="playModalOpen" :title="isZh ? '网关在线测试 (Playground)' : 'Gateway Playground'">
      <template #body>
        <form class="space-y-3.5" @submit.prevent="runPlayground">
          <UFormField :label="isZh ? 'Gateway API Key（在 SoloMux 门户创建）' : 'Gateway API Key'">
            <UInput v-model="playForm.api_key" placeholder="sk-solo-..." required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '模型 / solo-auto' : 'Model'">
            <UInput v-model="playForm.model" placeholder="solo-auto" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '测试消息' : 'Prompt'">
            <UTextarea v-model="playForm.prompt" :rows="3" class="w-full" />
          </UFormField>
          <UButton type="submit" block :loading="playLoading">{{ isZh ? '发送测试请求' : 'Send Request' }}</UButton>
          <pre v-if="playReply" class="bg-slate-900 text-slate-100 text-xs p-3 rounded-lg overflow-x-auto max-h-60 whitespace-pre-wrap">{{ playReply }}</pre>
        </form>
      </template>
    </UModal>
  </div>
</template>
