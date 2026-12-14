<script setup lang="ts">
import type { Principal } from '~/composables/useSoloApi'

definePageMeta({ layout: 'portal' })

const { api } = useSoloApi()
const { isZh } = useI18nText()

const user = ref<Principal | null>(null)
const displayName = ref('')
const pwForm = reactive({ current_password: '', new_password: '' })
const verifyCode = ref('')
const verifySending = ref(false)
const verifying = ref(false)
const sessions = ref<{ id: string; is_current: boolean; expires_at: string; created_at: string }[]>([])
const notice = ref('')
const errorMsg = ref('')

async function loadAccount() {
  const [me, sessRes] = await Promise.all([
    api<{ user: Principal }>('/api/v1/auth/me'),
    api<{ sessions: { id: string; is_current: boolean; expires_at: string; created_at: string }[] }>('/api/v1/auth/sessions'),
  ])
  user.value = me.user
  displayName.value = me.user.display_name
  sessions.value = sessRes.sessions || []
}

onMounted(loadAccount)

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

async function requestVerification() {
  notice.value = ''
  errorMsg.value = ''
  verifySending.value = true
  try {
    await api('/api/v1/auth/request-email-verification', { method: 'POST' })
    notice.value = isZh.value ? '验证码已发送（请查收邮件）' : 'Verification code requested'
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    verifySending.value = false
  }
}

async function submitVerifyEmail() {
  notice.value = ''
  errorMsg.value = ''
  verifying.value = true
  try {
    await api('/api/v1/auth/verify-email', {
      method: 'POST',
      body: JSON.stringify({ code: verifyCode.value }),
    })
    verifyCode.value = ''
    notice.value = isZh.value ? '邮箱验证成功' : 'Email verified'
    await loadAccount()
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    verifying.value = false
  }
}

async function revokeSession(id: string) {
  notice.value = ''
  errorMsg.value = ''
  try {
    await api(`/api/v1/auth/sessions/${id}`, { method: 'DELETE' })
    notice.value = isZh.value ? '会话已吊销' : 'Session revoked'
    await loadAccount()
  } catch (e: any) {
    errorMsg.value = e.message
  }
}
</script>

<template>
  <div class="space-y-6 max-w-3xl">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '个人设置' : 'Account Settings' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">{{ user?.email }}</p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '基本资料' : 'Profile' }}</h2></template>
        <form class="space-y-3" @submit.prevent="saveProfile">
          <UFormField :label="isZh ? '昵称' : 'Display Name'">
            <UInput v-model="displayName" required class="w-full" />
          </UFormField>
          <UButton type="submit">{{ isZh ? '保存修改' : 'Save' }}</UButton>
        </form>
      </UCard>

      <UCard>
        <template #header><h2 class="font-semibold">{{ isZh ? '修改密码' : 'Change Password' }}</h2></template>
        <form class="space-y-3" @submit.prevent="changePassword">
          <UFormField :label="isZh ? '当前密码' : 'Current Password'">
            <UInput v-model="pwForm.current_password" type="password" required class="w-full" />
          </UFormField>
          <UFormField :label="isZh ? '新密码（至少 8 位）' : 'New Password'">
            <UInput v-model="pwForm.new_password" type="password" required minlength="8" class="w-full" />
          </UFormField>
          <UButton type="submit" color="neutral">{{ isZh ? '更新密码' : 'Update Password' }}</UButton>
        </form>
      </UCard>
    </div>

    <UCard>
      <template #header>
        <div class="flex items-center justify-between">
          <h2 class="font-semibold">{{ isZh ? '邮箱验证' : 'Email Verification' }}</h2>
          <UBadge :color="user?.email_verified_at ? 'success' : 'warning'" size="xs">
            {{ user?.email_verified_at ? (isZh ? '已验证' : 'Verified') : (isZh ? '未验证' : 'Unverified') }}
          </UBadge>
        </div>
      </template>
      <div v-if="user?.email_verified_at" class="text-xs text-slate-500">
        {{ isZh ? '验证时间' : 'Verified at' }}: {{ new Date(user.email_verified_at).toLocaleString() }}
      </div>
      <div v-else class="flex flex-wrap items-center gap-3">
        <UButton size="sm" variant="outline" :loading="verifySending" @click="requestVerification">
          {{ isZh ? '发送验证码' : 'Send Code' }}
        </UButton>
        <form class="flex items-center gap-2" @submit.prevent="submitVerifyEmail">
          <UInput v-model="verifyCode" :placeholder="isZh ? '输入 6 位验证码' : '6-digit code'" required class="w-40" />
          <UButton type="submit" size="sm" :loading="verifying">{{ isZh ? '验证邮箱' : 'Verify' }}</UButton>
        </form>
      </div>
    </UCard>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '活跃登录会话' : 'Active Sessions' }}</h2></template>
      <div class="divide-y divide-slate-100 text-sm">
        <div v-for="s in sessions" :key="s.id" class="py-2.5 flex items-center justify-between gap-3">
          <div class="space-y-0.5">
            <div class="flex items-center gap-2">
              <span class="font-mono text-xs text-slate-700">{{ s.id }}</span>
              <UBadge v-if="s.is_current" size="xs" color="primary" variant="subtle">{{ isZh ? '当前会话' : 'Current' }}</UBadge>
            </div>
            <div class="text-xs text-slate-400">
              {{ isZh ? '创建' : 'Created' }}: {{ new Date(s.created_at).toLocaleString() }} · {{ isZh ? '过期' : 'Expires' }}: {{ new Date(s.expires_at).toLocaleString() }}
            </div>
          </div>
          <UButton v-if="!s.is_current" size="xs" color="error" variant="ghost" @click="revokeSession(s.id)">
            {{ isZh ? '吊销' : 'Revoke' }}
          </UButton>
        </div>
        <p v-if="!sessions.length" class="text-xs text-slate-400 py-4 text-center">{{ isZh ? '暂无活跃会话' : 'No active sessions.' }}</p>
      </div>
    </UCard>
  </div>
</template>
