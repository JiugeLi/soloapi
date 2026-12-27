import fs from 'node:fs'
import path from 'node:path'
import http from 'node:http'
import { spawn, execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { createRequire } from 'node:module'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const repoRoot = path.resolve(__dirname, '..')
const webDir = path.join(repoRoot, 'web')
const distDir = path.join(webDir, '.output', 'public')

const require = createRequire(path.join(webDir, 'package.json'))
const { chromium } = require('playwright-core')

const DB_URL =
  process.env.TEST_DATABASE_URL ||
  'postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable'
const API_PORT = Number(process.env.E2E_API_PORT || 18091)
const WEB_PORT = Number(process.env.E2E_WEB_PORT || 18092)
const BASE_URL = `http://127.0.0.1:${WEB_PORT}`
const BIN_PATH = path.join('/tmp', `soloapi-e2e-${process.pid}`)

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.mjs': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.ico': 'image/x-icon',
  '.woff2': 'font/woff2',
  '.woff': 'font/woff',
}

function assert(cond, msg) {
  if (!cond) throw new Error(`Assertion failed: ${msg}`)
}

function resetDatabaseTables() {
  try {
    execFileSync(
      'psql',
      [
        DB_URL,
        '-v',
        'ON_ERROR_STOP=1',
        '-c',
        `DO $$
         BEGIN
           IF to_regclass('public.workspaces') IS NOT NULL THEN
             TRUNCATE workspaces CASCADE;
           END IF;
           IF to_regclass('public.request_log_outbox') IS NOT NULL THEN
             TRUNCATE request_log_outbox CASCADE;
           END IF;
           IF to_regclass('public.request_session_captures') IS NOT NULL THEN
             TRUNCATE request_session_captures CASCADE;
           END IF;
         END $$;`,
      ],
      { stdio: 'pipe' },
    )
  } catch (err) {
    throw new Error(`Failed resetting TEST_DATABASE_URL (${DB_URL}): ${err.message}`)
  }
}

async function waitForHealth(url, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    try {
      const res = await fetch(url)
      if (res.ok) return
    } catch {
      // retry
    }
    await new Promise(r => setTimeout(r, 200))
  }
  throw new Error(`Timed out waiting for ${url}`)
}

function startStaticAndProxyServer() {
  const server = http.createServer(async (req, res) => {
    const reqUrl = req.url || '/'
    if (reqUrl.startsWith('/fixture-provider/')) {
      res.setHeader('Content-Type', 'application/json')
      res.end(JSON.stringify({ data: [{ id: 'sample-chat' }, { id: 'sample-image' }, { id: 'sample-tts' }] }))
      return
    }
    if (
      reqUrl.startsWith('/api/') ||
      reqUrl.startsWith('/v1/') ||
      reqUrl.startsWith('/healthz')
    ) {
      const upstream = http.request(
        {
          hostname: '127.0.0.1',
          port: API_PORT,
          path: reqUrl,
          method: req.method,
          headers: req.headers,
        },
        (upRes) => {
          res.writeHead(upRes.statusCode || 502, upRes.headers)
          upRes.pipe(res)
        },
      )
      upstream.on('error', (err) => {
        res.statusCode = 502
        res.end(`proxy error: ${err.message}`)
      })
      req.pipe(upstream)
      return
    }

    const cleanPath = reqUrl.split('?')[0]
    let filePath = path.join(distDir, cleanPath === '/' ? 'index.html' : cleanPath)
    if (!filePath.startsWith(distDir)) {
      res.statusCode = 403
      res.end('Forbidden')
      return
    }
    if (!fs.existsSync(filePath) || fs.statSync(filePath).isDirectory()) {
      const htmlCand = `${filePath}.html`
      if (fs.existsSync(htmlCand) && fs.statSync(htmlCand).isFile()) {
        filePath = htmlCand
      } else {
        filePath = path.join(distDir, '200.html')
      }
    }
    const ext = path.extname(filePath)
    res.setHeader('Content-Type', MIME_TYPES[ext] || 'application/octet-stream')
    fs.createReadStream(filePath).pipe(res)
  })
  return new Promise((resolve) => {
    server.listen(WEB_PORT, '127.0.0.1', () => resolve(server))
  })
}

function resolveBrowserExecutable() {
  if (process.env.PLAYWRIGHT_CHROME_PATH && fs.existsSync(process.env.PLAYWRIGHT_CHROME_PATH)) {
    return process.env.PLAYWRIGHT_CHROME_PATH
  }
  for (const cand of ['/usr/bin/google-chrome', '/usr/bin/chromium', '/usr/bin/chromium-browser']) {
    if (fs.existsSync(cand)) return cand
  }
  return undefined
}

async function run() {
  if (!fs.existsSync(path.join(distDir, '200.html'))) {
    throw new Error(`Missing built SPA at ${distDir}. Run 'npm run generate' in web/ first.`)
  }

  console.log('[e2e] Resetting disposable database & building soloapi-server...')
  resetDatabaseTables()
  execFileSync('go', ['build', '-o', BIN_PATH, './cmd/server'], {
    cwd: repoRoot,
    stdio: 'inherit',
  })

  const apiProc = spawn(BIN_PATH, [], {
    cwd: repoRoot,
    env: {
      ...process.env,
      ENV: 'prod',
      PORT: String(API_PORT),
      PUBLIC_ORIGIN: BASE_URL,
      DATABASE_URL: DB_URL,
      REDIS_URL: '',
      MASTER_ENCRYPTION_KEY:
        process.env.MASTER_ENCRYPTION_KEY ||
        '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
    },
    stdio: 'pipe',
  })
  let apiLogs = ''
  apiProc.stdout.on('data', d => { apiLogs += d.toString() })
  apiProc.stderr.on('data', d => { apiLogs += d.toString() })

  const webServer = await startStaticAndProxyServer()
  let browser

  try {
    await waitForHealth(`http://127.0.0.1:${API_PORT}/healthz`)
    console.log('[e2e] Server ready. Launching Chromium headless...')

    const executablePath = resolveBrowserExecutable()
    browser = await chromium.launch({
      headless: true,
      ...(executablePath ? { executablePath } : {}),
      args: ['--no-sandbox', '--disable-dev-shm-usage'],
    })

    const context = await browser.newContext({ viewport: { width: 1440, height: 900 } })
    const pageErrors = []
    const server5xx = []

    const attachMonitors = (p) => {
      p.on('pageerror', err => pageErrors.push(err.message))
      p.on('response', (resp) => {
        if (resp.status() >= 500 && resp.url().startsWith(BASE_URL)) {
          server5xx.push(`${resp.status()} ${resp.url()}`)
        }
      })
    }

    const tabA = await context.newPage()
    attachMonitors(tabA)

    // 1. Setup flow via real UI
    console.log('[e2e] Verifying first-run setup wizard...')
    await tabA.goto(`${BASE_URL}/`, { waitUntil: 'networkidle' })
    await tabA.waitForURL('**/setup', { timeout: 10000 })
    await tabA.fill('input[type="email"]', 'e2e-owner@soloapi.dev')
    await tabA.fill('input[type="password"]', 'OwnerPass123!')
    await tabA.click('button[type="submit"]')
    await tabA.waitForURL('**/admin/providers', { timeout: 15000 })
    await tabA.waitForSelector('h1')

    const addProvider = tabA.getByRole('button', { name: '添加供应商' })
    await addProvider.click()
    const dialog = tabA.getByRole('dialog')
    const pick = name => dialog.getByRole('button', { name, exact: true }).click()
    const endpoint = dialog.getByPlaceholder('https://api.example.com')
    assert(await dialog.getByRole('button', { name: 'Anthropic' }).count() === 0, 'Retired preset is still available')
    await pick('DeepSeek')
    await dialog.locator('input[type=password]').fill('fixture')
    await pick('返回')
    await pick('自定义模型')
    assert(!(await endpoint.inputValue()) && !(await dialog.locator('input[type=password]').inputValue()), 'Custom form retained provider data')
    await dialog.getByPlaceholder('my-provider').fill('fixture-provider')
    await dialog.locator('input[type=text]').first().fill('Fixture Catalog')
    await endpoint.fill(BASE_URL + '/fixture-provider')
    await pick('保存并探测')
    const modelSwitch = dialog.getByRole('switch', { name: 'sample-chat' })
    await modelSwitch.waitFor()
    for (const state of ['true', 'false', 'true']) {
      await modelSwitch.click()
      await dialog.locator('[role=switch][aria-checked=' + state + '][aria-label="sample-chat"]:not(:disabled)').waitFor()
    }
    await pick('图像')
    assert(await modelSwitch.count() === 0, 'Category filter ignored')
    await dialog.getByRole('switch', { name: 'sample-image' }).waitFor()
    await tabA.keyboard.press('Escape')
    await dialog.waitFor({ state: 'hidden' })
    for (const [name, url] of [
      ['阿里云百炼', 'https://dashscope.aliyuncs.com/compatible-mode/v1'],
      ['DeepSeek', 'https://api.deepseek.com'],
      ['Google Gemini', 'https://generativelanguage.googleapis.com/v1beta/openai'],
    ]) {
      await addProvider.click()
      await pick(name)
      assert(await endpoint.inputValue() === url, 'Incorrect model endpoint')
      await dialog.getByRole('button', { name: '保存供应商' }).click()
      await dialog.waitFor({ state: 'hidden' })
    }
    const gemini = tabA.locator('section').filter({ hasText: 'Google Gemini' }).last()
    await gemini.getByRole('button', { name: '添加模型' }).click()
    await dialog.getByPlaceholder('上游模型 ID').fill('fixture-gemini')
    await dialog.locator('button[type=submit]').click()
    await dialog.waitFor({ state: 'hidden' })
    await gemini.getByText('fixture-gemini', { exact: true }).first().waitFor()

    // Create MCP by URL and reuse a provider for a Tool, without external traffic.
    const fixtureStatus = await tabA.evaluate(async () => (await fetch('/api/v1/providers', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${localStorage.getItem('soloapi_session_token')}` },
      body: JSON.stringify({ protocol: 'http', slug: 'fixture-http', name: 'Fixture HTTP', base_url: 'https://example.invalid' }),
    })).status)
    assert(fixtureStatus === 201, 'Fixture provider creation failed')
    await tabA.goto(`${BASE_URL}/admin/capabilities`, { waitUntil: 'networkidle' })
    await tabA.getByRole('button', { name: '添加能力' }).click()
    await dialog.getByRole('button', { name: 'MCP' }).click()
    assert(await dialog.getByRole('combobox').count() === 0, 'MCP must not offer HTTP methods')
    const mcpURL = dialog.getByPlaceholder('https://api.example.com/mcp')
    assert(await mcpURL.evaluate(el => el.required), 'MCP endpoint must be required')
    await dialog.getByPlaceholder('git-mcp').fill('fixture.mcp')
    await mcpURL.fill('https://example.invalid/custom/mcp')
    await dialog.getByRole('button', { name: '保存' }).click()
    await dialog.waitFor({ state: 'hidden' })
    await tabA.getByRole('button', { name: '路由 · 1' }).click()
    await dialog.getByText('https://example.invalid/custom/mcp').waitFor()
    await tabA.keyboard.press('Escape')
    await dialog.waitFor({ state: 'hidden' })
    await tabA.getByRole('button', { name: '添加能力' }).click()
    await dialog.getByRole('button', { name: 'Agent' }).click()
    await dialog.getByPlaceholder('https://api.example.com/run').fill('https://example.invalid/run')
    await dialog.getByPlaceholder('API Key').fill('fixture')
    await dialog.getByRole('button', { name: 'Tool' }).click()
    assert(!(await dialog.getByPlaceholder('API Key').inputValue()), 'Key leaked across types')
    assert(!(await dialog.getByPlaceholder('https://api.example.com/search').inputValue()), 'URL leaked across types')
    await dialog.getByRole('combobox').click()
    await tabA.getByRole('option', { name: 'GET', exact: true }).click()
    await dialog.getByPlaceholder('web.search').fill('fixture.lookup')
    await dialog.getByRole('button', { name: '使用已有供应商' }).click()
    await dialog.getByPlaceholder('/search').fill('/lookup')
    await dialog.getByRole('button', { name: '保存' }).click()
    await tabA.getByText('Tool · GET').waitFor()
    await dialog.waitFor({ state: 'hidden' })
    await tabA.getByRole('button', { name: 'Tool', exact: true }).click()
    await tabA.getByRole('button', { name: '编辑', exact: true }).click()
    await dialog.getByRole('combobox').filter({ hasText: 'GET' }).waitFor()
    await dialog.getByRole('button', { name: '保存' }).click()
    await dialog.waitFor({ state: 'hidden' })
    await tabA.goto(`${BASE_URL}/portal/capabilities`, { waitUntil: 'networkidle' })
    await tabA.getByRole('button', { name: 'Tool', exact: true }).click()
    await tabA.getByRole('button', { name: '调用', exact: true }).first().click()
    await dialog.getByText('/v1/tools/fixture.lookup/invoke', { exact: false }).waitFor()
    await tabA.keyboard.press('Escape')
    for (const page of ['admin', 'portal']) {
      await tabA.goto(`${BASE_URL}/${page}/models`, { waitUntil: 'networkidle' })
      assert(await tabA.getByText('fixture.lookup').count() === 0, 'Tool leaked into models')
    }

    await tabA.goto(`${BASE_URL}/admin/providers`, { waitUntil: 'networkidle' })
    await tabA.setViewportSize({ width: 390, height: 844 })
    assert(await tabA.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 2), 'Provider list overflow')
    await tabA.getByPlaceholder('搜索供应商').fill('deepseek')
    assert(await tabA.getByText('Google Gemini', { exact: true }).count() === 0, 'Provider filter ignored')
    await tabA.getByText('DeepSeek', { exact: true }).waitFor()
    await tabA.setViewportSize({ width: 1440, height: 900 })
    for (const [action, hint, providerName] of [
      ['Agent', 'research', 'Fixture HTTP'],
      ['Tool', 'web.search', 'Fixture HTTP'],
      ['添加 MCP', 'git-mcp', 'fixture.mcp'],
    ]) {
      await tabA.goto(`${BASE_URL}/admin/providers`, { waitUntil: 'networkidle' })
      await tabA.getByRole('link', { name: action, exact: true }).click()
      await dialog.getByPlaceholder(hint).waitFor()
      await dialog.getByRole('combobox').filter({ hasText: providerName }).waitFor()
      assert(await dialog.locator('input[type=password]').count() === 0, 'Reuse should not request credentials')
      if (action === 'Agent') {
        await dialog.getByPlaceholder(hint).fill('fixture.agent')
        await dialog.getByPlaceholder('/run').fill('/run')
        await dialog.locator('button[type=submit]').click()
        await dialog.waitFor({ state: 'hidden' })
        await tabA.getByText('fixture.agent', { exact: true }).waitFor()
      }
    }

    // 2. Visit every admin screen at 1440px, checking layout overflow & headings
    const adminRoutes = [
      '/admin',
      '/admin/providers',
      '/admin/models',
      '/admin/capabilities',
      '/admin/router',
      '/admin/logs',
      '/admin/workspaces',
      '/admin/billing',
      '/admin/users',
      '/admin/settings',
      '/admin/deploy',
      '/admin/account',
    ]
    console.log('[e2e] Visiting all admin screens at 1440x900...')
    for (const r of adminRoutes) {
      await tabA.goto(`${BASE_URL}${r}`, { waitUntil: 'networkidle' })
      await tabA.waitForSelector('h1', { timeout: 10000 })
      const overflow = await tabA.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 2)
      assert(!overflow, `Horizontal overflow detected on desktop ${r}`)
    }

    // 3. Refresh persistence, deep link & browser back/forward history + bilingual EN/ZH toggle
    console.log('[e2e] Verifying refresh, deep links, history back/forward, and EN/ZH toggle...')
    await tabA.goto(`${BASE_URL}/admin/models`, { waitUntil: 'networkidle' })
    await tabA.reload({ waitUntil: 'networkidle' })
    assert(tabA.url().includes('/admin/models'), 'Reload must preserve /admin/models deep link')

    await tabA.goto(`${BASE_URL}/admin/users`, { waitUntil: 'networkidle' })
    await tabA.waitForSelector('h1')
    const initialTitle = (await tabA.locator('h1').textContent()) || ''
    await tabA.click('[data-testid="locale-toggle"]')
    await tabA.waitForTimeout(100)
    const toggledTitle = (await tabA.locator('h1').textContent()) || ''
    assert(initialTitle !== toggledTitle, `Locale toggle must translate heading (${initialTitle} vs ${toggledTitle})`)
    // Toggle back
    await tabA.click('[data-testid="locale-toggle"]')

    await tabA.goBack({ waitUntil: 'networkidle' })
    assert(tabA.url().includes('/admin/models'), `goBack should return to /admin/models, got ${tabA.url()}`)
    await tabA.goForward({ waitUntil: 'networkidle' })
    assert(tabA.url().includes('/admin/users'), `goForward should advance to /admin/users, got ${tabA.url()}`)

    // 4. Visit all portal screens
    console.log('[e2e] Visiting all portal screens at 1440x900...')
    const portalRoutes = [
      '/',
      '/portal/keys',
      '/portal/models',
      '/portal/capabilities',
      '/portal/credits',
      '/portal/logs',
      '/portal/redeem',
      '/portal/account',
      '/portal/invitations',
    ]
    for (const r of portalRoutes) {
      await tabA.goto(`${BASE_URL}${r}`, { waitUntil: 'networkidle' })
      await tabA.waitForSelector('h1', { timeout: 10000 })
    }

    // 5. Mobile viewport (390x844) + slideover drawer check
    console.log('[e2e] Verifying 390x844 mobile viewport & slideover navigation...')
    await tabA.setViewportSize({ width: 390, height: 844 })
    await tabA.goto(`${BASE_URL}/admin/providers`, { waitUntil: 'networkidle' })
    await tabA.waitForSelector('[data-testid="mobile-menu-btn"]', { timeout: 10000 })
    const mobileOverflow = await tabA.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 2)
    assert(!mobileOverflow, 'Horizontal overflow detected on mobile /admin/providers')
    await tabA.click('[data-testid="mobile-menu-btn"]')
    await tabA.waitForTimeout(200)
    await tabA.keyboard.press('Escape')
    for (const route of ['/admin/capabilities', '/portal/capabilities', '/portal/keys']) {
      await tabA.goto(`${BASE_URL}${route}`, { waitUntil: 'networkidle' })
      await tabA.waitForSelector('h1')
      assert(await tabA.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 2), `Mobile overflow on ${route}`)
    }
    await tabA.setViewportSize({ width: 1440, height: 900 })

    // 6. TEN-01e: Two-tab workspace isolation (Tab A switches to ws-two; Tab B stays on default across reload)
    console.log('[e2e] Verifying TEN-01e two-tab workspace isolation...')
    const ownerToken = await tabA.evaluate(() => window.localStorage.getItem('soloapi_session_token') || '')
    assert(ownerToken.length > 10, 'Missing owner token in localStorage')
    const createWsRes = await fetch(`${BASE_URL}/api/v1/workspaces`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${ownerToken}`,
      },
      body: JSON.stringify({ slug: 'ws-two', name: 'Workspace Two' }),
    })
    assert(createWsRes.status === 201, `Expected 201 creating ws-two, got ${createWsRes.status}`)

    const tabB = await context.newPage()
    attachMonitors(tabB)
    await tabB.goto(`${BASE_URL}/admin`, { waitUntil: 'networkidle' })
    await tabA.goto(`${BASE_URL}/admin`, { waitUntil: 'networkidle' })

    await tabA.waitForSelector('[data-testid="workspace-switcher"]', { timeout: 10000 })
    await tabB.waitForSelector('[data-testid="workspace-switcher"]', { timeout: 10000 })

    const switcher = tabA.getByTestId('workspace-switcher')
    await switcher.click()
    await tabA.getByRole('option', { name: 'Workspace Two', exact: true }).click()
    await switcher.filter({ hasText: 'Workspace Two' }).waitFor()

    const selected = tabA.waitForResponse(res => res.url().endsWith('/api/v1/auth/me') && res.request().method() === 'GET')
    await tabA.reload({ waitUntil: 'networkidle' })
    assert((await (await selected).json()).workspace?.slug === 'ws-two', 'Server did not select ws-two')
    await tabB.reload({ waitUntil: 'networkidle' })
    await tabA.waitForSelector('[data-testid="workspace-switcher"]')
    await tabB.waitForSelector('[data-testid="workspace-switcher"]')

    const tabASlug = await tabA.evaluate(() => window.sessionStorage.getItem('soloapi_tab_workspace_slug'))
    const tabBSlug = await tabB.evaluate(() => window.sessionStorage.getItem('soloapi_tab_workspace_slug'))
    assert(tabASlug === 'ws-two', `Tab A expected ws-two after reload, got ${tabASlug}`)
    assert(tabBSlug === 'default', `Tab B expected default after reload, got ${tabBSlug}`)
    await tabB.close()

    // 7. OBS-02d: Stale slower search response must never overwrite newer search results
    console.log('[e2e] Verifying OBS-02d out-of-order search response guard...')
    await tabA.route('**/api/v1/request-logs**', async (route) => {
      const reqUrl = new URL(route.request().url())
      const q = reqUrl.searchParams.get('q') || ''
      if (q === 'slow-old') {
        await new Promise(r => setTimeout(r, 450))
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            logs: [
              {
                id: '00000000-0000-0000-0000-000000000001',
                request_id: 'req-slow-stale',
                capability_kind: 'model',
                capability_slug: 'stale-model',
                provider_slug: 'openai',
                protocol: 'openai_chat',
                status_code: 200,
                input_tokens: 10,
                output_tokens: 5,
                cache_read_tokens: 0,
                cache_write_tokens: 0,
                charge_nano_usd: 1000,
                undercollected_nano_usd: 0,
                cost_nano_usd: 500,
                profit_nano_usd: 500,
                ttfb_ms: 10,
                latency_ms: 20,
                created_at: new Date().toISOString(),
              },
            ],
            total: 1,
            has_more: false,
            summary: { total: 1, success_count: 1, error_count: 0, total_charge_nano_usd: 1000, total_cost_nano_usd: 500, total_profit_nano_usd: 500, avg_latency_ms: 20 },
          }),
        })
        return
      }
      if (q === 'fast-new') {
        await new Promise(r => setTimeout(r, 20))
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            logs: [
              {
                id: '00000000-0000-0000-0000-000000000002',
                request_id: 'req-fast-fresh',
                capability_kind: 'model',
                capability_slug: 'fresh-model',
                provider_slug: 'secondary',
                protocol: 'openai_responses',
                status_code: 200,
                input_tokens: 20,
                output_tokens: 10,
                cache_read_tokens: 0,
                cache_write_tokens: 0,
                charge_nano_usd: 2000,
                undercollected_nano_usd: 0,
                cost_nano_usd: 800,
                profit_nano_usd: 1200,
                ttfb_ms: 5,
                latency_ms: 15,
                created_at: new Date().toISOString(),
              },
            ],
            total: 1,
            has_more: false,
            summary: { total: 1, success_count: 1, error_count: 0, total_charge_nano_usd: 2000, total_cost_nano_usd: 800, total_profit_nano_usd: 1200, avg_latency_ms: 15 },
          }),
        })
        return
      }
      await route.continue()
    })

    await tabA.goto(`${BASE_URL}/admin/logs`, { waitUntil: 'networkidle' })
    const searchInput = tabA.locator('input[data-testid="logs-search-input"], [data-testid="logs-search-input"] input').first()
    await searchInput.fill('slow-old')
    await tabA.waitForTimeout(200) // allow 150ms debounce to dispatch slow-old
    await searchInput.fill('fast-new')
    await tabA.waitForTimeout(700) // wait past BOTH 20ms fast and 450ms slow responses

    const tableText = (await tabA.locator('[data-testid="admin-logs-table"]').textContent()) || ''
    assert(tableText.includes('req-fast-fresh'), `Expected fast-new row to be visible, got: ${tableText}`)
    assert(!tableText.includes('req-slow-stale'), `Stale response overwrote newer search results: ${tableText}`)

    // 8. Invited user without admin access can accept the workspace invitation from the portal
    console.log('[e2e] Verifying invited user can accept workspace invitation from portal...')
    const meRes = await fetch(`${BASE_URL}/api/v1/auth/me`, {
      headers: { Authorization: `Bearer ${ownerToken}` },
    })
    const meJson = await meRes.json()
    const inviteEmail = `e2e-invitee-${Date.now()}@soloapi.dev`
    const invRes = await fetch(`${BASE_URL}/api/v1/workspaces/${meJson.workspace.workspace_id}/invitations`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${ownerToken}` },
      body: JSON.stringify({ email: inviteEmail, role: 'admin', expires_in_hours: 24 }),
    })
    assert(invRes.ok, `Expected invitation creation to succeed, got ${invRes.status}`)
    const invJson = await invRes.json()
    const inviteToken = invJson.token || invJson.invitation?.token
    assert(Boolean(inviteToken), 'Invitation response must include one-time token')

    const regRes = await fetch(`${BASE_URL}/api/v1/auth/register`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email: inviteEmail, password: 'InviteePass123!', display_name: 'Invitee' }),
    })
    assert(regRes.ok, `Expected invitee registration to succeed, got ${regRes.status}`)
    const regJson = await regRes.json()
    const inviteCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } })
    const invPage = await inviteCtx.newPage()
    attachMonitors(invPage)
    await invPage.addInitScript((tok) => {
      window.localStorage.setItem('soloapi_session_token', tok)
    }, regJson.token)
    await invPage.goto(`${BASE_URL}/portal/invitations`, { waitUntil: 'networkidle' })
    await invPage.waitForSelector('h1', { timeout: 10000 })
    await invPage.fill('input[placeholder="wsinv_..."]', inviteToken)
    await invPage.click('button:has-text("加入空间")')
    await invPage.waitForFunction(
      () => document.body.innerText.includes('已接受空间邀请'),
      null,
      { timeout: 10000 },
    )
    const inviteBody = await invPage.locator('body').textContent()
    assert((inviteBody || '').includes('管理控制台'), 'Workspace admin should see Admin Console entry after accepting invite')
    await inviteCtx.close()

    assert(pageErrors.length === 0, `Uncaught pageerrors: ${pageErrors.join('; ')}`)
    assert(server5xx.length === 0, `Server 5xx responses encountered: ${server5xx.join('; ')}`)
    console.log('[e2e] All Playwright desktop/mobile, two-tab isolation, and stale-search assertions PASSED!')
  } catch (err) {
    console.error('[e2e] FAILED:', err)
    if (apiLogs) console.error('[e2e] Server logs tail:\n', apiLogs.slice(-1500))
    process.exitCode = 1
  } finally {
    if (browser) await browser.close()
    webServer.close()
    apiProc.kill('SIGTERM')
    if (fs.existsSync(BIN_PATH)) fs.unlinkSync(BIN_PATH)
  }
}

await run()
