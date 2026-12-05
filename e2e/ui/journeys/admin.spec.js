import { test, expect } from '@playwright/test'
import {
  SEL, preparePage, open, afterWrite, unique, apiCleanup, canWrite, canPermission,
} from '../helpers.js'

test.describe('journey: administration', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('create a user, mint an API key and inspect the backup panel', async ({ page }) => {
    await open(page, '/admin')
    test.skip(!(await canWrite(page)), 'needs users:manage and apikeys:manage (owner identity)')

    const tabs = page.locator(SEL.adminTabs)
    await expect(tabs.first()).toBeVisible()

    let userId = null
    let keyId = null
    try {
      // --- users ---
      const email = `e2e-${unique('ui')}@example.test`
      await page.locator('.admin-head button.btn-primary').click()
      await expect(page.locator('#user-email')).toBeVisible()
      await page.locator('#user-email').fill(email)
      await page.locator('#user-name').fill('E2E UI User')
      await page.locator('#user-password').fill('e2e-password-123')
      const createdUser = await afterWrite(page, 'POST', '/api/users', () =>
        page.locator('.drawer-actions button[type=submit].btn-primary').click())
      expect(createdUser.status()).toBe(201)
      userId = (await createdUser.json())?.user?.id
      expect(userId).toBeTruthy()
      await expect(page.locator(SEL.adminRow).filter({ hasText: email })).toBeVisible()

      // --- api keys (last tab) ---
      await tabs.last().click()
      await page.locator('.admin-head button.btn-primary').click()
      await expect(page.locator('#key-name')).toBeVisible()
      await page.locator('#key-name').fill(unique('e2e-ui-key'))
      // The server rejects a key with an empty scope set, and the drawer starts
      // with none ticked: pick one through the real scope matrix before saving.
      const scope = page.locator('.scope-matrix input[type=checkbox]').first()
      await expect(scope).toBeVisible()
      await scope.check()
      const createdKey = await afterWrite(page, 'POST', '/api/api-keys', () =>
        page.locator('form.drawer-form button.btn-primary[type=submit]').click())
      expect(createdKey.status()).toBe(201)
      const key = (await createdKey.json())?.apiKey
      keyId = key?.id
      expect(key?.scopes?.length).toBeGreaterThan(0)
      // The one-time token is shown exactly once, in a read-only input.
      await expect(page.locator('input.token-input[readonly]')).toBeVisible()
      await page.locator('.token-block button.btn-primary').click()

      // --- backups ---
      await tabs.nth(4).click()
      // The panel first renders its disabled placeholder while the state
      // request is in flight, then swaps in the overview on an enabled
      // instance. Wait for either settled state instead of counting a node
      // that may be gone by the time the next assertion runs.
      await expect(page.locator('.backup-disabled, .backup-overview').first()).toBeVisible()
    } finally {
      if (keyId) await apiCleanup(page, `/api/api-keys/${keyId}`)
      if (userId) await apiCleanup(page, `/api/users/${userId}`)
    }
  })

  test('the audit console filters, verifies the chain and opens one record', async ({ page }) => {
    test.skip(!(await canPermission(page, 'audit:read')), 'the audit route needs audit:read')
    await open(page, '/audit')
    await expect(page).toHaveURL(/\/audit/)
    // AuditView has its own filter rail (.audit-filters), not the shared
    // .toolbar used by the other screens: time presets, selects, search, chain.
    const filters = page.locator('.audit-filters')
    await expect(filters).toBeVisible()
    await expect(filters.locator('select').first()).toBeVisible()
    await expect(filters.locator('#audit-search')).toBeVisible()
    await expect(page.locator('.audit-stats .audit-stat')).toHaveCount(3)

    // Every filter change is a fresh list read, not a client-side sieve: the
    // table only ever shows what the server answered for the window asked for.
    const narrowed = await afterWrite(page, 'GET', '/api/audit', () =>
      filters.locator('.segmented-item').first().click())
    expect(narrowed.ok()).toBeTruthy()
    await expect(filters.locator('.segmented-item').first()).toHaveClass(/active/)

    // The hash chain is the one claim the console lets the reader re-check.
    const verified = await afterWrite(page, 'GET', '/api/audit/verify', () =>
      filters.locator('button.btn').click())
    expect(verified.ok()).toBeTruthy()
    await expect(page.locator('.audit-chain')).toHaveAttribute('data-state', 'ok')

    // A row opens the drawer that shows the stored record, hashes included: the
    // list projects a subset, which is why the detail is fetched again.
    const row = page.locator('.audit-row:not(.audit-row-head)').first()
    if (!(await row.count())) test.skip(true, 'the audit trail is empty on this instance')
    await row.click()
    const drawer = page.locator('aside.audit-drawer')
    await expect(drawer).toBeVisible()
    await expect(drawer.locator('.audit-facts dt').first()).toBeVisible()
    await expect(drawer.locator('.audit-facts dd.audit-hash')).toHaveCount(2)
    await page.keyboard.press('Escape')
    await expect(drawer).toHaveCount(0)
  })
})
