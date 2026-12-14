<script setup lang="ts">
export interface UseModelOption {
  slug: string
  name?: string
  kind?: string
}

export interface UseKeyOption {
  id: string
  name: string
  key_prefix?: string
  raw_key?: string
}

type TextProtocol = 'responses' | 'openai_compatible' | 'anthropic'
type CodeLang = 'python' | 'nodejs' | 'curl'

const props = withDefaults(defineProps<{
  open: boolean
  modelId?: string
  kind?: string
  models?: UseModelOption[]
  keys?: UseKeyOption[]
  selectedKeyId?: string
  initialRawKey?: string
}>(), {
  modelId: '',
  kind: 'model',
  models: () => [],
  keys: () => [],
  selectedKeyId: '',
  initialRawKey: '',
})

const emit = defineEmits<{ 'update:open': [value: boolean] }>()
const { isZh } = useI18nText()

const protocol = ref<TextProtocol>('responses')
const codeLang = ref<CodeLang>('python')
const currentModelSlug = ref('')
const activeKeyId = ref('')
const manualRawKey = ref('')
const copiedField = ref<string | null>(null)
const copyError = ref('')

const activeModelObj = computed(() => {
  if (props.models.length > 0) {
    return props.models.find(m => m.slug === currentModelSlug.value) || props.models[0]
  }
  return null
})

const activeSlug = computed(() => activeModelObj.value?.slug || currentModelSlug.value || props.modelId || 'solo-auto')
const activeKind = computed(() => activeModelObj.value?.kind || props.kind || 'model')
const isModel = computed(() => activeKind.value === 'model')

const selectedKeyObj = computed(() => props.keys.find(k => k.id === activeKeyId.value))
const effectiveRawKey = computed(() => {
  if (manualRawKey.value.trim()) return manualRawKey.value.trim()
  if (selectedKeyObj.value?.raw_key) return selectedKeyObj.value.raw_key
  return ''
})
const displayKeyValue = computed(() => effectiveRawKey.value || selectedKeyObj.value?.key_prefix || 'sk-solo-YOUR_API_KEY')

const gatewayRoot = computed(() => {
  if (import.meta.client) {
    return window.location.origin.replace(/\/+$/, '')
  }
  return 'http://127.0.0.1:8080'
})

const gatewayV1 = computed(() => `${gatewayRoot.value}/v1`)
const displayBaseUrl = computed(() => (isModel.value && protocol.value === 'anthropic') ? gatewayRoot.value : gatewayV1.value)

watch(() => [props.open, props.modelId, props.selectedKeyId, props.initialRawKey, props.models.length, props.keys.length], () => {
  if (!props.open) return
  copyError.value = ''
  copiedField.value = null
  protocol.value = 'responses'

  if (props.models.length > 0) {
    if (props.modelId && props.models.some(m => m.slug === props.modelId)) {
      currentModelSlug.value = props.modelId
    } else if (!props.models.some(m => m.slug === currentModelSlug.value)) {
      currentModelSlug.value = props.models[0]!.slug
    }
  } else {
    currentModelSlug.value = props.modelId || 'solo-auto'
  }

  if (props.selectedKeyId && props.keys.some(k => k.id === props.selectedKeyId)) {
    activeKeyId.value = props.selectedKeyId
  } else if (props.keys.length > 0 && !props.keys.some(k => k.id === activeKeyId.value)) {
    activeKeyId.value = props.keys[0]!.id
  } else if (!props.keys.length) {
    activeKeyId.value = ''
  }

  if (props.initialRawKey) {
    manualRawKey.value = props.initialRawKey
  } else if (selectedKeyObj.value?.raw_key) {
    manualRawKey.value = selectedKeyObj.value.raw_key
  } else {
    manualRawKey.value = ''
  }
}, { immediate: true })

watch(activeKeyId, () => {
  if (selectedKeyObj.value?.raw_key) {
    manualRawKey.value = selectedKeyObj.value.raw_key
  } else if (!props.initialRawKey || selectedKeyObj.value?.id !== props.selectedKeyId) {
    manualRawKey.value = ''
  }
  copyError.value = ''
})

const codeBlock = computed(() => {
  const key = effectiveRawKey.value || 'sk-solo-YOUR_API_KEY'
  const root = gatewayRoot.value
  const v1 = gatewayV1.value
  const model = activeSlug.value

  if (!isModel.value) {
    return `curl "${v1}/capabilities/${model}/invoke" \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"query":"Hello from SoloAPI"}'`
  }

  if (protocol.value === 'responses') {
    if (codeLang.value === 'python') {
      return `from openai import OpenAI

client = OpenAI(api_key="${key}", base_url="${v1}")
response = client.responses.create(
    model="${model}",
    input="Hello!",
)
print(response.output_text)`
    }
    if (codeLang.value === 'nodejs') {
      return `import OpenAI from "openai";

const client = new OpenAI({ apiKey: "${key}", baseURL: "${v1}" });
const response = await client.responses.create({
  model: "${model}",
  input: "Hello!",
});
console.log(response.output_text);`
    }
    return `curl "${v1}/responses" \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"${model}","input":"Hello!"}'`
  }

  if (protocol.value === 'openai_compatible') {
    if (codeLang.value === 'python') {
      return `from openai import OpenAI

client = OpenAI(api_key="${key}", base_url="${v1}")
response = client.chat.completions.create(
    model="${model}",
    messages=[{"role": "user", "content": "Hello!"}],
)
print(response.choices[0].message.content)`
    }
    if (codeLang.value === 'nodejs') {
      return `import OpenAI from "openai";

const client = new OpenAI({ apiKey: "${key}", baseURL: "${v1}" });
const response = await client.chat.completions.create({
  model: "${model}",
  messages: [{ role: "user", content: "Hello!" }],
});
console.log(response.choices[0].message.content);`
    }
    return `curl "${v1}/chat/completions" \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"${model}","messages":[{"role":"user","content":"Hello!"}]}'`
  }

  // anthropic
  if (codeLang.value === 'python') {
    return `import anthropic

client = anthropic.Anthropic(api_key="${key}", base_url="${root}")
message = client.messages.create(
    model="${model}",
    max_tokens=1024,
    messages=[{"role": "user", "content": "Hello!"}],
)
print(message.content[0].text)`
  }
  if (codeLang.value === 'nodejs') {
    return `import Anthropic from "@anthropic-ai/sdk";

const client = new Anthropic({ apiKey: "${key}", baseURL: "${root}" });
const message = await client.messages.create({
  model: "${model}",
  max_tokens: 1024,
  messages: [{ role: "user", content: "Hello!" }],
});
console.log(message.content[0].text);`
  }
  return `curl "${root}/v1/messages" \\
  -H "x-api-key: ${key}" \\
  -H "anthropic-version: 2023-06-01" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"${model}","max_tokens":1024,"messages":[{"role":"user","content":"Hello!"}]}'`
})

async function copyField(text: string, field: string) {
  copyError.value = ''
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    copiedField.value = field
    setTimeout(() => {
      if (copiedField.value === field) copiedField.value = null
    }, 1500)
  } catch {
    copyError.value = isZh.value ? '浏览器限制剪贴板访问，请手动选中复制' : 'Clipboard access blocked; copy manually'
  }
}
</script>

<template>
  <UModal
    :open="open"
    :title="`${isZh ? '接入与使用' : 'Use Model'} - ${activeSlug}`"
    :description="isModel ? (isZh ? '同一模型自动支持 Responses API、OpenAI Compatible 与 Anthropic 三种协议接入' : 'Unified gateway across Responses API, OpenAI Compatible, and Anthropic protocols.') : (isZh ? '调用统一能力网关接入示例' : 'Unified capability invocation endpoint.')"
    :ui="{ content: 'max-w-2xl' }"
    @update:open="emit('update:open', $event)"
  >
    <template #body>
      <div class="space-y-4">
        <!-- 3-Protocol Switcher (Matches legacy UseModelDialog) -->
        <div v-if="isModel" class="grid grid-cols-3 gap-1 rounded-lg bg-slate-100 p-1">
          <button
            v-for="item in ([
              { id: 'responses', label: 'Responses API' },
              { id: 'openai_compatible', label: 'OpenAI Compatible' },
              { id: 'anthropic', label: 'Anthropic' },
            ] as const)"
            :key="item.id"
            type="button"
            class="rounded-md px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer"
            :class="protocol === item.id ? 'bg-white text-slate-900 shadow-sm' : 'text-slate-500 hover:text-slate-900'"
            @click="protocol = item.id"
          >
            {{ item.label }}
          </button>
        </div>

        <!-- Config Fields: API Key, Base URL, Model ID -->
        <div class="space-y-3">
          <!-- API Key row -->
          <div class="flex flex-col sm:flex-row sm:items-center gap-1.5 sm:gap-3">
            <span class="text-xs font-medium text-slate-500 sm:w-24 shrink-0">API Key</span>
            <div class="flex-1 flex items-center gap-2 min-w-0">
              <select v-if="keys.length" v-model="activeKeyId" class="console-select flex-1 min-w-0 text-xs">
                <option v-for="k in keys" :key="k.id" :value="k.id">
                  {{ k.name }} ({{ k.raw_key ? (isZh ? '含完整明文' : 'full key') : (k.key_prefix || 'sk-solo-...') }})
                </option>
              </select>
              <div v-else class="flex-1 text-xs text-amber-600 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2">
                {{ isZh ? '暂无密钥，可先在「API 密钥」页面创建' : 'No API keys yet' }}
              </div>
              <UButton
                size="sm"
                variant="outline"
                color="neutral"
                :icon="copiedField === 'apikey' ? 'i-lucide-check' : 'i-lucide-copy'"
                @click="copyField(displayKeyValue, 'apikey')"
              />
            </div>
          </div>

          <!-- Optional Full Key Paste Input when raw_key isn't cached in session -->
          <div v-if="!selectedKeyObj?.raw_key && !initialRawKey" class="flex flex-col sm:flex-row sm:items-center gap-1.5 sm:gap-3">
            <span class="text-xs font-medium text-slate-400 sm:w-24 shrink-0">{{ isZh ? '填入明文 Key' : 'Paste Key' }}</span>
            <UInput
              v-model="manualRawKey"
              size="sm"
              type="password"
              :placeholder="isZh ? '可选：粘贴完整 sk-solo-... 以在下方代码中直接生成可用密钥' : 'Optional: paste full sk-solo-... for code preview'"
              class="flex-1 font-mono text-xs"
            />
          </div>

          <!-- Base URL row -->
          <div class="flex flex-col sm:flex-row sm:items-center gap-1.5 sm:gap-3">
            <span class="text-xs font-medium text-slate-500 sm:w-24 shrink-0">Base URL</span>
            <div class="flex-1 flex items-center gap-2 min-w-0">
              <code class="flex-1 truncate rounded-lg bg-slate-100 px-3 py-2 text-xs font-mono text-slate-800">{{ displayBaseUrl }}</code>
              <UButton
                size="sm"
                variant="outline"
                color="neutral"
                :icon="copiedField === 'baseurl' ? 'i-lucide-check' : 'i-lucide-copy'"
                @click="copyField(displayBaseUrl, 'baseurl')"
              />
            </div>
          </div>

          <!-- Model ID row -->
          <div class="flex flex-col sm:flex-row sm:items-center gap-1.5 sm:gap-3">
            <span class="text-xs font-medium text-slate-500 sm:w-24 shrink-0">{{ isZh ? '模型 ID' : 'Model ID' }}</span>
            <div class="flex-1 flex items-center gap-2 min-w-0">
              <select v-if="models.length > 0" v-model="currentModelSlug" class="console-select flex-1 min-w-0 font-mono text-xs">
                <option v-for="m in models" :key="m.slug" :value="m.slug">
                  {{ m.slug }}{{ m.name && m.name !== m.slug ? ` (${m.name})` : '' }}
                </option>
              </select>
              <code v-else class="flex-1 truncate rounded-lg bg-slate-100 px-3 py-2 text-xs font-mono text-slate-800">{{ activeSlug }}</code>
              <UButton
                size="sm"
                variant="outline"
                color="neutral"
                :icon="copiedField === 'model' ? 'i-lucide-check' : 'i-lucide-copy'"
                @click="copyField(activeSlug, 'model')"
              />
            </div>
          </div>
        </div>

        <!-- Code Example -->
        <div class="space-y-2 pt-1">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="text-xs font-semibold text-slate-700">{{ isZh ? '接入代码示例' : 'Code Example' }}</span>
            <div v-if="isModel" class="flex gap-1 rounded-md bg-slate-100 p-0.5">
              <button
                v-for="lang in ([
                  { id: 'python', label: 'Python' },
                  { id: 'nodejs', label: 'Node.js' },
                  { id: 'curl', label: 'cURL' },
                ] as const)"
                :key="lang.id"
                type="button"
                class="rounded px-2 py-1 text-xs font-medium cursor-pointer"
                :class="codeLang === lang.id ? 'bg-white text-slate-900 shadow-sm' : 'text-slate-500'"
                @click="codeLang = lang.id"
              >
                {{ lang.label }}
              </button>
            </div>
          </div>

          <div class="relative rounded-xl bg-slate-900 overflow-hidden">
            <pre class="p-3.5 pr-20 text-xs leading-relaxed text-slate-100 overflow-x-auto whitespace-pre-wrap"><code>{{ codeBlock }}</code></pre>
            <UButton
              size="xs"
              variant="soft"
              color="neutral"
              class="absolute right-2.5 top-2.5"
              :icon="copiedField === 'code' ? 'i-lucide-check' : 'i-lucide-copy'"
              @click="copyField(codeBlock, 'code')"
            >
              {{ copiedField === 'code' ? (isZh ? '已复制' : 'Copied') : (isZh ? '复制' : 'Copy') }}
            </UButton>
          </div>

          <UAlert v-if="copyError" color="warning" :title="copyError" />
        </div>
      </div>
    </template>
  </UModal>
</template>
