<script setup lang="ts">
import type { PortalContext, Principal } from '~/composables/useSoloApi'

const { api, formatNanoUSD, logout } = useSoloApi()
const router = useRouter()

const loading = ref(true)
const user = ref<Principal | null>(null)
const workspace = ref<PortalContext | null>(null)
const wallet = ref<any>(null)
const apiKeys = ref<any[]>([])
const packages = ref<any[]>([])
const logs = ref<any[]>([])
const newKeyName = ref('')
const createdSecretKey = ref('')
const redeemCode = ref('')
const notice = ref('')
const errorMsg = ref('')

async function loadPortal() {
  loading.value = true
  errorMsg.value = ''
  try {
    const status = await api<{ initialized: boolean }>('/api/v1/setup/status')
    if (!status.initialized) {
      await router.replace('/setup')
      return
    }
    const me = await api<{ user: Principal; workspace: PortalContext }>('/api/v1/auth/me')
    user.value = me.user
    workspace.value = me.workspace

    const [wRes, kRes, pRes, lRes] = await Promise.all([
      api('/api/v1/billing/wallet'),
      api<{ api_keys: any[] }>('/api/v1/api-keys'),
      api<{ packages: any[] }>('/api/v1/payment/packages'),
      api<{ logs: any[] }>('/api/v1/request-logs?limit=20'),
    ])
    wallet.value = wRes
    apiKeys.value = kRes.api_keys || []
    packages.value = pRes.packages || []
    logs.value = lRes.logs || []
  } catch {
    await router.replace('/login')
  } finally {
    loading.value = false
  }
}

onMounted(loadPortal)

async function createKey() {
  notice.value = ''
  errorMsg.value = ''
  try {
    const res = await api<{ key: string }>('/api/v1/api-keys', {
      method: 'POST',
      body: JSON.stringify({ name: newKeyName.value || 'solomux-key' }),
    })
    createdSecretKey.value = res.key
    newKeyName.value = ''
    await loadPortal()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function revokeKey(id: string) {
  await api(`/api/v1/api-keys/${id}`, { method: 'DELETE' })
  await loadPortal()
}

async function submitRedeem() {
  notice.value = ''
  errorMsg.value = ''
  try {
    const res = await api<{ credited_nano_usd: number }>('/api/v1/billing/redeem', {
      method: 'POST',
      body: JSON.stringify({ code: redeemCode.value }),
    })
    notice.value = `Redeemed ${formatNanoUSD(res.credited_nano_usd)}`
    redeemCode.value = ''
    await loadPortal()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createOrder(pkgId: string) {
  notice.value = ''
  errorMsg.value = ''
  try {
    const order = await api<{ id: string }>('/api/v1/payment/orders', {
      method: 'POST',
      body: JSON.stringify({ package_id: pkgId, provider: 'manual' }),
    })
    notice.value = `Order created (${order.id}). Pending payment confirmation.`
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function handleLogout() {
  await logout()
  await router.push('/login')
}
</script>

<template>
  <div class="min-h-screen bg-gray-50 dark:bg-gray-950">
    <header class="border-b border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900">
      <div class="max-w-6xl mx-auto px-6 h-14 flex items-center justify-between">
        <div class="flex items-center gap-3">
          <span class="font-bold text-lg">{{ workspace?.solomux_config?.brand_name || 'SoloMux' }}</span>
          <UBadge variant="subtle" size="sm">{{ workspace?.name }}</UBadge>
        </div>
        <div class="flex items-center gap-3">
          <span class="text-sm text-gray-500">{{ user?.email }}</span>
          <UButton
            v-if="user && (user.system_role === 'owner' || user.system_role === 'admin')"
            to="/admin"
            size="sm"
            variant="soft"
          >
            Admin Console
          </UButton>
          <UButton size="sm" variant="ghost" @click="handleLogout">Sign Out</UButton>
        </div>
      </div>
    </header>

    <main v-if="!loading" class="max-w-6xl mx-auto p-6 space-y-6">
      <UAlert v-if="notice" color="success" :title="notice" />
      <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
      <UAlert
        v-if="createdSecretKey"
        color="info"
        title="Copy your new API Key now (shown once)"
        :description="createdSecretKey"
      />

      <!-- Wallet + Quick Redeem -->
      <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
        <UCard>
          <div class="text-xs text-gray-500 uppercase">Available Balance</div>
          <div class="text-2xl font-bold mt-1">{{ formatNanoUSD(wallet?.available_nano_usd) }}</div>
          <div class="text-xs text-gray-400 mt-1">
            Total: {{ formatNanoUSD(wallet?.balance_nano_usd) }} · Reserved: {{ formatNanoUSD(wallet?.reserved_nano_usd) }}
          </div>
        </UCard>

        <UCard class="md:col-span-2">
          <div class="text-sm font-medium mb-2">Redeem Credit Code</div>
          <div class="flex gap-2">
            <UInput v-model="redeemCode" placeholder="SOLO-..." class="flex-1" />
            <UButton @click="submitRedeem">Redeem</UButton>
          </div>
        </UCard>
      </div>

      <!-- API Keys -->
      <UCard>
        <template #header>
          <div class="flex items-center justify-between">
            <h2 class="font-semibold">Gateway API Keys (use model: "solo-auto" or any enabled model)</h2>
            <div class="flex gap-2">
              <UInput v-model="newKeyName" placeholder="Key name" size="sm" />
              <UButton size="sm" @click="createKey">Create Key</UButton>
            </div>
          </div>
        </template>
        <div class="divide-y divide-gray-200 dark:divide-gray-800">
          <div v-for="k in apiKeys" :key="k.id" class="py-3 flex items-center justify-between">
            <div>
              <div class="font-medium text-sm">{{ k.name }}</div>
              <div class="text-xs text-gray-500 font-mono">{{ k.key_prefix }}</div>
            </div>
            <UButton size="xs" color="error" variant="ghost" @click="revokeKey(k.id)">Revoke</UButton>
          </div>
          <p v-if="!apiKeys.length" class="text-sm text-gray-500 py-3">No API keys yet.</p>
        </div>
      </UCard>

      <!-- Credit Packages -->
      <UCard v-if="packages.length">
        <template #header>
          <h2 class="font-semibold">Credit Packages</h2>
        </template>
        <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
          <div v-for="pkg in packages" :key="pkg.id" class="border rounded-lg p-4 flex flex-col justify-between">
            <div>
              <div class="font-semibold">{{ pkg.name }}</div>
              <div class="text-sm text-gray-500 mt-1">Credits: {{ formatNanoUSD(pkg.credit_nano_usd) }}</div>
              <div class="text-lg font-bold mt-2">{{ (pkg.price_minor / 100).toFixed(2) }} {{ pkg.currency }}</div>
            </div>
            <UButton class="mt-4" size="sm" block @click="createOrder(pkg.id)">Purchase</UButton>
          </div>
        </div>
      </UCard>

      <!-- Recent Usage Logs -->
      <UCard>
        <template #header>
          <h2 class="font-semibold">Recent Gateway Requests</h2>
        </template>
        <div class="overflow-x-auto">
          <table class="w-full text-sm text-left">
            <thead class="text-xs text-gray-500 border-b">
              <tr>
                <th class="py-2">Capability</th>
                <th class="py-2">Status</th>
                <th class="py-2">Tokens</th>
                <th class="py-2">Charge</th>
                <th class="py-2">Latency</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-200 dark:divide-gray-800">
              <tr v-for="l in logs" :key="l.id">
                <td class="py-2 font-mono text-xs">{{ l.capability_kind }}:{{ l.capability_slug }}</td>
                <td class="py-2">{{ l.status_code }}</td>
                <td class="py-2">{{ l.input_tokens }} / {{ l.output_tokens }}</td>
                <td class="py-2">{{ formatNanoUSD(l.charge_nano_usd) }}</td>
                <td class="py-2">{{ l.latency_ms }}ms</td>
              </tr>
            </tbody>
          </table>
          <p v-if="!logs.length" class="text-sm text-gray-500 py-3">No gateway requests recorded yet.</p>
        </div>
      </UCard>
    </main>
  </div>
</template>
