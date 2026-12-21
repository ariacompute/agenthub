import { expect } from '@playwright/test'
import { uniqueId } from '../lib/cleanup.js'
import { readConfig } from '../e2e.config.js'

const config = readConfig()

/**
 * The proxy hop a containerised deployment sits behind. The console of such an
 * instance reaches the server from the docker gateway, not loopback, and the
 * identity endpoints only allow ten requests a minute per non-loopback address.
 * A journey that deliberately starts logged out must keep this header even
 * though it drops the stored credentials.
 */
export const forwardedHeaders = config.forwardedFor
  ? { 'X-Forwarded-For': config.forwardedFor }
  : {}

/**
 * The console has no data-testid attributes and its copy is localised in 13
 * languages, so journeys use structural selectors (id / class / role / value)
 * and freeze the language to English. All of these were read out of the real
 * components under web/src/views and web/src/components.
 */
export const SEL = {
  loginCard: '.login-card.card',
  loginEmail: '#login-email',
  loginPassword: '#login-password',
  loginName: '#login-name',
  loginConfirm: '#login-confirm',
  loginSubmit: '.login-submit',
  loginSwitch: 'button.login-switch',
  loginTabs: '.tabs[role=tablist] button.tab[role=tab]',
  oauthEntry: '.login-oauth a.btn.btn-ghost[href^="/api/auth/oauth/"]',
  shell: '.shell',
  sidebar: '.sidebar',
  navItem: (href) => `.nav a.nav-item[href="${href}"]`,
  menuToggle: '.topbar button.menu-toggle',
  mobileDrawer: '#mobile-nav',
  mobileDrawerBackdrop: '.mobile-nav-backdrop',
  account: '.topbar .chip.account strong',
  logout: '.topbar button.btn.btn-ghost',
  toolbarPrimary: '.toolbar button.btn-primary',
  drawer: '.drawer-backdrop',
  drawerForm: '.drawer-backdrop form.card.drawer',
  drawerSubmit: '.drawer-actions button[type=submit].btn-primary',
  drawerCancel: '.drawer-actions button.btn-ghost',
  resourceCard: '.grid article.card.resource-card',
  resourceTitle: '.resource-title',
  cardActions: '.card-actions > button.btn-ghost',
  curateAction: '.card-actions.curate > button.btn.btn-ghost',
  stateDot: '.state-wrap .state-dot',
  adminTabs: '.toolbar .tabs[role=tablist] button.tab[role=tab]',
  adminRow: '.admin-table[role=table] > .admin-row[role=row]',
  errorLine: '.error-line',
  empty: '.empty',
}

/** Called in beforeEach, before any navigation. */
export async function preparePage(page, lang = 'en') {
  await page.addInitScript((value) => {
    try { localStorage.setItem('agenthub.lang', value) } catch { /* about:blank */ }
  }, lang)
  // RegistryView, RegistriesView and SourcesView use native window.confirm.
  page.on('dialog', (dialog) => dialog.accept())
}

export async function open(page, path) {
  await page.goto(path)
  await expect(page.locator(SEL.shell)).toBeVisible({ timeout: 20000 })
}

/**
 * Replace the runtime-version fields in /healthz for one page while keeping the
 * rest of the real payload. Used by sidebar visibility journeys that need the
 * long release label without starting agent-cloud stubs.
 */
export async function stubRuntimeHealth(page, overrides = {}) {
  await page.route('**/healthz', async (route) => {
    const response = await route.fetch()
    const body = await response.json().catch(() => ({}))
    await route.fulfill({
      response,
      json: {
        ...body,
        version: 'v1.26.0',
        commit: '4596377',
        buildNote: '',
        agentVersion: '1.20.0',
        dshVersion: '0.2.2-rc.2',
        runtimeVersions: {
          updatedAt: '2026-12-21T12:00:00Z',
          stale: false,
          mixed: false,
          targets: {},
        },
        ...overrides,
      },
    })
  })
}

/** Pair a click with the write request it triggers (the app polls every 5s). */
export async function afterWrite(page, method, urlPart, action, timeout = 20000) {
  const pending = page.waitForResponse(
    (response) => response.request().method() === method && response.url().includes(urlPart),
    { timeout },
  )
  await action()
  return pending
}

export async function seedTask(page, resourceId, text = 'e2e ui task') {
  const response = await page.request.post('/a2a', {
    data: {
      jsonrpc: '2.0', id: Date.now(), method: 'message/send',
      params: {
        message: { role: 'user', parts: [{ type: 'text', text }] },
        metadata: { resourceId },
      },
    },
  })
  return (await response.json())?.result?.id || null
}

/** Route guards gate on a named permission; skip when the screen cannot open. */
export async function canPermission(page, permission) {
  try {
    const response = await page.request.get('/api/auth/me')
    if (!response.ok()) return false
    const body = await response.json()
    return body.user?.isOwner === true || (body.permissions || []).includes(permission)
  } catch { return false }
}

/** A read-only identity cannot drive the write journeys; skip instead of failing. */
export async function canWrite(page) {
  return canPermission(page, 'resources:write')
}

/**
 * A record the hub can actually run a task against. A real MCP record may point
 * at an endpoint nobody serves, so prefer the seeded demo MCP record or an
 * offline (mock) model over whatever happens to sort first in the catalogue.
 *
 * A deployment started from .env.example has AGENTHUB_SEED_DEMO off and so an
 * empty catalogue, therefore a journey must register a mock model itself instead
 * of skipping. `cleanup` removes it again only when the fixture created it.
 */
export async function ensureSendableResource(page) {
  const response = await page.request.get('/api/resources')
  if (response.ok()) {
    const body = await response.json()
    const usable = (body.resources || []).filter((e) => e.status === 'approved' || !e.status)
    const entry = usable.find((e) => e.id === 'demo-mcp') ||
      usable.find((e) => e.kind === 'model' &&
        (!e.kind_config?.model?.provider_mode || e.kind_config.model.provider_mode === 'mock'))
    if (entry) return { id: entry.id, cleanup: async () => {} }
  }
  const id = unique('e2e-ui-model')
  const created = await page.request.post('/api/resources', {
    data: {
      id,
      kind: 'model',
      name: id,
      version: '1.0.0',
      health: 'healthy',
      status: 'approved',
      visibility: 'public',
      namespace: 'default',
      kind_config: { model: { provider_mode: 'mock' } },
    },
  })
  if (!created.ok()) return null
  return { id, cleanup: () => apiCleanup(page, `/api/resources/${id}`) }
}

/** Idempotent: a 404 means the journey already removed the object. */
export async function apiCleanup(page, path) {
  try {
    await page.request.delete(path)
  } catch { /* never mask the test result */ }
}

export const unique = (prefix) => uniqueId(prefix)
