import { test, expect } from '@playwright/test'
import {
  SEL, preparePage, open, unique, apiCleanup, canWrite, canPermission,
} from '../helpers.js'

test.describe('journey: canonical display name', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('shows and searches display_name across every resource surface', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs resources:write (owner identity)')

    // A display name distinct from the registry name is the only thing that can
    // catch a view or a search endpoint falling back to raw `name`: seeded demo
    // resources have no display_name, so older journeys cannot see this gap.
    const name = unique('e2e-ui-raw')
    const displayName = unique('E2E Shown')
    let id = null
    try {
      const created = await page.request.post('/api/resources', {
        data: {
          id: name,
          kind: 'model',
          name,
          display_name: displayName,
          version: '1.0.0',
          health: 'healthy',
          status: 'approved',
          visibility: 'public',
          namespace: 'default',
          kind_config: { model: { provider_mode: 'mock' } },
        },
      })
      expect(created.status()).toBe(201)
      const body = await created.json()
      id = body?.id
      expect(id).toBeTruthy()
      expect(body?.display_name).toBe(displayName)

      // Registry card title and backend q search.
      await open(page, '/registry')
      const card = page.locator(SEL.resourceCard).filter({ hasText: displayName })
      await expect(card.locator(SEL.resourceTitle)).toHaveText(displayName)
      const search = page.locator('input[type=search]')
      await search.fill(displayName)
      await expect(page.locator(SEL.resourceCard)).toHaveCount(1)
      await expect(page.locator(SEL.resourceCard).first().locator(SEL.resourceTitle)).toHaveText(displayName)
      await search.fill('')

      // Playground single-call select and chat candidate chip.
      await open(page, '/playground')
      const option = page.locator(`#pg-resource option[value="${id}"]`)
      await expect(option).toContainText(displayName)
      await page.locator('.toolbar .tabs button.tab').filter({ hasText: 'Chat' }).click()
      await expect(page.locator('.chip-toggle').filter({ hasText: displayName })).toBeVisible()

      // Admin resource grants select (owner identity has grants:manage).
      if (await canPermission(page, 'grants:manage')) {
        await open(page, '/admin')
        const grantsTab = page.locator(SEL.adminTabs).filter({ hasText: 'Resource grants' })
        await expect(grantsTab).toBeVisible()
        await grantsTab.click()
        await expect(page.locator(`#grant-resource option[value="${id}"]`)).toContainText(displayName)
      }

      // Topology node label and the detail chip that must agree with it.
      await open(page, '/topology')
      // The default "in use" scope only draws resources an existing task
      // touched; an earlier suite may have left such tasks behind, so select
      // the whole catalogue explicitly instead of relying on it being empty.
      const scopeTabs = page.locator('[data-group="scope"] button.tab')
      await expect(scopeTabs).toHaveCount(2)
      await scopeTabs.nth(1).click()
      await expect(scopeTabs.nth(1)).toHaveClass(/active/)
      const node = page.locator(`.topo-node[aria-label="${displayName}"]`)
      await expect(node).toBeVisible({ timeout: 20000 })
      await node.focus()
      await page.keyboard.press('Enter')
      await expect(page.locator('.topo-detail .tag-row .chip strong')).toHaveText(displayName)
    } finally {
      if (id) await apiCleanup(page, `/api/resources/${id}`)
    }
  })
})
