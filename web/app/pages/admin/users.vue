<script setup lang="ts">
definePageMeta({ layout: 'admin' })

const { api, formatNanoUSD } = useSoloApi()
const allPermissions = [
  'workspaces:manage',
  'users:manage',
  'providers:manage',
  'billing:manage',
  'deploy:manage',
  'analytics:read',
]

const users = ref<any[]>([])
const editingUser = ref<any>(null)
const editRole = ref<'admin' | 'user'>('admin')
const editPerms = ref<string[]>([])
const errorMsg = ref('')
const notice = ref('')

async function load() {
  const res = await api<{ users: any[] }>('/api/v1/users')
  users.value = res.users || []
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
    notice.value = `Updated permissions for ${editingUser.value.email}`
    editingUser.value = null
    await load()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6">
    <h1 class="text-2xl font-bold">Unified Users & Granular Admin RBAC</h1>
    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <UCard v-if="editingUser">
      <template #header>
        <div class="flex items-center justify-between">
          <h2 class="font-semibold">Delegate Admin Permissions: {{ editingUser.email }}</h2>
          <UButton size="xs" variant="ghost" @click="editingUser = null">Cancel</UButton>
        </div>
      </template>
      <div class="space-y-4">
        <div class="flex gap-3">
          <UButton size="sm" :variant="editRole === 'admin' ? 'solid' : 'outline'" @click="editRole = 'admin'">Admin</UButton>
          <UButton size="sm" :variant="editRole === 'user' ? 'solid' : 'outline'" @click="editRole = 'user'">Regular User</UButton>
        </div>
        <div v-if="editRole === 'admin'" class="grid grid-cols-2 md:grid-cols-3 gap-2">
          <label v-for="perm in allPermissions" :key="perm" class="flex items-center gap-2 text-sm border rounded p-2 cursor-pointer">
            <input type="checkbox" :checked="editPerms.includes(perm)" @change="togglePerm(perm)">
            <span class="font-mono text-xs">{{ perm }}</span>
          </label>
        </div>
        <UButton @click="savePermissions">Save Permissions (Owner Only)</UButton>
      </div>
    </UCard>

    <UCard>
      <div class="overflow-x-auto">
        <table class="w-full text-sm text-left">
          <thead class="text-xs text-gray-500 border-b">
            <tr>
              <th class="py-2">Email</th>
              <th class="py-2">App</th>
              <th class="py-2">Balance</th>
              <th class="py-2">Role</th>
              <th class="py-2">Permissions</th>
              <th class="py-2" />
            </tr>
          </thead>
          <tbody class="divide-y">
            <tr v-for="u in users" :key="u.id">
              <td class="py-2">{{ u.email }}</td>
              <td class="py-2">{{ u.app_name }}</td>
              <td class="py-2">{{ formatNanoUSD(u.balance_nano_usd) }}</td>
              <td class="py-2"><UBadge size="sm">{{ u.system_role }}</UBadge></td>
              <td class="py-2 font-mono text-xs">{{ (u.system_permissions || []).join(', ') || '-' }}</td>
              <td class="py-2 text-right">
                <UButton v-if="u.system_role !== 'owner'" size="xs" variant="soft" @click="startEdit(u)">Permissions</UButton>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </UCard>
  </div>
</template>
