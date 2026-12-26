export default defineNuxtConfig({
  ssr: false,
  icon: { mode: 'svg', clientBundle: { scan: true } },
  colorMode: { preference: 'light', fallback: 'light' },
  telemetry: false,
  modules: ['@nuxt/ui'],
  css: ['~/assets/css/main.css'],
  compatibilityDate: '2026-06-25',
  nitro: {
    routeRules: {
      '/api/**': { proxy: 'http://127.0.0.1:8080/api/**' },
      '/v1/**': { proxy: 'http://127.0.0.1:8080/v1/**' },
      '/healthz': { proxy: 'http://127.0.0.1:8080/healthz' },
    },
  },
})
