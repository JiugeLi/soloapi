<script setup lang="ts">
defineProps<{ groups: { label: string, to: string, icon: string }[][] }>()
defineEmits<{ navigate: [] }>()
const route = useRoute()
const path = computed(() => route.path.replace(/\/$/, '') || '/')
</script>

<template>
  <nav class="flex-1 overflow-y-auto px-2.5 py-1">
    <div v-for="group in groups" :key="group[0]?.to" class="py-2 border-black/10 not-first:border-t">
      <NuxtLink
        v-for="item in group"
        :key="item.to"
        :to="item.to"
        :aria-current="path === item.to ? 'page' : undefined"
        class="flex items-center gap-2.5 px-2.5 min-h-11 lg:min-h-8.5 rounded-md text-[13px] font-medium transition-colors"
        :class="path === item.to ? 'bg-[#24241f] text-white [&_svg]:text-[#ff7148]' : 'text-stone-700 hover:bg-black/5 hover:text-black'"
        @click="$emit('navigate')"
      >
        <UIcon :name="item.icon" class="size-4 shrink-0" />
        {{ item.label }}
      </NuxtLink>
    </div>
  </nav>
</template>
