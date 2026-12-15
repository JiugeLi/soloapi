const LOCALE_KEY = 'soloapi_locale'

type Lang = 'zh-CN' | 'en-US'

const dict: Record<Lang, Record<string, string>> = {
  'zh-CN': {
    brand: 'SoloAPI',
    solomux: 'SoloAPI',
    adminConsole: '管理控制台',
    openPortal: '打开用户门户',
    signOut: '退出登录',
    language: 'EN',
    groupOverview: '运营概览',
    groupGateway: '模型与能力网关',
    groupWorkspace: '空间与产品',
    groupCommerce: '商业化与账务',
    groupSystem: '系统与权限',
    navOverview: '数据总览',
    navProviders: '供应商管理',
    navModels: '模型广场',
    navRouter: '路由与调度',
    navLogs: '请求记录',
    navSettings: '网关与门户设置',
    navWorkspaces: 'Workspace 与 App',
    navDeploy: 'Cloudflare 发布',
    navBilling: '账务、套餐与支付',
    navUsers: '用户与权限',
    navAccount: '个人账户',
    allWorkspaces: '全部空间',
    allApps: '全部 App',
    portalDashboard: '账户总览',
    portalGroupApi: 'API 接入',
    portalGroupBilling: '账务与充值',
    portalGroupAccount: '账户设置',
    portalKeys: 'API 密钥',
    portalModels: '模型与能力',
    portalLogs: '消费记录',
    portalCredits: '余额与套餐',
    portalRedeem: '兑换码充值',
    portalAccount: '个人设置',
    portalJoin: '加入空间',
  },
  'en-US': {
    brand: 'SoloAPI',
    solomux: 'SoloAPI',
    adminConsole: 'Admin Console',
    openPortal: 'Open User Portal',
    signOut: 'Sign Out',
    language: '中文',
    groupOverview: 'Overview',
    groupGateway: 'AI Gateway',
    groupWorkspace: 'Workspaces & Apps',
    groupCommerce: 'Billing & Orders',
    groupSystem: 'Users & Access',
    navOverview: 'Dashboard',
    navProviders: 'Providers',
    navModels: 'Model Marketplace',
    navRouter: 'Routing & Pools',
    navLogs: 'Request Logs',
    navSettings: 'Gateway & Portal Settings',
    navWorkspaces: 'Workspaces & Apps',
    navDeploy: 'Cloudflare Deploy',
    navBilling: 'Billing & Payments',
    navUsers: 'Users & RBAC',
    navAccount: 'Account',
    allWorkspaces: 'All Workspaces',
    allApps: 'All Apps',
    portalDashboard: 'Dashboard',
    portalGroupApi: 'API Access',
    portalGroupBilling: 'Billing & Credits',
    portalGroupAccount: 'Account',
    portalKeys: 'API Keys',
    portalModels: 'Models & Capabilities',
    portalLogs: 'Consumption Logs',
    portalCredits: 'Balance & Packages',
    portalRedeem: 'Redeem Code',
    portalAccount: 'Profile & Password',
    portalJoin: 'Join Workspace',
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
