<script setup lang="ts">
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
const provForm = reactive({ slug: '', name: '', protocol: 'openai', base_url: '', api_key: '' })
const savingProv = ref(false)

// Edit Provider Modal
const editModalOpen = ref(false)
const editProv = ref<any>(null)
const editForm = reactive({ name: '', base_url: '', api_key: '', is_enabled: true })

// Probe Result
const testingId = ref('')
const testResult = ref<{ provider: any; result: any } | null>(null)
const importingModel = ref('')

// Bind Route Modal
const routeModalOpen = ref(false)
const routeForm = reactive({ capability_id: '', provider_id: '', upstream_model: '', upstream_path: '', priority: 100 })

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

function openEditProvider(p: any) {
  editProv.value = p
  editForm.name = p.name
  editForm.base_url = p.base_url
  editForm.api_key = ''
  editForm.is_enabled = p.is_enabled
  editModalOpen.value = true
}

async function updateProvider() {
  if (!editProv.value) return
  errorMsg.value = ''
  try {
    await api(`/api/v1/providers/${editProv.value.id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        name: editForm.name,
        base_url: editForm.base_url,
        is_enabled: editForm.is_enabled,
        ...(editForm.api_key ? { api_key: editForm.api_key } : {}),
      }),
    })
    editModalOpen.value = false
    notice.value = isZh.value ? `供应商「${editForm.name}」已更新` : 'Provider updated'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function toggleProviderEnabled(p: any) {
  await api(`/api/v1/providers/${p.id}`, {
    method: 'PATCH',
    body: JSON.stringify({ is_enabled: !p.is_enabled }),
  })
  await load()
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
    notice.value = isZh.value ? `已导入「${modelId}」到模型广场并绑定路由` : `Imported ${modelId}`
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
          <div class="flex items-center gap-2">
            <UBadge :color="testResult.result.ok ? 'success' : 'error'">
              {{ testResult.result.ok ? (isZh ? '连通成功' : 'Healthy') : (isZh ? '连通失败' : 'Failed') }}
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
          {{ isZh ? `探测到 ${testResult.result.models.length} 个上游模型（点击即可导入到「模型广场」并绑定路由）：` : `Discovered ${testResult.result.models.length} models:` }}
        </div>
        <div class="flex flex-wrap gap-2 max-h-48 overflow-y-auto">
          <UButton
            v-for="m in testResult.result.models.slice(0, 50)"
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
              <td class="px-4 py-3"><UBadge size="xs" variant="subtle">{{ p.protocol }}</UBadge></td>
              <td class="px-4 py-3 font-mono text-xs text-slate-600">{{ p.base_url }}</td>
              <td class="px-4 py-3 space-x-1.5">
                <UBadge :color="p.is_enabled ? 'success' : 'neutral'" size="xs">{{ p.is_enabled ? (isZh ? '启用' : 'Enabled') : (isZh ? '停用' : 'Disabled') }}</UBadge>
                <UBadge :color="p.health_status === 'healthy' ? 'info' : 'warning'" size="xs">{{ p.health_status }}</UBadge>
                <UBadge v-if="p.has_secret" color="neutral" variant="outline" size="xs">AES-GCM</UBadge>
              </td>
              <td class="px-4 py-3 text-right space-x-1.5">
                <UButton size="xs" variant="soft" :loading="testingId === p.id" icon="i-lucide-activity" @click="testProvider(p)">
                  {{ isZh ? '测活 & 拉取模型' : 'Test & Probe' }}
                </UButton>
                <UButton size="xs" variant="ghost" color="neutral" icon="i-lucide-pencil" @click="openEditProvider(p)" />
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
              <th class="px-4 py-2.5">{{ isZh ? '能力 / 模型' : 'Capability' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '目标供应商' : 'Provider' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '上游模型名' : 'Upstream Model' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '上游路径' : 'Path' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '优先级' : 'Priority' }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="r in routes" :key="r.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-mono text-xs font-medium">{{ r.capability_kind }}:{{ r.capability_slug }}</td>
              <td class="px-4 py-3">{{ r.provider_name }}</td>
              <td class="px-4 py-3 font-mono text-xs">{{ r.upstream_model || '-' }}</td>
              <td class="px-4 py-3 font-mono text-xs text-slate-500">{{ r.upstream_path || '-' }}</td>
              <td class="px-4 py-3"><UBadge size="xs" variant="subtle">P{{ r.priority }}</UBadge></td>
            </tr>
            <tr v-if="!routes.length">
              <td colspan="5" class="px-4 py-8 text-center text-slate-400">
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
          <UFormField :label="isZh ? '上游 API Key（AES-256-GCM 加密保存）' : 'Upstream API Key'">
            <UInput v-model="provForm.api_key" type="password" placeholder="sk-..." class="w-full" />
          </UFormField>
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
          <UFormField :label="isZh ? '显示名称' : 'Name'">
            <UInput v-model="editForm.name" required class="w-full" />
          </UFormField>
          <UFormField label="Base URL">
            <UInput v-model="editForm.base_url" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '轮换 API Key（留空则保持原密钥不变）' : 'Rotate API Key (optional)'">
            <UInput v-model="editForm.api_key" type="password" placeholder="sk-..." class="w-full" />
          </UFormField>
          <label class="flex items-center gap-2 text-sm cursor-pointer">
            <input v-model="editForm.is_enabled" type="checkbox">
            <span>{{ isZh ? '启用该供应商' : 'Provider Enabled' }}</span>
          </label>
          <div class="flex justify-end gap-2 pt-2">
            <UButton variant="ghost" color="neutral" @click="editModalOpen = false">{{ isZh ? '取消' : 'Cancel' }}</UButton>
            <UButton type="submit">{{ isZh ? '保存修改' : 'Update' }}</UButton>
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
  </div>
</template>
