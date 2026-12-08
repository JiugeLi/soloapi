const LOCALE_KEY = 'soloapi_locale'

type Lang = 'zh-CN' | 'en-US'

const dict: Record<Lang, Record<string, string>> = {
  'zh-CN': {
    brand: 'SoloAPI',
    solomux: 'SoloMux',
    adminConsole: '管理控制台',
    openPortal: '打开 SoloMux 门户',
    signOut: '退出登录',
    language: 'EN',
    groupOverview: '运营概览',
    groupGateway: '模型与能力网关',
    groupWorkspace: '空间与产品',
    groupCommerce: '商业化与账务',
    groupSystem: '系统与权限',
    navOverview: '数据总览',
    navLogs: '请求记录',
    navProviders: '供应商管理',
    navModels: '模型广场',
    navWorkspaces: 'Workspace 与 App',
    navDeploy: 'Cloudflare 发布',
    navBilling: '账务与订单',
    navUsers: '用户与权限',
    allWorkspaces: '全部空间',
    allApps: '全部 App',
    portalDashboard: '账户与余额',
    portalKeys: 'API 密钥',
    portalModels: '可用模型与能力',
    portalBilling: '套餐与兑换',
    portalLogs: '调用记录',
  },
  'en-US': {
    brand: 'SoloAPI',
    solomux: 'SoloMux',
    adminConsole: 'Admin Console',
    openPortal: 'Open SoloMux Portal',
    signOut: 'Sign Out',
    language: '中文',
    groupOverview: 'Overview',
    groupGateway: 'AI Gateway',
    groupWorkspace: 'Workspaces & Apps',
    groupCommerce: 'Billing & Orders',
    groupSystem: 'Users & Access',
    navOverview: 'Dashboard',
    navLogs: 'Request Logs',
    navProviders: 'Providers',
    navModels: 'Model Marketplace',
    navWorkspaces: 'Workspaces & Apps',
    navDeploy: 'Cloudflare Deploy',
    navBilling: 'Billing & Orders',
    navUsers: 'Users & RBAC',
    allWorkspaces: 'All Workspaces',
    allApps: 'All Apps',
    portalDashboard: 'Overview',
    portalKeys: 'API Keys',
    portalModels: 'Models & Capabilities',
    portalBilling: 'Packages & Redeem',
    portalLogs: 'Request Logs',
  },
}

export function useI18nText() {
  const locale = useState<Lang>('soloapi_locale', () => {
    if (import.meta.client) {
      const saved = localStorage.getItem(LOCALE_KEY)
      if (saved === 'en-US' || saved === 'zh-CN') return saved
    }
    return 'zh-CN'
  })

  function toggleLocale() {
    locale.value = locale.value === 'zh-CN' ? 'en-US' : 'zh-CN'
    if (import.meta.client) {
      localStorage.setItem(LOCALE_KEY, locale.value)
    }
  }

  function t(key: string): string {
    return dict[locale.value][key] || key
  }

  const isZh = computed(() => locale.value === 'zh-CN')

  return { locale, isZh, toggleLocale, t }
}
