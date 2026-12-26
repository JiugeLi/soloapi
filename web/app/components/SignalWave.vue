<template>
  <svg class="wave" viewBox="0 0 300 190" preserveAspectRatio="none" aria-hidden="true">
    <path v-for="i in 36" :key="i" :d="`M-10 ${60+i*4} C70 ${245-i*2}, 154 ${216-i*4}, 209 ${96+i*3} S300 ${65-i*2}, 338 ${110-i*4}`" />
  </svg>
</template>

<style scoped>
.wave {
  position: absolute;
  inset: 0;
  width: var(--wave-width, 100%);
  pointer-events: none;
  height: 100%;
  fill: none;
  stroke: #ff672d;
  stroke-width: 0.8;
  z-index: -1;
  mask-image: linear-gradient(to right, black 58%, transparent), linear-gradient(to top, black, transparent 68%);
  mask-composite: intersect;
}
</style>
