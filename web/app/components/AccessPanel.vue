<script setup lang="ts">
defineProps<{ brand: string, context?: string }>()
const { t, toggleLocale } = useI18nText()
</script>

<template>
  <main class="min-h-screen grid place-items-center p-4 sm:p-8">
    <section class="w-full max-w-md overflow-hidden rounded-2xl border border-slate-200 bg-white shadow-[0_16px_55px_-25px_#39251540]">
      <header class="signal-surface flex items-start justify-between gap-4 p-6 pb-12">
        <SignalWave />
        <div class="min-w-0">
          <div class="flex items-center gap-2.5 font-bold tracking-tight text-2xl">
            <SoloMark />
            <span class="wrap-anywhere">{{ brand }}</span>
          </div>
          <div v-if="context && context !== brand" class="mt-1 text-sm text-stone-300 wrap-anywhere">{{ context }}</div>
        </div>
        <button class="flex items-center gap-1.5 rounded-lg border border-white/25 px-2 py-1 text-xs hover:bg-white/10" data-testid="locale-toggle" @click="toggleLocale">
          <UIcon name="i-lucide-languages" class="size-4" />{{ t('language') }}
        </button>
      </header>
      <div class="p-5 sm:p-7 space-y-5">
        <slot />
      </div>
    </section>
  </main>
</template>
