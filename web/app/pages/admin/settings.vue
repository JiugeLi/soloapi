<script setup lang="ts">
import type { PortalContext } from '~/composables/useSoloApi'

definePageMeta({ layout: 'admin' })

const { api } = useSoloApi()
const { isZh } = useI18nText()

const workspace = ref<PortalContext | null>(null)
const form = reactive({
  name: '',
  custom_domain: '',
  brand_name: 'SoloAPI',
  announcement: '',
  default_model: 'solo-auto',
  session_capture_enabled: false,
  session_capture_retention_hours: 24,
})
const saving = ref(false)
const notice = ref('')
const errorMsg = ref('')

onMounted(async () => {
  try {
    const me = await api<{ workspace: PortalContext }>('/api/v1/auth/me')
    workspace.value = me.workspace
    form.name = me.workspace.name || ''
    form.custom_domain = me.workspace.custom_domain || ''
    form.brand_name = (me.workspace.solomux_config?.brand_name && me.workspace.solomux_config.brand_name !== 'SoloMux') ? me.workspace.solomux_config.brand_name : 'SoloAPI'
    form.announcement = me.workspace.solomux_config?.announcement || ''
    form.default_model = me.workspace.solomux_config?.default_model || 'solo-auto'
    form.session_capture_enabled = Boolean(me.workspace.solomux_config?.session_capture_enabled)
    form.session_capture_retention_hours = Number(me.workspace.solomux_config?.session_capture_retention_hours || 24)
  } catch (e: any) {
    errorMsg.value = e.message
  }
})

async function save() {
  if (!workspace.value) return
  saving.value = true
  notice.value = ''
  errorMsg.value = ''
  try {
    await api(`/api/v1/workspaces/${workspace.value.workspace_id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        name: form.name,
        custom_domain: form.custom_domain,
        solomux_config: {
          brand_name: form.brand_name,
          announcement: form.announcement,
          default_model: form.default_model,
          session_capture_enabled: form.session_capture_enabled,
          session_capture_retention_hours: Number(form.session_capture_retention_hours || 24),
        },
      }),
    })
    notice.value = isZh.value ? '网关与 SoloAPI 门户设置已保存' : 'Settings saved'
  } catch (e: any) {
    errorMsg.value = e.message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div class="space-y-6 max-w-3xl">
    <div>
      <h1 class="text-xl font-semibold text-slate-900">{{ isZh ? '网关与门户设置' : 'Gateway & Portal Settings' }}</h1>
      <p class="text-sm text-slate-500 mt-0.5">
        {{ isZh ? '配置当前 Workspace 的 SoloAPI 用户门户品牌、默认推荐模型、自定义域名与公告' : 'Configure current Workspace SoloAPI portal branding and custom domain.' }}
      </p>
    </div>

    <UAlert v-if="notice" color="success" :title="notice" />
    <UAlert v-if="errorMsg" color="error" :title="errorMsg" />

    <UCard>
      <form class="space-y-4" @submit.prevent="save">
        <UFormField :label="isZh ? '空间名称' : 'Workspace Name'">
          <UInput v-model="form.name" required class="w-full" />
        </UFormField>
        <UFormField :label="isZh ? '门户品牌名称' : 'Portal Brand Name'">
          <UInput v-model="form.brand_name" required class="w-full" />
        </UFormField>
        <UFormField :label="isZh ? '绑定访问域名（留空则默认空间继续服务主域名）' : 'Custom Domain'">
          <UInput v-model="form.custom_domain" placeholder="portal.example.com" class="w-full" />
        </UFormField>
        <UFormField :label="isZh ? '门户默认推荐模型' : 'Default Recommended Model'">
          <UInput v-model="form.default_model" placeholder="solo-auto" class="w-full" />
        </UFormField>
        <UFormField :label="isZh ? '用户门户公告（展示于门户顶部）' : 'Portal Announcement'">
          <UTextarea v-model="form.announcement" :rows="3" :placeholder="isZh ? '例如：欢迎使用 SoloAPI，推荐使用 model: solo-auto 自动选择性价比最优模型。' : 'Optional announcement banner...'" class="w-full" />
        </UFormField>
        <div class="rounded-lg border border-slate-200 p-4 space-y-3 bg-slate-50/50">
          <div class="flex items-center justify-between gap-4">
            <div>
              <div class="text-sm font-medium text-slate-900">{{ isZh ? '会话抓包捕获（默认关闭）' : 'Opt-In Session Capture (Off by Default)' }}</div>
              <div class="text-xs text-slate-500">
                {{ isZh ? '仅在排查问题时开启：自动对 Authorization、API Key 与密钥字段脱敏，并在过期后清理' : 'Redacts Authorization, API keys, and tokens automatically and purges after retention expiry.' }}
              </div>
            </div>
            <label class="inline-flex items-center gap-2 text-sm">
              <input v-model="form.session_capture_enabled" type="checkbox" class="rounded border-slate-300">
              <span>{{ form.session_capture_enabled ? (isZh ? '已开启' : 'Enabled') : (isZh ? '已关闭' : 'Disabled') }}</span>
            </label>
          </div>
          <UFormField v-if="form.session_capture_enabled" :label="isZh ? '抓包保留时长（小时，1–168）' : 'Retention Hours (1–168)'">
            <UInput v-model.number="form.session_capture_retention_hours" type="number" min="1" max="168" class="w-40" />
          </UFormField>
        </div>
        <UButton type="submit" :loading="saving" icon="i-lucide-save">
          {{ isZh ? '保存设置' : 'Save Settings' }}
        </UButton>
      </form>
    </UCard>
  </div>
</template>
