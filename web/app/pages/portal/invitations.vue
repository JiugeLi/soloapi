<script setup lang="ts">
import type { Principal } from '~/composables/useSoloApi'

definePageMeta({ layout: 'portal' })

const { api, refreshAuth, memberships, canAccessAdmin, setWorkspaceSlug } = useSoloApi()
const { isZh } = useI18nText()

const user = ref<Principal | null>(null)
const inviteToken = ref('')
const submitting = ref(false)
const notice = ref('')
const errorMsg = ref('')

onMounted(async () => {
  try {
    const me = await api<{ user: Principal }>('/api/v1/auth/me')
    user.value = me.user
  } catch {
    // layout handles auth redirect
  }
})

async function acceptInvitation() {
  const token = inviteToken.value.trim()
  if (!token) return
  submitting.value = true
  notice.value = ''
  errorMsg.value = ''
  try {
    const res = await api<{ invitation?: { workspace_id?: string } }>('/api/v1/workspace-invitations/accept', {
      method: 'POST',
      body: JSON.stringify({ token }),
    })
    inviteToken.value = ''
    let me = await refreshAuth()
    const joined = (me.memberships || []).find(m => m.workspace_id === res.invitation?.workspace_id)
    if (joined) {
      setWorkspaceSlug(joined.workspace_slug)
      me = await refreshAuth()
    }
    user.value = me.user
    notice.value = isZh.value
      ? '已接受空间邀请，当前工作区已切换为受邀空间。若拥有管理权限，可前往管理控制台继续配置。'
      : 'Invitation accepted. Your active workspace switched to the invited workspace.'
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="space-y-6 max-w-3xl">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '加入 Workspace' : 'Join Workspace' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '输入管理员发给你的空间邀请令牌（wsinv_...）即可加入对应工作区' : 'Enter the workspace invitation token (wsinv_...) you received to join that workspace.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '接受空间邀请' : 'Accept Workspace Invitation' }}</h2></template>
      <form class="flex flex-col sm:flex-row gap-3" @submit.prevent="acceptInvitation">
        <UInput
          v-model="inviteToken"
          placeholder="wsinv_..."
          required
          class="flex-1 font-mono"
        />
        <UButton type="submit" :loading="submitting" icon="i-lucide-user-plus">
          {{ isZh ? '加入空间' : 'Accept Invite' }}
        </UButton>
      </form>
      <p class="text-xs text-slate-400 mt-3">
        {{ isZh ? '邀请令牌仅对受邀邮箱生效，且有效期与使用次数由管理员设置。管理员可在「Workspace 与 App」页面创建邀请。' : 'The token only works for the invited email address and follows the expiry and usage rules set by the admin.' }}
      </p>
    </UCard>

    <UCard>
      <template #header><h2 class="font-semibold">{{ isZh ? '我已加入的工作区' : 'My Workspaces' }}</h2></template>
      <div class="divide-y divide-slate-100 text-sm">
        <div v-for="m in memberships" :key="m.workspace_id" class="py-2.5 flex items-center justify-between gap-3">
          <div>
            <span class="font-medium text-slate-900">{{ m.workspace_name }}</span>
            <span class="ml-2 font-mono text-xs text-slate-400">{{ m.workspace_slug }}</span>
          </div>
          <UBadge size="xs" color="primary" variant="subtle">{{ m.role }}</UBadge>
        </div>
        <p v-if="!memberships.length" class="text-xs text-slate-400 py-4 text-center">
          {{ isZh ? '暂无额外的工作区成员身份' : 'No workspace memberships yet.' }}
        </p>
      </div>
      <div v-if="canAccessAdmin(user)" class="pt-3">
        <UButton to="/admin/workspaces" size="sm" variant="soft" icon="i-lucide-shield-check">
          {{ isZh ? '前往管理控制台' : 'Open Admin Console' }}
        </UButton>
      </div>
    </UCard>
  </div>
</template>
