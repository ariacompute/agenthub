import { test, expect } from '@playwright/test'
import { preparePage, open, canPermission } from '../helpers.js'

const auditPath = (response) => new URL(response.url()).pathname

test.describe('journey: audit trail', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('filters the trail, opens one record and verifies the chain', async ({ page }) => {
    await open(page, '/audit')
    if (!(await canPermission(page, 'audit:read'))) {
      test.skip(true, 'the audit route needs audit:read')
    }
    await expect(page).toHaveURL(/\/audit/)

    // The tap records every request, so a signed-in console has rows as soon as
    // it loads: the three counters are the proof that the first read landed.
    await expect(page.locator('.audit-stats .audit-stat')).toHaveCount(3)
    const rows = page.locator('.audit-row[role=row]:not(.audit-row-head)')
    await expect(page.locator('.audit-table, .empty').first()).toBeVisible({ timeout: 20000 })
    if (!(await rows.count())) test.skip(true, 'the trail is empty on this instance')

    // One row carries five facts and the head names the same five.
    await expect(page.locator('.audit-row-head [role=columnheader]')).toHaveCount(5)
    await expect(rows.first().locator('[role=cell]')).toHaveCount(5)

    // The drawer is fed by GET /api/audit/{eventId}: what it shows is the stored
    // row, including both hash links the chain check depends on.
    const detail = page.waitForResponse(
      (response) => response.request().method() === 'GET'
        && /^\/api\/audit\/[^/]+$/.test(auditPath(response)) && auditPath(response) !== '/api/audit/verify',
      { timeout: 20000 },
    )
    await rows.first().click()
    expect((await detail).status()).toBe(200)

    const drawer = page.locator('.audit-drawer')
    await expect(drawer).toBeVisible()
    // time, actor, action, request, [resource], status, latency, prevHash, hash
    expect(await drawer.locator('.audit-facts dt').count()).toBeGreaterThanOrEqual(8)
    await expect(drawer.locator('.audit-hash')).toHaveCount(2)
    await expect(drawer.locator('.audit-hash').first()).not.toBeEmpty()

    await page.keyboard.press('Escape')
    await expect(drawer).toHaveCount(0)

    // "/" jumps to the search box from the table, the way a log viewer does.
    await page.keyboard.press('/')
    await expect(page.locator('#audit-search')).toBeFocused()

    // A task id typed into the search box travels as q, the same filter that
    // matches task_id on the server. Assert the request rather than the rows:
    // an instance that has never run A2A has nothing to find.
    const searchTaskId = 'task-e2e-search-0123456789abcdef'
    const searched = page.waitForResponse(
      (response) => response.request().method() === 'GET'
        && auditPath(response) === '/api/audit'
        && new URL(response.url()).searchParams.get('q') === searchTaskId,
      { timeout: 20000 },
    )
    await page.locator('#audit-search').fill(searchTaskId)
    await page.locator('#audit-search').press('Enter')
    expect((await searched).status()).toBe(200)
    await page.locator('#audit-search').fill('')
    await page.locator('#audit-search').press('Enter')

    // The result filter re-reads with the machine value; whatever it finds, the
    // table may only show refusals or the empty state that says so.
    const outcome = page.locator('select[aria-label="Result"]')
    const filtered = page.waitForResponse(
      (response) => response.request().method() === 'GET'
        && auditPath(response) === '/api/audit'
        && new URL(response.url()).searchParams.get('outcome') === 'denied',
      { timeout: 20000 },
    )
    await outcome.selectOption('denied')
    expect((await filtered).status()).toBe(200)
    await expect(page.locator('.audit-row[data-outcome="ok"], .audit-row[data-outcome="failed"]')).toHaveCount(0)
    if (await rows.count()) {
      for (const value of await rows.evaluateAll((els) => els.map((el) => el.dataset.outcome))) {
        expect(value).toBe('denied')
      }
    } else {
      await expect(page.locator('.empty')).toBeVisible()
    }

    // The window preset is a second read with a wider from/to, not a client side
    // filter: the request itself has to change.
    const preset = page.locator('.audit-filters .segmented-item')
    await expect(preset).toHaveCount(4)
    const widened = page.waitForResponse(
      (response) => response.request().method() === 'GET'
        && auditPath(response) === '/api/audit'
        && new URL(response.url()).searchParams.get('outcome') === null,
      { timeout: 20000 },
    )
    await outcome.selectOption('')
    await preset.nth(2).click()
    expect((await widened).status()).toBe(200)
    await expect(preset.nth(2)).toHaveClass(/active/)

    // The hash chain is the one claim the console lets the reader re-check, and
    // a clean trail has to answer ok — anything else is a real defect here.
    const verified = page.waitForResponse(
      (response) => auditPath(response) === '/api/audit/verify',
      { timeout: 30000 },
    )
    await page.getByRole('button', { name: 'Verify chain' }).click()
    expect((await verified).status()).toBe(200)
    const chain = page.locator('.audit-chain')
    await expect(chain).toHaveAttribute('data-state', 'ok', { timeout: 30000 })
    await expect(chain.locator('.audit-chain-count')).not.toBeEmpty()
  })

  test('shows the task id of the row the drawer was opened from', async ({ page }) => {
    await open(page, '/audit')
    if (!(await canPermission(page, 'audit:read'))) {
      test.skip(true, 'the audit route needs audit:read')
    }

    const rows = page.locator('.audit-row[role=row]:not(.audit-row-head)')
    await expect(page.locator('.audit-table, .empty').first()).toBeVisible({ timeout: 20000 })
    if (!(await rows.count())) test.skip(true, 'the trail is empty on this instance')

    // A stored row with a task id cannot be assumed on every instance, so put
    // one in the detail response instead: this asserts the rendering contract,
    // not the lifetime of whichever demo task this instance last ran.
    const taskId = 'task-e2e-drawer-0123456789abcdef'
    await page.route(
      (url) => url.pathname.startsWith('/api/audit/') && url.pathname !== '/api/audit/verify',
      async (route) => {
        const response = await route.fetch()
        const body = await response.json()
        body.taskId = taskId
        await route.fulfill({ response, json: body })
      },
    )

    await rows.first().click()
    const drawer = page.locator('.audit-drawer')
    await expect(drawer).toBeVisible()
    const facts = drawer.locator('.audit-facts')
    await expect(facts.locator('dt', { hasText: /^Task$/ })).toBeVisible()
    await expect(facts.locator('dd.mono', { hasText: taskId })).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(drawer).toHaveCount(0)
  })

  test('hides the task id when a legacy row has none', async ({ page }) => {
    await open(page, '/audit')
    if (!(await canPermission(page, 'audit:read'))) {
      test.skip(true, 'the audit route needs audit:read')
    }

    const rows = page.locator('.audit-row[role=row]:not(.audit-row-head)')
    await expect(page.locator('.audit-table, .empty').first()).toBeVisible({ timeout: 20000 })
    if (!(await rows.count())) test.skip(true, 'the trail is empty on this instance')

    // Rows written before the task-id migration carry no task_id. The drawer
    // must omit the whole fact, not show an empty or "undefined" value.
    await page.route(
      (url) => url.pathname.startsWith('/api/audit/') && url.pathname !== '/api/audit/verify',
      async (route) => {
        const response = await route.fetch()
        const body = await response.json()
        delete body.taskId
        await route.fulfill({ response, json: body })
      },
    )

    await rows.first().click()
    const drawer = page.locator('.audit-drawer')
    await expect(drawer).toBeVisible()
    const facts = drawer.locator('.audit-facts')
    await expect(facts.locator('dt', { hasText: /^Task$/ })).toHaveCount(0)
    await expect(facts.locator('dd.mono', { hasText: 'undefined' })).toHaveCount(0)
  })

  test('uses the localized task label in the drawer', async ({ page }) => {
    await preparePage(page, 'zh')
    await open(page, '/audit')
    if (!(await canPermission(page, 'audit:read'))) {
      test.skip(true, 'the audit route needs audit:read')
    }

    const rows = page.locator('.audit-row[role=row]:not(.audit-row-head)')
    await expect(page.locator('.audit-table, .empty').first()).toBeVisible({ timeout: 20000 })
    if (!(await rows.count())) test.skip(true, 'the trail is empty on this instance')

    const taskId = 'task-e2e-drawer-zh-0123456789abcdef'
    await page.route(
      (url) => url.pathname.startsWith('/api/audit/') && url.pathname !== '/api/audit/verify',
      async (route) => {
        const response = await route.fetch()
        const body = await response.json()
        body.taskId = taskId
        await route.fulfill({ response, json: body })
      },
    )

    await rows.first().click()
    const facts = page.locator('.audit-drawer .audit-facts')
    await expect(facts.locator('dt', { hasText: /^任务编号$/ })).toBeVisible()
    await expect(facts.locator('dd.mono', { hasText: taskId })).toBeVisible()
  })
})
