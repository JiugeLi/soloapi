<script setup lang="ts">
const props = defineProps<{ kind: 'tool' | 'mcp' | 'agent'; slug: string }>()
defineEmits<{ close: [] }>()
const { isZh } = useI18nText()
const slug = encodeURIComponent(props.slug)
const path = { tool: `/v1/tools/${slug}/invoke`, mcp: `/v1/mcp/${slug}`, agent: `/v1/agents/${slug}/invoke` }[props.kind]
const payload = ref(JSON.stringify({
  tool: { query: 'hello' },
  mcp: { jsonrpc: '2.0', id: 1, method: 'tools/list' },
  agent: { task: 'hello' },
}[props.kind], null, 2))
const key = ref('')
const session = ref('')
const result = ref('')
const busy = ref(false)
const controller = new AbortController()
onBeforeUnmount(() => controller.abort())
async function invoke() {
  result.value = ''
  busy.value = true
  try {
    JSON.parse(payload.value)
    const headers = new Headers({ Authorization: 'Bearer ' + key.value.trim(), 'Content-Type': 'application/json' })
    if (props.kind === 'mcp' && session.value) headers.set('Mcp-Session-Id', session.value)
    const response = await fetch(path, { method: 'POST', headers, body: payload.value, signal: controller.signal })
    if (props.kind === 'mcp') session.value = response.headers.get('Mcp-Session-Id') || session.value
    result.value = `HTTP ${response.status}\n`
    const reader = response.body?.pipeThrough(new TextDecoderStream()).getReader()
    if (reader) {
      while (true) {
        const { value, done } = await reader.read()
        if (done) break
        result.value = (result.value + value).slice(-64000)
      }
    }
  } catch (e: any) {
    result.value = e instanceof SyntaxError ? (isZh.value ? 'JSON 格式错误' : 'Invalid JSON') : e.message
  } finally { busy.value = false }
}
</script>

<template>
  <UModal :open="true" :title="slug" @update:open="$emit('close')">
    <template #body>
      <form class="space-y-4" @submit.prevent="invoke">
        <code class="block text-sm break-all"><span class="text-orange-700">POST</span> {{ path }}</code>
        <UInput v-model="key" type="password" autocomplete="off" placeholder="API Key" required class="w-full" />
        <UInput v-if="kind === 'mcp'" v-model="session" placeholder="Mcp-Session-Id" class="w-full" />
        <UTextarea v-model="payload" :rows="6" required class="w-full font-mono" aria-label="JSON" />
        <UButton type="submit" icon="i-lucide-play" :loading="busy">{{ isZh ? '发送请求' : 'Send request' }}</UButton>
        <pre v-if="result" class="rounded-xl p-4 bg-stone-950 text-stone-100 text-xs max-h-56 overflow-auto whitespace-pre-wrap break-all">{{ result }}</pre>
      </form>
    </template>
  </UModal>
</template>
