<script setup lang="ts">
interface Service {
  id: string
  category: string
  name: string
  preset?: boolean
  method?: string
  path?: string
}
const props = defineProps<{
  provider: any
  routes: any[]
  capabilities: any[]
  result?: any
  loading: boolean
  reload: () => Promise<void>
}>()
defineEmits<{ refresh: [], edit: [], import: [name: string] }>()
const { api } = useSoloApi()
const { isZh } = useI18nText()
const selected = ref('')
const search = ref('')
const busy = ref('')
const error = ref('')
const labels = computed<Record<string, string>>(() => ({
  model: isZh.value ? '模型' : 'Models',
  image: isZh.value ? '图像' : 'Image',
  video: isZh.value ? '视频' : 'Video',
  speech: isZh.value ? '语音' : 'Speech',
  mcp: 'MCP', api: 'API', tool: isZh.value ? '工具' : 'Tools', agent: 'Agent',
}))
const rows = computed(() => {
  const catalog: Service[] = props.result?.ok ? props.result.services || [] : props.provider.config?.services || []
  const items = new Map(catalog.map(item => [item.id, item]))
  const caps = new Map(props.capabilities.map(c => [c.id, c]))
  const linked = props.routes.map(route => {
    const cap = caps.get(route.capability_id)
    const name = route.upstream_model || route.capability_slug
    const service: Service = cap?.metadata?.provider_service || { name, category: route.capability_kind, id: route.capability_kind + ':' + name }
    items.delete(service.id)
    return { service, route, cap }
  })
  return [...linked, ...Array.from(items.values(), service => ({ service, route: null, cap: null }))]
})
const tabs = computed(() => Object.keys(labels.value).filter(k => rows.value.some(r => r.service.category === k)))
watch(tabs, values => { if (!values.includes(selected.value)) selected.value = '' })
const visible = computed(() => rows.value.filter(({ service, route }) =>
  (!tabs.value.includes(selected.value) || service.category === selected.value)
  && [service.name, route?.capability_slug].join(' ').toLowerCase().includes(search.value.toLowerCase().trim())))
function prices(item: Service) {
  const d = props.result?.model_details?.find((m: any) => m.id === item.name)
  return [Number(d?.input_usd_per_1m || 0) * 1.5 || 1, Number(d?.output_usd_per_1m || 0) * 1.5 || 2].map(p => Number(p.toFixed(4))) as [number, number]
}
async function toggle(item: Service, route: any) {
  if (busy.value) return
  busy.value = route?.id || item.id
  error.value = ''
  try {
    if (route) {
      await api('/api/v1/routes/' + route.id, { method: 'PATCH', body: JSON.stringify({ is_enabled: !route.is_enabled }) })
    } else {
      const model = item.category === 'model'
      const [input, output] = prices(item)
      const clean = item.name.replace(/[^a-zA-Z0-9_.-]+/g, '-').replace(/^-+|-+$/g, '') || item.category
      let slug = model ? clean : props.provider.slug + '-' + clean.toLowerCase()
      const base = slug
      let n = 2
      while (props.capabilities.some(c => c.slug === slug)) slug = base + '-' + n++
      await api('/api/v1/capabilities', { method: 'POST', body: JSON.stringify({
        kind: model ? 'model' : 'tool', name: item.name, slug,
        input_price_nano_usd: model ? Math.round(input * 1e9) : 0,
        output_price_nano_usd: model ? Math.round(output * 1e9) : 0,
        upstream: { provider_id: props.provider.id, service_id: item.id },
      }) })
    }
    await props.reload()
  } catch (e: any) { error.value = e.message }
  finally { busy.value = '' }
}
</script>

<template>
  <div class="space-y-4">
    <div class="flex items-center gap-3 rounded-xl bg-stone-100 p-3">
      <UIcon name="i-lucide-key-round" class="size-4 shrink-0" />
      <div class="min-w-0 grow">
        <div class="truncate text-sm font-medium">{{ provider.base_url }}</div>
        <div class="text-xs text-stone-500">{{ provider.credentials?.length || 0 }} {{ isZh ? '个密钥' : 'keys' }}</div>
      </div>
      <UButton variant="ghost" color="neutral" :disabled="loading || !!busy" @click="$emit('edit')">{{ isZh ? '设置' : 'Settings' }}</UButton>
    </div>
    <div class="flex items-center gap-2">
      <strong class="text-sm">{{ isZh ? '服务' : 'Services' }} · {{ rows.length }}</strong>
      <UInput v-if="rows.length > 6" v-model="search" class="min-w-0 flex-1" size="sm" icon="i-lucide-search" :placeholder="isZh ? '搜索' : 'Search'" />
      <UButton class="ml-auto" size="sm" variant="ghost" icon="i-lucide-refresh-cw" :loading="loading" :disabled="!!busy" @click="$emit('refresh')">{{ isZh ? '重新探测' : 'Refresh' }}</UButton>
    </div>
    <p v-if="error || result?.error" class="text-sm text-red-700">{{ error || result.error }}</p>
    <div v-if="tabs.length > 1" class="flex flex-wrap gap-1">
      <button v-for="k in ['', ...tabs]" :key="k" class="rounded-lg px-3 py-1.5 text-xs cursor-pointer" :class="selected === k ? 'bg-stone-900 text-white' : 'bg-stone-100 hover:bg-stone-200'" @click="selected = k">{{ labels[k] || (isZh ? '全部' : 'All') }}</button>
    </div>
    <div class="max-h-[45vh] overflow-y-auto divide-y divide-stone-100">
      <div v-for="{ service, route, cap } in visible" :key="route?.id || service.id" class="flex items-center gap-3 py-3 pr-1">
        <span class="text-xs text-stone-500 w-12 shrink-0">{{ labels[service.category] }}</span>
        <div class="min-w-0 flex-1">
          <div class="text-sm font-medium break-all">{{ service.name }} <span v-if="service.preset" class="text-xs text-amber-700">{{ isZh ? '预设 · 权限待确认' : 'Preset · access unverified' }}</span></div>
          <div class="text-xs text-stone-500 truncate">
            <template v-if="route">{{ route.capability_slug }} {{ cap?.is_enabled === false ? (isZh ? '· 已全局停用' : '· Globally disabled') : '' }}</template>
            <template v-else-if="service.category === 'model'">{{ prices(service).map(p => '$' + p).join(' / ') }} {{ isZh ? '输入 / 输出 · 每百万' : 'per 1M in / out' }}</template>
            <template v-else>{{ service.method }} {{ service.method ? service.path : '' }} {{ isZh ? '用户价 $0 / 次' : 'User price $0 / call' }}</template>
          </div>
        </div>
        <UButton v-if="!route && service.category === 'model'" variant="ghost" color="neutral" icon="i-lucide-sliders-horizontal" :aria-label="isZh ? '定价和映射' : 'Pricing and mapping'" :disabled="loading || !!busy" @click="$emit('import', service.name)" />
        <USwitch :aria-label="service.name" :model-value="!!route?.is_enabled" :loading="busy === (route?.id || service.id)" :disabled="loading || !!busy || (!route?.is_enabled && !result?.ok)" @update:model-value="toggle(service, route)" />
      </div>
      <p v-if="!visible.length" class="text-center py-8 text-sm text-stone-500">{{ loading ? (isZh ? '正在探测…' : 'Discovering…') : (isZh ? '未发现匹配的服务' : 'No matching services') }}</p>
    </div>
  </div>
</template>
