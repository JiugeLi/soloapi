<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const providers = ref<any[]>([])
const capabilities = ref<any[]>([])
const errorMsg = ref('')
const notice = ref('')

const provForm = reactive({ slug: '', name: '', protocol: 'openai', base_url: 'https://api.openai.com', api_key: '' })
const capForm = reactive({
  kind: 'model',
  slug: '',
  name: '',
  input_price_nano_usd: 1000000000,
  output_price_nano_usd: 2000000000,
  unit_price_nano_usd: 0,
  solo_auto_tier: '' as string | number,
})
const routeForm = reactive({ capability_id: '', provider_id: '', upstream_model: '', upstream_path: '', priority: 100 })

async function load() {
  const [pRes, cRes] = await Promise.all([
    api<{ providers: any[] }>('/api/v1/providers'),
    api<{ capabilities: any[] }>('/api/v1/capabilities'),
  ])
  providers.value = pRes.providers || []
  capabilities.value = cRes.capabilities || []
  if (!routeForm.provider_id && providers.value.length) routeForm.provider_id = providers.value[0].id
  if (!routeForm.capability_id && capabilities.value.length) routeForm.capability_id = capabilities.value[0].id
}

onMounted(load)

async function createProvider() {
  errorMsg.value = ''
  try {
    await api('/api/v1/providers', { method: 'POST', body: JSON.stringify(provForm) })
    provForm.slug = ''
    provForm.name = ''
    provForm.api_key = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createCapability() {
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
    capForm.slug = ''
    capForm.name = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createRoute() {
  errorMsg.value = ''
  notice.value = ''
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
    notice.value = 'Route attached successfully'
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6">
    <h1 class="text-2xl font-bold">Providers, Capabilities & solo-auto Routes</h1>
    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <div class="grid grid-cols-1 lg:grid-cols-3 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">Add Provider</h2></template>
        <form class="space-y-3" @submit.prevent="createProvider">
          <UInput v-model="provForm.slug" placeholder="Slug (e.g. openai)" required class="w-full" />
          <UInput v-model="provForm.name" placeholder="Name" required class="w-full" />
          <select v-model="provForm.protocol" class="border rounded px-3 py-2 text-sm w-full bg-white dark:bg-gray-900">
            <option value="openai">openai</option>
            <option value="anthropic">anthropic</option>
            <option value="http">http (tool/agent)</option>
            <option value="mcp">mcp</option>
          </select>
          <UInput v-model="provForm.base_url" placeholder="Base URL" required class="w-full" />
          <UInput v-model="provForm.api_key" type="password" placeholder="API Key (encrypted at rest)" class="w-full" />
          <UButton type="submit" block>Save Provider</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">Add Capability</h2></template>
        <form class="space-y-3" @submit.prevent="createCapability">
          <select v-model="capForm.kind" class="border rounded px-3 py-2 text-sm w-full bg-white dark:bg-gray-900">
            <option value="model">model</option>
            <option value="tool">tool</option>
            <option value="mcp">mcp</option>
            <option value="agent">agent</option>
          </select>
          <UInput v-model="capForm.slug" placeholder="Slug (e.g. gpt-4o / web.search)" required class="w-full" />
          <UInput v-model="capForm.name" placeholder="Display Name" required class="w-full" />
          <UInput v-model.number="capForm.input_price_nano_usd" type="number" placeholder="Input nano-USD / 1M" class="w-full" />
          <UInput v-model.number="capForm.output_price_nano_usd" type="number" placeholder="Output nano-USD / 1M" class="w-full" />
          <UInput v-model.number="capForm.unit_price_nano_usd" type="number" placeholder="Unit nano-USD / req" class="w-full" />
          <select v-model="capForm.solo_auto_tier" class="border rounded px-3 py-2 text-sm w-full bg-white dark:bg-gray-900">
            <option value="">No solo-auto tier</option>
            <option :value="0">solo-auto Tier 0 (Fast)</option>
            <option :value="1">solo-auto Tier 1</option>
            <option :value="2">solo-auto Tier 2</option>
            <option :value="3">solo-auto Tier 3 (Strong)</option>
          </select>
          <UButton type="submit" block>Create Capability</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">Bind Route</h2></template>
        <form class="space-y-3" @submit.prevent="createRoute">
          <select v-model="routeForm.capability_id" class="border rounded px-3 py-2 text-sm w-full bg-white dark:bg-gray-900">
            <option v-for="c in capabilities" :key="c.id" :value="c.id">{{ c.kind }}:{{ c.slug }}</option>
          </select>
          <select v-model="routeForm.provider_id" class="border rounded px-3 py-2 text-sm w-full bg-white dark:bg-gray-900">
            <option v-for="p in providers" :key="p.id" :value="p.id">{{ p.name }} ({{ p.protocol }})</option>
          </select>
          <UInput v-model="routeForm.upstream_model" placeholder="Upstream model (e.g. gpt-4o-mini)" class="w-full" />
          <UInput v-model="routeForm.upstream_path" placeholder="Upstream path (e.g. /v1/chat/completions)" class="w-full" />
          <UInput v-model.number="routeForm.priority" type="number" placeholder="Priority (lower first)" class="w-full" />
          <UButton type="submit" block>Bind Route</UButton>
        </form>
      </UCard>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">Providers</h2></template>
        <div class="divide-y">
          <div v-for="p in providers" :key="p.id" class="py-2 flex items-center justify-between text-sm">
            <div>
              <div class="font-medium">{{ p.name }} <span class="text-xs text-gray-500">({{ p.slug }})</span></div>
              <div class="text-xs text-gray-500">{{ p.base_url }}</div>
            </div>
            <UBadge :color="p.health_status === 'healthy' ? 'success' : 'warning'" size="sm">{{ p.health_status }}</UBadge>
          </div>
        </div>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">Capabilities</h2></template>
        <div class="divide-y">
          <div v-for="c in capabilities" :key="c.id" class="py-2 flex items-center justify-between text-sm">
            <div>
              <div class="font-medium">{{ c.kind }}:{{ c.slug }}</div>
              <div class="text-xs text-gray-500">
                Unit: {{ formatNanoUSD(c.unit_price_nano_usd) }} · In/Out: {{ formatNanoUSD(c.input_price_nano_usd) }} / {{ formatNanoUSD(c.output_price_nano_usd) }}
              </div>
            </div>
            <UBadge v-if="c.solo_auto_tier !== null && c.solo_auto_tier !== undefined" color="primary" size="sm">
              solo-auto T{{ c.solo_auto_tier }}
            </UBadge>
          </div>
        </div>
      </UCard>
    </div>
  </div>
</template>
