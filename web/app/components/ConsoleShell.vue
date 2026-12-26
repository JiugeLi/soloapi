<script setup lang="ts">
import type { Principal } from '~/composables/useSoloApi'

defineProps<{
  brand: string
  home: string
  user: Principal | null
  subtitle?: string
  link?: { to: string, label: string }
  navGroups: { label: string, to: string, icon: string }[][]
}>()
defineEmits<{ logout: [] }>()
const { t, isZh, toggleLocale } = useI18nText()
const sidebarOpen = ref(false)
const desktopNav = ref(true)
</script>

<template>
  <div class="sa-console min-h-screen text-slate-900">
    <aside v-if="desktopNav" id="admin-sidebar" class="hidden lg:flex fixed inset-y-0 left-0 z-20 w-[196px] flex-col bg-[#efede6] border-r border-[#dbd8ce] text-[#22221e]">
      <NuxtLink :to="home" class="flex h-14 shrink-0 items-center gap-2.5 px-5 font-bold text-xl tracking-[-0.05em]">
        <SoloMark />
        <span class="truncate" :title="brand">{{ brand }}</span>
      </NuxtLink>
      <ConsoleNavigation :groups="navGroups" />
      <svg class="hidden [@media(min-height:760px)]:block shrink-0 w-full" viewBox="0 0 196 148" aria-hidden="true" fill="none">
        <path v-for="i in 24" :key="i" :d="`M-5 ${48+i*3} C58 ${92+i*3}, 71 ${-56+i*6}, 126 ${40+i*3} S194 ${53+i*2}, 208 ${14+i*3}`" stroke="#e84a24" stroke-width="0.85" />
      </svg>
      <NuxtLink v-if="link" :to="link.to" class="flex items-center gap-2 px-5 py-4 border-t border-black/10 text-[13px] text-stone-700 hover:text-black">
        <UIcon name="i-lucide-arrow-up-right" class="size-4" />
        {{ link.label }}
      </NuxtLink>
    </aside>

    <USlideover v-model:open="sidebarOpen" side="left" :title="brand" :ui="{ content: 'max-w-64', body: 'p-0 sm:p-0 bg-[#efede6]' }">
      <template #body>
        <ConsoleNavigation :groups="navGroups" @navigate="sidebarOpen = false" />
        <NuxtLink v-if="link" :to="link.to" class="block border-t border-black/10 px-5 py-4 text-sm" @click="sidebarOpen = false">{{ link.label }} ↗</NuxtLink>
      </template>
    </USlideover>

    <!-- Main Workspace -->
    <div class="flex flex-col min-h-screen" :class="{ 'lg:pl-[196px]': desktopNav }">
      <header class="sticky top-0 z-10 h-14 bg-[#faf9f5]/95 backdrop-blur border-b border-slate-200/80 px-3 sm:px-8 flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 sm:gap-3 min-w-0 flex-1">
          <UButton
            class="hidden lg:inline-flex" variant="ghost" color="neutral" size="sm" icon="i-lucide-panel-left"
            aria-controls="admin-sidebar" :aria-expanded="desktopNav" :aria-label="isZh ? '切换侧栏' : 'Toggle sidebar'"
            @click="desktopNav = !desktopNav"
          />
          <UButton class="lg:hidden shrink-0" :aria-label="isZh ? '菜单' : 'Menu'" data-testid="mobile-menu-btn" icon="i-lucide-menu" variant="ghost" color="neutral" size="sm" @click="sidebarOpen = true" />
          <slot name="workspace" />
        </div>

        <div class="flex items-center gap-1.5 sm:gap-2.5 shrink-0">
          <UButton size="xs" variant="outline" color="neutral" icon="i-lucide-languages" data-testid="locale-toggle" @click="toggleLocale">
            {{ t('language') }}
          </UButton>
          <div class="flex items-center gap-2 pl-1 sm:pl-2 border-l border-slate-200">
            <div class="w-7 h-7 rounded-full bg-[#272721] text-white text-xs font-semibold flex items-center justify-center">
              {{ (user?.display_name || user?.email || 'A').slice(0, 1).toUpperCase() }}
            </div>
            <div class="hidden md:block text-left leading-tight max-w-48">
              <div class="truncate text-xs font-medium text-slate-800">{{ user?.display_name || user?.email }}</div>
              <div class="truncate text-[10px] text-slate-500">{{ subtitle }}</div>
            </div>
            <UButton size="xs" variant="ghost" color="error" icon="i-lucide-log-out" :aria-label="isZh ? '退出登录' : 'Sign Out'" @click="$emit('logout')" />
          </div>
        </div>
      </header>

      <main class="console-content flex-1 p-4 sm:p-6 min-w-0 w-full lg:px-8">
        <div v-if="user">
          <slot />
        </div>
      </main>
    </div>
  </div>
</template>
