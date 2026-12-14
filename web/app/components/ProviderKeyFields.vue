<script setup lang="ts">
export type ProviderKeyInput = { name: string; api_key: string }

const keys = defineModel<ProviderKeyInput[]>({ required: true })
const { isZh } = useI18nText()
</script>

<template>
  <fieldset class="space-y-2">
    <legend class="text-sm font-medium">{{ isZh ? '新增上游密钥' : 'New upstream API keys' }}</legend>
    <div v-for="(key, index) in keys" :key="index" class="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)_auto] gap-2">
      <UInput v-model="key.name" :aria-label="isZh ? '密钥名称' : 'Key name'" :placeholder="isZh ? '名称' : 'Name'" />
      <UInput v-model="key.api_key" aria-label="API key" type="password" autocomplete="new-password" placeholder="sk-..." />
      <UButton
        type="button"
        color="neutral"
        variant="ghost"
        icon="i-lucide-x"
        :aria-label="isZh ? '移除此密钥输入框' : 'Remove key input'"
        @click="keys.splice(index, 1)"
      />
    </div>
    <UButton
      type="button"
      size="sm"
      variant="outline"
      color="neutral"
      icon="i-lucide-plus"
      @click="keys.push({ name: '', api_key: '' })"
    >
      {{ isZh ? '添加密钥' : 'Add key' }}
    </UButton>
  </fieldset>
</template>
