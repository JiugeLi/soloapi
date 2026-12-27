<script setup lang="ts">
const props = defineProps<{ admin?: boolean }>()
const { api } = useSoloApi()
const { isZh } = useI18nText()
const types = {
  tool: { name: 'Tool', icon: 'i-lucide-wrench' },
  mcp: { name: 'MCP', icon: 'i-lucide-plug' },
  agent: { name: 'Agent', icon: 'i-lucide-bot' },
}
type Kind = keyof typeof types
interface Item {
  id: string
  slug: string
  name: string
  kind: Kind
  is_enabled: boolean
  unit_price_nano_usd: number
  pricing_unit: string
  adapter?: string
  metadata?: { http_method?: string, provider_service?: { adapter?: string } }
}
interface Binding {
  id: string
  capability_id: string
  provider_id: string
  provider_name: string
  upstream_path: string
  upstream_model: string
  is_enabled: boolean
}
interface Provider { id: string; name: string; protocol: string; base_url: string; is_enabled: boolean }
const items = ref<Item[]>([])
const routes = ref<Binding[]>([])
const providers = ref<Provider[]>([])
const filter = ref<Kind | 'all'>('all')
const query = ref('')
const loading = ref(true)
const busy = ref(false)
const error = ref('')
const modal = ref<'edit' | 'routes' | 'use' | null>(null)
const current = ref<Item>()
const form = reactive({ slug: '', kind: 'tool' as Kind, method: 'POST', price: '0', enabled: true })
const route = reactive({ provider_id: '', upstream_path: '', upstream_model: '' })

const direct = ref(true)
const endpoint = ref('')
const apiKey = ref('')
const endpointLabel = computed(() => ({
  tool: isZh.value ? '接口 URL' : 'Endpoint URL',
  mcp: isZh.value ? 'MCP 服务器 URL' : 'MCP server URL',
  agent: isZh.value ? 'Agent 调用 URL' : 'Agent URL',
})[form.kind])
const pathHint = computed(() => ({ tool: '/search', mcp: '/mcp', agent: '/run' })[form.kind])
function routeURL(r: Binding) {
  const base = providers.value.find(p => p.id === r.provider_id)?.base_url || r.provider_name
  if (r.upstream_path && items.value.find(c => c.id === r.capability_id)?.metadata?.provider_service) {
    return new URL(base).origin + r.upstream_path
  }
  return base + (r.upstream_path && !r.upstream_path.startsWith('/') ? '/' : '') + r.upstream_path
}
function resetConnection(useURL = true) {
  direct.value = useURL
  endpoint.value = ''
  apiKey.value = ''
  route.provider_id = available.value[0]?.id || ''
  route.upstream_path = ''
  route.upstream_model = ''
  error.value = ''
}
watch(modal, (panel) => {
  apiKey.value = ''
  if (!panel && props.admin && (page.query.provider || page.query.binding)) {
    navigateTo('/admin/capabilities', { replace: true })
  }
})

function unit(c: Item) {
  const units: Record<string, string> = { request: '次', image: '张', minute: '分钟', second: '秒', page: '页' }
  return isZh.value ? units[c.pricing_unit] || c.pricing_unit : c.pricing_unit === 'request' ? 'call' : c.pricing_unit
}
function price(c: Item) {
  return c.unit_price_nano_usd ? '$' + (c.unit_price_nano_usd / 1e9).toFixed(9).replace(/0+$/, '').replace(/\.$/, '') : (isZh.value ? '免费' : 'Free')
}
const filtered = computed(() => items.value.filter(c =>
  (filter.value === 'all' || c.kind === filter.value)
  && (c.slug + ' ' + c.name).toLowerCase().includes(query.value.trim().toLowerCase())))
const available = computed(() => providers.value.filter(p => p.is_enabled && (
  current.value?.kind === 'tool' && ['image', 'second', 'minute'].includes(current.value.pricing_unit)
    ? p.protocol.startsWith('openai')
    : form.kind === 'mcp' ? ['mcp', 'http'].includes(p.protocol) : p.protocol === 'http')))
function bindings(id: string) {
  return routes.value.filter(r => r.capability_id === id)
}
async function load() {
  const prefix = props.admin ? '/api/v1' : '/api/v1/portal'
  const [catalog, upstreams, pool] = await Promise.all([
    api<{ capabilities: Item[] }>(prefix + '/capabilities?kind=non_model'),
    props.admin ? api<{ providers: Provider[] }>('/api/v1/providers') : null,
    props.admin ? api<{ routes: Binding[] }>('/api/v1/routes') : null,
  ])
  items.value = catalog.capabilities || []
  providers.value = upstreams?.providers || []
  routes.value = pool?.routes || []
  if (!available.value.some(p => p.id === route.provider_id)) route.provider_id = available.value[0]?.id || ''
}
const page = useRoute()
onMounted(async () => {
  try {
    await load()
    if (!props.admin) return
    const { provider, kind, binding } = page.query
    if (binding) {
      const item = items.value.find(c => c.id === binding)
      if (item) open('routes', item)
    } else if (provider && (kind === 'tool' || kind === 'mcp' || kind === 'agent')) {
      form.kind = kind
      if (!available.value.some(p => p.id === provider)) {
        error.value = isZh.value ? '供应商不可用' : 'Provider unavailable'
        return
      }
      filter.value = kind
      open('edit')
      resetConnection(false)
      route.provider_id = String(provider)
    }
  } catch (e: any) { error.value = e.message }
  finally { loading.value = false }
})

function open(panel: 'edit' | 'routes' | 'use', c?: Item) {
  error.value = ''
  current.value = c
  form.slug = c?.slug || ''
  form.kind = c?.kind || (filter.value === 'all' ? 'tool' : filter.value)
  form.method = c?.metadata?.http_method || 'POST'
  form.price = String((c?.unit_price_nano_usd || 0) / 1e9)
  form.enabled = c?.is_enabled ?? true
  resetConnection()
  modal.value = panel
}
async function change(action: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try { await action(); await load() } catch (e: any) { error.value = e.message }
  finally { busy.value = false }
}
function save() {
  return change(async () => {
    const id = current.value?.id
    const method = form.kind === 'tool' ? form.method : undefined
    const slug = form.slug.trim()
    const common = { slug, name: current.value && current.value.name !== current.value.slug ? current.value.name : slug, unit_price_nano_usd: Math.round(Number(form.price) * 1e9) }
    if (id) {
      await api('/api/v1/capabilities/' + id, {
        method: 'PATCH', body: JSON.stringify({ ...common, http_method: method, is_enabled: form.enabled }),
      })
      modal.value = null
    } else {
      const upstream = direct.value
        ? { url: endpoint.value.trim(), api_key: apiKey.value.trim() || undefined }
        : { provider_id: route.provider_id, path: route.upstream_path.trim() }
      if (direct.value) {
        let url: URL
        try { url = new URL(upstream.url!) } catch { throw new Error(isZh.value ? '请输入完整的 URL' : 'Enter a complete URL') }
        if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password || url.search || url.hash) {
          throw new Error(isZh.value ? '请填写不含凭据、查询参数和片段的 HTTP(S) 地址' : 'Use HTTP(S) without credentials, query or fragment')
        }
      }
      await api<Item>('/api/v1/capabilities', {
        method: 'POST', body: JSON.stringify({ ...common, kind: form.kind, upstream, metadata: { http_method: method } }),
      })
      query.value = ''
      filter.value = 'all'
      modal.value = null
    }
  })
}
function bind() {
  return change(async () => {
    await api(`/api/v1/capabilities/${current.value?.id}/routes`, { method: 'POST', body: JSON.stringify(route) })
    route.upstream_path = ''
  })
}
function remove(path: string, label: string) {
  if (!window.confirm(isZh.value ? `删除 ${label}？` : `Delete ${label}?`)) return
  return change(async () => {
    await api(path, { method: 'DELETE' })
    if (modal.value === 'edit') modal.value = null
  })
}
</script>

<template>
  <div class="space-y-5">
    <div class="flex items-center justify-between gap-3">
      <h1 class="text-xl font-semibold">{{ isZh ? '能力' : 'Capabilities' }}</h1>
      <UButton v-if="admin" icon="i-lucide-plus" @click="open('edit')">{{ isZh ? '添加能力' : 'Add capability' }}</UButton>
    </div>
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex gap-1 rounded-xl bg-stone-200/60 p-1">
        <button v-for="k in (['all', 'tool', 'mcp', 'agent'] as const)" :key="k" type="button"
          class="px-3 py-1.5 text-sm rounded-lg cursor-pointer" :aria-pressed="filter === k"
          :class="filter === k ? 'bg-white shadow-xs text-stone-950' : 'text-stone-500 hover:text-stone-900'"
          @click="filter = k">{{ k === 'all' ? (isZh ? '全部' : 'All') : types[k].name }}</button>
      </div>
      <UInput v-model="query" icon="i-lucide-search" :placeholder="isZh ? '搜索能力' : 'Search capabilities'" class="w-full sm:w-60" />
    </div>
    <UAlert v-if="error && !modal" color="error" :title="error" />
    <div class="rounded-2xl bg-white border border-stone-200 divide-y divide-stone-100">
      <div v-for="c in filtered" :key="c.id" class="flex items-center gap-3 px-4 py-4 flex-wrap">
        <span class="size-10 inline-grid place-items-center rounded-xl bg-orange-50 text-orange-700"><UIcon :name="types[c.kind].icon" class="size-5" /></span>
        <div class="flex-1 min-w-28">
          <div class="font-semibold break-all">{{ c.slug }}</div>
          <div class="text-xs text-stone-500 mt-1">{{ types[c.kind].name }}
            <span v-if="admin && c.kind === 'tool'"> · {{ c.metadata?.http_method || 'POST' }}</span>
            <span v-if="admin && !c.is_enabled"> · {{ isZh ? '已停用' : 'Disabled' }}</span>
          </div>
        </div>
        <span class="text-sm tabular-nums">{{ price(c) }}<span v-if="c.unit_price_nano_usd" class="text-stone-500"> / {{ unit(c) }}</span></span>
        <div class="flex gap-2 items-center">
          <UButton v-if="admin" variant="ghost" color="neutral" size="sm" @click="open('routes', c)">{{ isZh ? '路由' : 'Routes' }} · {{ bindings(c.id).length }}</UButton>
          <UButton v-if="admin" variant="ghost" color="neutral" icon="i-lucide-pencil" size="sm" :aria-label="isZh ? '编辑' : 'Edit'" @click="open('edit', c)" />
          <UButton variant="soft" size="sm" icon="i-lucide-code-2" @click="open('use', c)">{{ isZh ? '调用' : 'Use' }}</UButton>
        </div>
      </div>
      <div v-if="!loading && !filtered.length" class="text-center text-sm text-stone-500 py-12">
        {{ query || filter !== 'all' ? (isZh ? '没有匹配项' : 'No matches') : (isZh ? '暂无能力' : 'No capabilities yet') }}
      </div>
    </div>

    <UModal v-if="admin" :open="modal === 'edit'" :title="current ? (isZh ? '编辑能力' : 'Edit capability') : (isZh ? '添加能力' : 'Add capability')" @update:open="modal = null">
      <template #body>
        <form class="space-y-4" @submit.prevent="save">
          <div class="flex gap-2">
            <UButton v-for="(type,k) in types" :key="k" :icon="type.icon" :disabled="!!current && form.kind !== k"
              :variant="form.kind === k ? 'solid' : 'outline'" @click="form.kind = k; resetConnection()">{{ type.name }}</UButton>
          </div>
          <div class="grid grid-cols-[minmax(0,1fr)_minmax(0,0.7fr)] gap-3">
            <UFormField :label="isZh ? '调用 ID' : 'Public ID'">
              <UInput v-model="form.slug" required pattern="[a-zA-Z0-9_.\-]+" :placeholder="{ tool: 'web.search', mcp: 'git-mcp', agent: 'research' }[form.kind]" class="w-full" />
            </UFormField>
            <UFormField :label="current ? `USD / ${unit(current)}` : (isZh ? '美元 / 次' : 'USD / call')">
              <UInput v-model="form.price" required type="number" step="0.000000001" min="0" class="w-full" />
            </UFormField>
          </div>
          <template v-if="!current">
            <div class="space-y-1.5">
              <div class="flex justify-between gap-2 items-center">
                <label for="upstream" class="text-sm font-medium">{{ direct ? endpointLabel : (isZh ? '供应商' : 'Provider') }}</label>
                <button v-if="available.length" type="button" class="text-xs cursor-pointer text-orange-700 hover:underline" @click="resetConnection(!direct)">
                  {{ direct ? (isZh ? '使用已有供应商' : 'Use existing provider') : (isZh ? '填写 URL' : 'Enter URL') }}
                </button>
              </div>
              <div class="flex gap-2">
                <USelect v-if="form.kind === 'tool'" v-model="form.method" :items="['POST','GET','PUT','PATCH','DELETE']" aria-label="HTTP method" class="w-26 shrink-0" />
                <UInput v-if="direct" id="upstream" v-model="endpoint" type="url" required :placeholder="'https://api.example.com' + pathHint" class="min-w-0 flex-1" />
                <USelect v-else id="upstream" v-model="route.provider_id" :items="available" label-key="name" value-key="id" class="min-w-0 flex-1" />
              </div>
            </div>
            <UFormField v-if="direct" :label="isZh ? 'Bearer 密钥（可选）' : 'Bearer key (optional)'">
              <UInput v-model="apiKey" type="password" autocomplete="new-password" placeholder="API Key" class="w-full" />
            </UFormField>
            <UFormField v-else :label="isZh ? '上游路径（可选）' : 'Upstream path (optional)'">
              <UInput v-model="route.upstream_path" pattern="/.*" :placeholder="pathHint" class="w-full" />
            </UFormField>
          </template>
          <template v-else>
            <UFormField v-if="form.kind === 'tool' && !current.metadata?.provider_service" :label="isZh ? '上游请求方法' : 'Upstream method'">
              <USelect v-model="form.method" :items="['POST','GET','PUT','PATCH','DELETE']" class="w-full" />
            </UFormField>
            <div v-for="r in bindings(current.id)" :key="r.id" class="text-sm break-all text-stone-600">{{ routeURL(r) }}</div>
          </template>
          <USwitch v-if="current" v-model="form.enabled" :label="isZh ? '启用' : 'Enabled'" />
          <UAlert v-if="error" :title="error" color="error" />
          <div class="flex items-center">
            <UButton v-if="current" color="error" variant="ghost" @click="remove('/api/v1/capabilities/' + current.id, current.slug)">{{ isZh ? '删除' : 'Delete' }}</UButton>
            <UButton type="submit" class="ml-auto" :loading="busy">{{ isZh ? '保存' : 'Save' }}</UButton>
          </div>
        </form>
      </template>
    </UModal>

    <UModal v-if="admin" :open="modal === 'routes'" :title="current?.slug" @update:open="modal = null">
      <template #body>
        <div v-if="current" class="space-y-4">
          <div v-for="r in bindings(current.id)" :key="r.id" class="flex items-center gap-2 text-sm">
            <span class="flex-1 break-all">{{ routeURL(r) }} {{ r.upstream_model }}</span>
            <span v-if="!r.is_enabled">{{ isZh ? '已停用' : 'Disabled' }}</span>
            <UButton color="error" variant="ghost" icon="i-lucide-trash-2" :aria-label="isZh ? '删除路由' : 'Delete route'" @click="remove('/api/v1/routes/' + r.id, r.provider_name)" />
          </div>
          <form v-if="available.length && !current.metadata?.provider_service" class="space-y-4" @submit.prevent="bind">
            <UFormField :label="isZh ? '供应商' : 'Provider'">
              <USelect v-model="route.provider_id" :items="available" label-key="name" value-key="id" class="w-full" />
            </UFormField>
            <UFormField v-if="current.kind === 'tool' && ['image', 'second', 'minute'].includes(current.pricing_unit)" :label="isZh ? '上游模型' : 'Upstream model'">
              <UInput v-model="route.upstream_model" :placeholder="current.slug" class="w-full" />
            </UFormField>
            <UFormField :label="isZh ? '上游路径（可选）' : 'Upstream path (optional)'">
              <UInput v-model="route.upstream_path" pattern="/.*" :placeholder="{tool:'/search',mcp:'/mcp',agent:'/run'}[current.kind]" class="w-full" />
            </UFormField>
            <UButton type="submit" :loading="busy" icon="i-lucide-plus">{{ isZh ? '添加路由' : 'Add route' }}</UButton>
          </form>
          <UButton v-else-if="current.metadata?.provider_service" to="/admin/providers">{{ isZh ? '供应商配置' : 'Provider settings' }}</UButton>
          <UButton v-else to="/admin/providers" icon="i-lucide-plus">{{ isZh ? '添加供应商' : 'Add provider' }}</UButton>
          <UAlert v-if="error" :title="error" color="error" />
        </div>
      </template>
    </UModal>
    <InvokeDialog v-if="modal === 'use' && current" :kind="current.kind" :slug="current.slug" :adapter="current.adapter || current.metadata?.provider_service?.adapter" @close="modal = null" />
  </div>
</template>
