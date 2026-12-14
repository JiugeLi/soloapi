<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, refreshAuth, currentUser } = useSoloApi()
const { isZh } = useI18nText()

const workspaces = ref<any[]>([])
const appsByWs = ref<Record<string, any[]>>({})
const membersByWs = ref<Record<string, any[]>>({})
const invitationsByWs = ref<Record<string, any[]>>({})
const wsForm = reactive({ slug: '', name: '', custom_domain: '', brand_name: 'SoloAPI' })
const appForm = reactive({ workspace_id: '', slug: '', name: '' })
const inviteForm = reactive<Record<string, { email: string; role: string; expires_in_hours: number }>>({})
const latestInviteToken = ref('')
const latestRuntimeToken = ref('')
const acceptToken = ref('')
const errorMsg = ref('')
const noticeMsg = ref('')

function ensureInviteForm(wsID: string) {
  if (!inviteForm[wsID]) {
    inviteForm[wsID] = { email: '', role: 'admin', expires_in_hours: 168 }
  }
  return inviteForm[wsID]
}

async function load() {
  const res = await api<{ workspaces: any[] }>('/api/v1/workspaces')
  workspaces.value = res.workspaces || []
  for (const ws of workspaces.value) {
    ensureInviteForm(ws.id)
    const [aRes, mRes, iRes] = await Promise.all([
      api<{ apps: any[] }>(`/api/v1/workspaces/${ws.id}/apps`),
      api<{ members: any[] }>(`/api/v1/workspaces/${ws.id}/members`).catch(() => ({ members: [] })),
      api<{ invitations: any[] }>(`/api/v1/workspaces/${ws.id}/invitations`).catch(() => ({ invitations: [] })),
    ])
    appsByWs.value[ws.id] = aRes.apps || []
    membersByWs.value[ws.id] = mRes.members || []
    invitationsByWs.value[ws.id] = iRes.invitations || []
  }
  if (!appForm.workspace_id && workspaces.value.length) {
    appForm.workspace_id = workspaces.value[0].id
  }
}

onMounted(load)

async function createWorkspace() {
  errorMsg.value = ''
  noticeMsg.value = ''
  try {
    await api('/api/v1/workspaces', {
      method: 'POST',
      body: JSON.stringify({
        slug: wsForm.slug,
        name: wsForm.name,
        custom_domain: wsForm.custom_domain,
        solomux_config: { brand_name: wsForm.brand_name },
      }),
    })
    wsForm.slug = ''
    wsForm.name = ''
    wsForm.custom_domain = ''
    await refreshAuth()
    await load()
    if (import.meta.client) window.dispatchEvent(new Event('soloapi:workspaces-changed'))
    noticeMsg.value = isZh.value ? 'Workspace 已创建' : 'Workspace created'
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createApp() {
  errorMsg.value = ''
  noticeMsg.value = ''
  latestRuntimeToken.value = ''
  try {
    const res = await api<{ runtime_token?: string; name: string }>(`/api/v1/workspaces/${appForm.workspace_id}/apps`, {
      method: 'POST',
      body: JSON.stringify({ slug: appForm.slug, name: appForm.name }),
    })
    latestRuntimeToken.value = res.runtime_token || ''
    noticeMsg.value = isZh.value ? `已创建 App「${res.name}」` : `App ${res.name} created`
    appForm.slug = ''
    appForm.name = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function rotateRuntimeToken(wsID: string, appID: string) {
  errorMsg.value = ''
  noticeMsg.value = ''
  latestRuntimeToken.value = ''
  try {
    const res = await api<{ runtime_token: string }>(`/api/v1/workspaces/${wsID}/apps/${appID}/rotate-runtime-token`, {
      method: 'POST',
    })
    latestRuntimeToken.value = res.runtime_token
    noticeMsg.value = isZh.value ? 'Runtime Token 已轮换' : 'Runtime token rotated'
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function toggleAppStatus(wsID: string, app: any) {
  errorMsg.value = ''
  noticeMsg.value = ''
  const nextStatus = app.status === 'active' ? 'disabled' : 'active'
  try {
    await api(`/api/v1/workspaces/${wsID}/apps/${app.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ status: nextStatus }),
    })
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function createInvitation(wsID: string) {
  errorMsg.value = ''
  noticeMsg.value = ''
  latestInviteToken.value = ''
  const form = ensureInviteForm(wsID)
  try {
    const res = await api<{ invitation: any; token: string }>(`/api/v1/workspaces/${wsID}/invitations`, {
      method: 'POST',
      body: JSON.stringify(form),
    })
    latestInviteToken.value = res.token
    noticeMsg.value = isZh.value ? `邀请已创建：${form.email}` : `Invitation created for ${form.email}`
    form.email = ''
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function revokeInvitation(wsID: string, invID: string) {
  errorMsg.value = ''
  noticeMsg.value = ''
  try {
    await api(`/api/v1/workspaces/${wsID}/invitations/${invID}`, { method: 'DELETE' })
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function acceptInvitation() {
  if (!acceptToken.value.trim()) return
  errorMsg.value = ''
  noticeMsg.value = ''
  try {
    await api('/api/v1/workspace-invitations/accept', {
      method: 'POST',
      body: JSON.stringify({ token: acceptToken.value.trim() }),
    })
    acceptToken.value = ''
    await refreshAuth()
    noticeMsg.value = isZh.value ? '已接受空间邀请' : 'Workspace invitation accepted'
    await load()
    if (import.meta.client) window.dispatchEvent(new Event('soloapi:workspaces-changed'))
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function updateMemberRole(wsID: string, userID: string, role: string) {
  errorMsg.value = ''
  noticeMsg.value = ''
  try {
    await api(`/api/v1/workspaces/${wsID}/members/${userID}`, {
      method: 'PATCH',
      body: JSON.stringify({ role }),
    })
    await refreshAuth()
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function removeMember(wsID: string, userID: string) {
  errorMsg.value = ''
  noticeMsg.value = ''
  try {
    await api(`/api/v1/workspaces/${wsID}/members/${userID}`, { method: 'DELETE' })
    await refreshAuth()
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function transferOwnership(wsID: string, targetUserID: string) {
  errorMsg.value = ''
  noticeMsg.value = ''
  try {
    await api(`/api/v1/workspaces/${wsID}/transfer-owner`, {
      method: 'POST',
      body: JSON.stringify({ target_user_id: targetUserID }),
    })
    await refreshAuth()
    noticeMsg.value = isZh.value ? '空间所有权已转移' : 'Workspace ownership transferred'
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

function canManageOwner(wsID: string): boolean {
  if (currentUser.value?.system_role === 'owner') return true
  return (membersByWs.value[wsID] || []).some(m => m.user_id === currentUser.value?.user_id && m.role === 'owner')
}
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? 'Workspace 与 App 管理' : 'Workspaces & Apps' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '每个 Workspace 自动拥有一个独立 SoloAPI 用户门户；仅默认空间占用主域名，其余空间通过自定义域名访问' : 'Each Workspace owns a built-in SoloAPI portal and optional custom Apps.' }}
      </p>
    </div>

    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />
    <UAlert v-if="noticeMsg" color="success" :title="noticeMsg" />
    <UAlert v-if="latestInviteToken" color="info" :title="(isZh ? '一次性邀请令牌（请复制给受邀用户）：' : 'One-time invite token: ') + latestInviteToken" />
    <UAlert v-if="latestRuntimeToken" color="info" :title="(isZh ? '一次性 App Runtime Token（请妥善保存）：' : 'One-time App Runtime Token: ') + latestRuntimeToken" />

    <UCard>
      <template #header><h2 class="font-semibold text-slate-900">{{ isZh ? '接受空间邀请' : 'Accept Workspace Invitation' }}</h2></template>
      <form class="flex flex-col sm:flex-row gap-2" @submit.prevent="acceptInvitation">
        <UInput v-model="acceptToken" :placeholder="isZh ? '输入邀请令牌 wsinv_...' : 'Enter invite token wsinv_...'" class="flex-1" />
        <UButton type="submit" icon="i-lucide-check">{{ isZh ? '加入空间' : 'Accept Invite' }}</UButton>
      </form>
    </UCard>

    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold text-slate-900">{{ isZh ? '新建 Workspace' : 'Create Workspace' }}</h2></template>
        <form class="space-y-3" @submit.prevent="createWorkspace">
          <UInput v-model="wsForm.slug" placeholder="Slug (e.g. acme)" required class="w-full" />
          <UInput v-model="wsForm.name" :placeholder="isZh ? '空间名称' : 'Name'" required class="w-full" />
          <UInput v-model="wsForm.custom_domain" :placeholder="isZh ? '自定义门户域名（如 portal.acme.com）' : 'Custom Domain'" class="w-full" />
          <UInput v-model="wsForm.brand_name" :placeholder="isZh ? '门户品牌名' : 'Portal Brand Name'" class="w-full" />
          <UButton type="submit" icon="i-lucide-plus">{{ isZh ? '创建空间' : 'Create Workspace' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold text-slate-900">{{ isZh ? '新建独立 App 产品' : 'Create Custom App' }}</h2></template>
        <form class="space-y-3" @submit.prevent="createApp">
          <select v-model="appForm.workspace_id" class="console-select w-full">
            <option v-for="w in workspaces" :key="w.id" :value="w.id">{{ w.name }}</option>
          </select>
          <UInput v-model="appForm.slug" placeholder="App slug (e.g. docgen)" required class="w-full" />
          <UInput v-model="appForm.name" :placeholder="isZh ? 'App 名称' : 'App name'" required class="w-full" />
          <UButton type="submit" icon="i-lucide-plus">{{ isZh ? '创建 App' : 'Create App' }}</UButton>
        </form>
      </UCard>
    </div>

    <div class="space-y-4">
      <UCard v-for="ws in workspaces" :key="ws.id">
        <template #header>
          <div class="flex items-center justify-between">
            <div>
              <span class="font-semibold text-slate-900">{{ ws.name }}</span>
              <span class="text-xs text-slate-400 ml-2 font-mono">({{ ws.slug }})</span>
            </div>
            <div class="flex gap-2">
              <UBadge v-if="ws.is_default" color="primary">{{ isZh ? '主域名默认空间' : 'Main Domain Default' }}</UBadge>
              <UBadge v-if="ws.custom_domain" variant="subtle">{{ ws.custom_domain }}</UBadge>
            </div>
          </div>
        </template>
        <div class="divide-y divide-slate-100">
          <div v-for="a in (appsByWs[ws.id] || [])" :key="a.id" class="flex flex-wrap items-center justify-between gap-2 text-sm py-2">
            <div class="space-x-2">
              <span class="font-medium text-slate-900">{{ a.name }}</span>
              <span class="text-xs text-slate-400 font-mono">{{ a.id }}</span>
              <UBadge :color="a.kind === 'solomux' ? 'info' : 'neutral'" size="xs">{{ a.kind }}</UBadge>
              <UBadge :color="a.status === 'active' ? 'success' : 'error'" size="xs" variant="subtle">{{ a.status }}</UBadge>
            </div>
            <div class="flex items-center gap-1.5">
              <UButton size="xs" variant="soft" icon="i-lucide-refresh-cw" @click="rotateRuntimeToken(ws.id, a.id)">
                {{ isZh ? '轮换 Runtime Token' : 'Rotate Runtime Token' }}
              </UButton>
              <UButton
                v-if="!a.is_default"
                size="xs"
                variant="ghost"
                :color="a.status === 'active' ? 'warning' : 'success'"
                @click="toggleAppStatus(ws.id, a)"
              >
                {{ a.status === 'active' ? (isZh ? '停用' : 'Disable') : (isZh ? '启用' : 'Enable') }}
              </UButton>
            </div>
          </div>
        </div>

        <div class="mt-4 pt-4 border-t border-slate-100 space-y-3">
          <h3 class="text-xs font-semibold uppercase tracking-wider text-slate-500">
            {{ isZh ? '空间成员与角色' : 'Workspace Members' }}
          </h3>
          <div class="divide-y divide-slate-100">
            <div v-for="m in (membersByWs[ws.id] || [])" :key="m.user_id" class="flex flex-wrap items-center justify-between gap-2 py-2 text-sm">
              <div>
                <span class="font-medium text-slate-900">{{ m.display_name || m.email }}</span>
                <span class="text-xs text-slate-400 ml-2">{{ m.email }}</span>
              </div>
              <div class="flex items-center gap-2">
                <select
                  :value="m.role"
                  class="console-select text-xs py-1 px-2"
                  @change="updateMemberRole(ws.id, m.user_id, ($event.target as HTMLSelectElement).value)"
                >
                  <option value="owner" :disabled="!canManageOwner(ws.id)">owner</option>
                  <option value="admin">admin</option>
                  <option value="member">member</option>
                </select>
                <UButton
                  v-if="canManageOwner(ws.id) && m.role !== 'owner'"
                  size="xs"
                  variant="soft"
                  color="primary"
                  @click="transferOwnership(ws.id, m.user_id)"
                >
                  {{ isZh ? '转移 Owner' : 'Transfer Owner' }}
                </UButton>
                <UButton
                  size="xs"
                  variant="ghost"
                  color="error"
                  @click="removeMember(ws.id, m.user_id)"
                >
                  {{ isZh ? '移除' : 'Remove' }}
                </UButton>
              </div>
            </div>
          </div>

          <h3 class="text-xs font-semibold uppercase tracking-wider text-slate-500 pt-2">
            {{ isZh ? '邀请成员' : 'Invitations' }}
          </h3>
          <form class="flex flex-wrap gap-2" @submit.prevent="createInvitation(ws.id)">
            <UInput v-model="ensureInviteForm(ws.id).email" type="email" :placeholder="isZh ? '受邀用户邮箱' : 'Invitee email'" required class="flex-1 min-w-[200px]" />
            <select v-model="ensureInviteForm(ws.id).role" class="console-select text-xs">
              <option value="admin">admin</option>
              <option value="member">member</option>
              <option v-if="canManageOwner(ws.id)" value="owner">owner</option>
            </select>
            <UButton type="submit" size="sm" icon="i-lucide-mail-plus">{{ isZh ? '发送邀请' : 'Create Invite' }}</UButton>
          </form>
          <div class="divide-y divide-slate-100">
            <div v-for="inv in (invitationsByWs[ws.id] || [])" :key="inv.id" class="flex items-center justify-between py-1.5 text-xs text-slate-600">
              <div>
                <span class="font-medium text-slate-800">{{ inv.email }}</span>
                <span class="ml-2 font-mono text-slate-400">{{ inv.token_hint }}</span>
                <UBadge size="xs" class="ml-2" :color="inv.status === 'pending' ? 'warning' : (inv.status === 'accepted' ? 'success' : 'neutral')">{{ inv.status }}</UBadge>
                <UBadge size="xs" class="ml-1" variant="subtle">{{ inv.role }}</UBadge>
              </div>
              <UButton v-if="inv.status === 'pending'" size="xs" variant="ghost" color="error" @click="revokeInvitation(ws.id, inv.id)">
                {{ isZh ? '撤销' : 'Revoke' }}
              </UButton>
            </div>
          </div>
        </div>
      </UCard>
    </div>
  </div>
</template>
