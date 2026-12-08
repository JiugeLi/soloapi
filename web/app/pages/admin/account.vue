<script setup lang="ts">
import type { Principal } from '~/composables/useSoloApi'

definePageMeta({ layout: 'admin' })

const { api } = useSoloApi()
const { isZh } = useI18nText()

const user = ref<Principal | null>(null)
const displayName = ref('')
const pwForm = reactive({ current_password: '', new_password: '' })
const notice = ref('')
const errorMsg = ref('')

onMounted(async () => {
  const me = await api<{ user: Principal }>('/api/v1/auth/me')
  user.value = me.user
  displayName.value = me.user.display_name
})

async function saveProfile() {
  notice.value = ''
  errorMsg.value = ''
  try {
    await api('/api/v1/auth/me', {
      method: 'PATCH',
      body: JSON.stringify({ display_name: displayName.value }),
    })
    notice.value = isZh.value ? '个人信息已更新' : 'Profile updated'
  } catch (e: any) {
    errorMsg.value = e.message
  }
}

async function changePassword() {
  notice.value = ''
  errorMsg.value = ''
  try {
    await api('/api/v1/auth/change-password', {
      method: 'POST',
      body: JSON.stringify(pwForm),
    })
    pwForm.current_password = ''
    pwForm.new_password = ''
    notice.value = isZh.value ? '密码修改成功' : 'Password updated'
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6 max-w-3xl">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '个人账户与安全设置' : 'Account & Security' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">{{ user?.email }}</p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '角色与授权范围' : 'Role & Permissions' }}</h2></template>
      <div class="flex flex-wrap items-center gap-2">
        <UBadge color="primary">{{ user?.system_role }}</UBadge>
        <UBadge v-for="perm in (user?.system_permissions || [])" :key="perm" variant="subtle" size="xs">{{ perm }}</UBadge>
      </div>
    </UCard>

    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '基本信息' : 'Profile' }}</h2></template>
        <form class="space-y-3" @submit.prevent="saveProfile">
          <UFormField :label="isZh ? '显示昵称' : 'Display Name'">
            <UInput v-model="displayName" required class="w-full" />
          </UFormField>
          <UButton type="submit">{{ isZh ? '保存昵称' : 'Save Name' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '修改密码' : 'Change Password' }}</h2></template>
        <form class="space-y-3" @submit.prevent="changePassword">
          <UFormField :label="isZh ? '当前密码' : 'Current Password'">
            <UInput v-model="pwForm.current_password" type="password" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '新密码（至少 8 位）' : 'New Password (min 8 chars)'">
            <UInput v-model="pwForm.new_password" type="password" required minlength="8" class="w-full" />
          </UFormField>
          <UButton type="submit" color="neutral">{{ isZh ? '更新密码' : 'Update Password' }}</UButton>
        </form>
      </UCard>
    </div>
  </div>
</template>
