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
  metadata?: { http_method?: string }
}
interface Binding {
  id: string
  capability_id: string
  provider_name: string
  upstream_path: string
  upstream_model: string
  is_enabled: boolean
}
interface Provider { id: string; name: string; protocol: string }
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
const available = computed(() => providers.value.filter(p =>
  current.value?.kind === 'tool' && ['image', 'second', 'minute'].includes(current.value.pricing_unit)
    ? p.protocol.startsWith('openai')
    : current.value?.kind === 'mcp' ? ['mcp', 'http'].includes(p.protocol) : p.protocol === 'http'))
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
onMounted(async () => {
  try { await load() } catch (e: any) { error.value = e.message }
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
  route.provider_id = available.value[0]?.id || ''
  route.upstream_path = ''
  route.upstream_model = ''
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
      const created = await api<Item>('/api/v1/capabilities', {
        method: 'POST', body: JSON.stringify({ ...common, kind: form.kind, metadata: { http_method: method } }),
      })
      query.value = ''
      filter.value = 'all'
      open('routes', created)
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
              :variant="form.kind === k ? 'solid' : 'outline'" @click="form.kind = k">{{ type.name }}</UButton>
          </div>
          <UFormField :label="isZh ? '调用 ID' : 'Public ID'">
            <UInput v-model="form.slug" required pattern="[a-zA-Z0-9_.\-]+" :placeholder="{ tool: 'web.search', mcp: 'git-mcp', agent: 'research' }[form.kind]" class="w-full" />
          </UFormField>
          <UFormField v-if="form.kind === 'tool'" :label="isZh ? '上游请求方法' : 'Upstream method'">
            <USelect v-model="form.method" :items="['POST','GET','PUT','PATCH','DELETE']" class="w-full" />
          </UFormField>
          <UFormField :label="current ? `USD / ${unit(current)}` : (isZh ? '单次价格（美元）' : 'USD per call')">
            <UInput v-model="form.price" required type="number" step="0.000000001" min="0" class="w-full" />
          </UFormField>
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
            <span class="flex-1 break-all">{{ r.provider_name }} {{ r.upstream_path || r.upstream_model }}</span>
            <span v-if="!r.is_enabled">{{ isZh ? '已停用' : 'Disabled' }}</span>
            <UButton color="error" variant="ghost" icon="i-lucide-trash-2" :aria-label="isZh ? '删除路由' : 'Delete route'" @click="remove('/api/v1/routes/' + r.id, r.provider_name)" />
          </div>
          <form v-if="available.length" class="space-y-4" @submit.prevent="bind">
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
          <UButton v-else to="/admin/providers" icon="i-lucide-plus">{{ isZh ? '添加供应商' : 'Add provider' }}</UButton>
          <UAlert v-if="error" :title="error" color="error" />
        </div>
      </template>
    </UModal>
    <InvokeDialog v-if="modal === 'use' && current" :kind="current.kind" :slug="current.slug" @close="modal = null" />
  </div>
</template>
