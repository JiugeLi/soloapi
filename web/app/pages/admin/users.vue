<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const { isZh } = useI18nText()

const allPermissions = [
  'workspaces:manage',
  'users:manage',
  'providers:manage',
  'billing:manage',
  'deploy:manage',
  'analytics:read',
]

const users = ref<any[]>([])
const searchQuery = ref('')
const loading = ref(false)
const editingUser = ref<any>(null)
const editRole = ref<'admin' | 'user'>('admin')
const editPerms = ref<string[]>([])
const errorMsg = ref('')
const notice = ref('')

const filteredUsers = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return users.value
  return users.value.filter(u =>
    `${u.email || ''} ${u.app_name || ''} ${u.system_role || ''} ${u.status || ''}`.toLowerCase().includes(q),
  )
})

async function load() {
  loading.value = true
  errorMsg.value = ''
  try {
    const res = await api<{ users: any[] }>('/api/v1/users')
    users.value = res.users || []
  } catch (e: any) {
    errorMsg.value = e?.message || String(e)
  } finally {
    loading.value = false
  }
}

onMounted(load)

function startEdit(u: any) {
  editingUser.value = u
  editRole.value = u.system_role === 'admin' ? 'admin' : 'user'
  editPerms.value = [...(u.system_permissions || [])]
}

function togglePerm(perm: string) {
  if (editPerms.value.includes(perm)) {
    editPerms.value = editPerms.value.filter(p => p !== perm)
  } else {
    editPerms.value.push(perm)
  }
}

async function savePermissions() {
  if (!editingUser.value) return
  errorMsg.value = ''
  notice.value = ''
  try {
    await api(`/api/v1/users/${editingUser.value.id}/permissions`, {
      method: 'PATCH',
      body: JSON.stringify({
        system_role: editRole.value,
        system_permissions: editRole.value === 'admin' ? editPerms.value : [],
      }),
    })
    notice.value = isZh.value ? `已更新 ${editingUser.value.email} 权限` : `Updated permissions for ${editingUser.value.email}`
    editingUser.value = null
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function toggleUserStatus(u: any) {
  errorMsg.value = ''
  notice.value = ''
  const nextStatus = u.status === 'active' ? 'disabled' : 'active'
  if (nextStatus === 'disabled' && typeof window !== 'undefined') {
    const msg = isZh.value ? `确认停用用户 ${u.email} 吗？停用后其现有会话与密钥将无法继续使用。` : `Disable user ${u.email}?`
    if (!window.confirm(msg)) return
  }
  try {
    await api(`/api/v1/users/${u.id}/status`, {
      method: 'PATCH',
      body: JSON.stringify({ status: nextStatus }),
    })
    notice.value = isZh.value ? `已将 ${u.email} 状态设为 ${nextStatus}` : `Updated ${u.email} status to ${nextStatus}`
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '统一用户与部分管理员权限' : 'Unified Users & Admin RBAC' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '涵盖 SoloAPI 网关用户与各 App 产品终端用户；Owner 可按权限点授予部分管理权限' : 'Manage SoloAPI and App users; Owner may delegate granular admin permissions.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <UCard v-if="editingUser">
      <template #header>
        <div class="flex items-center justify-between">
          <h2 class="font-semibold">{{ isZh ? '配置权限' : 'Permissions' }}: {{ editingUser.email }}</h2>
          <UButton size="xs" variant="ghost" @click="editingUser = null">{{ isZh ? '取消' : 'Cancel' }}</UButton>
        </div>
      </template>
      <div class="space-y-4">
        <div class="flex gap-2">
          <UButton size="sm" :variant="editRole === 'admin' ? 'solid' : 'outline'" @click="editRole = 'admin'">
            {{ isZh ? '部分权限管理员 (admin)' : 'Admin' }}
          </UButton>
          <UButton size="sm" :variant="editRole === 'user' ? 'solid' : 'outline'" @click="editRole = 'user'">
            {{ isZh ? '普通用户 (user)' : 'Regular User' }}
          </UButton>
        </div>
        <div v-if="editRole === 'admin'" class="grid grid-cols-2 md:grid-cols-3 gap-2">
          <label v-for="perm in allPermissions" :key="perm" class="flex items-center gap-2 text-sm border border-slate-200 rounded-lg p-2.5 cursor-pointer hover:bg-slate-50">
            <input type="checkbox" :checked="editPerms.includes(perm)" @change="togglePerm(perm)">
            <span class="font-mono text-xs">{{ perm }}</span>
          </label>
        </div>
        <UButton @click="savePermissions">{{ isZh ? '保存权限（仅 Owner）' : 'Save Permissions (Owner Only)' }}</UButton>
      </div>
    </UCard>

    <UCard>
      <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
        <UInput
          v-model="searchQuery"
          icon="i-lucide-search"
          :placeholder="isZh ? '按邮箱 / App / 角色 / 状态筛选…' : 'Filter by email, app, role, or status...'"
          class="w-72"
        />
        <span class="text-xs text-slate-400">{{ filteredUsers.length }} / {{ users.length }}</span>
      </div>
      <div class="overflow-x-auto">
        <table class="text-sm text-left">
          <thead class="bg-slate-50/80 text-xs text-slate-500 border-b border-slate-200">
            <tr>
              <th class="px-4 py-2.5">{{ isZh ? '邮箱' : 'Email' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '所属产品 / App' : 'App' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '余额' : 'Balance' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '角色 / 状态' : 'Role / Status' }}</th>
              <th class="px-4 py-2.5">{{ isZh ? '授权范围' : 'Permissions' }}</th>
              <th class="px-4 py-2.5 text-right" />
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100">
            <tr v-for="u in filteredUsers" :key="u.id" class="hover:bg-slate-50/60">
              <td class="px-4 py-3 font-medium">{{ u.email }}</td>
              <td class="px-4 py-3"><UBadge size="xs" variant="subtle">{{ u.app_name }}</UBadge></td>
              <td class="px-4 py-3 font-medium">{{ formatNanoUSD(u.balance_nano_usd) }}</td>
              <td class="px-4 py-3 space-x-1">
                <UBadge size="xs">{{ u.system_role }}</UBadge>
                <UBadge size="xs" :color="u.status === 'active' ? 'success' : 'error'" variant="subtle">{{ u.status }}</UBadge>
              </td>
              <td class="px-4 py-3 font-mono text-xs text-slate-500">{{ (u.system_permissions || []).join(', ') || '-' }}</td>
              <td class="px-4 py-3 text-right space-x-1.5 whitespace-nowrap">
                <UButton v-if="u.system_role !== 'owner'" size="xs" variant="soft" @click="startEdit(u)">
                  {{ isZh ? '分配权限' : 'Permissions' }}
                </UButton>
                <UButton
                  v-if="u.system_role !== 'owner'"
                  size="xs"
                  variant="ghost"
                  :color="u.status === 'active' ? 'warning' : 'success'"
                  @click="toggleUserStatus(u)"
                >
                  {{ u.status === 'active' ? (isZh ? '停用' : 'Disable') : (isZh ? '启用' : 'Enable') }}
                </UButton>
              </td>
            </tr>
            <tr v-if="loading && !users.length">
              <td colspan="6" class="px-4 py-8 text-center text-slate-400 text-xs">{{ isZh ? '正在加载用户列表…' : 'Loading users…' }}</td>
            </tr>
            <tr v-else-if="!loading && !filteredUsers.length">
              <td colspan="6" class="px-4 py-8 text-center text-slate-400 text-xs">{{ isZh ? '暂无匹配用户' : 'No matching users.' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
