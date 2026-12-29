import { test, expect } from '@playwright/test'
import { SEL, preparePage, open, unique, apiCleanup, canWrite } from '../helpers.js'

test.describe('journey: duplicate display names stay distinguishable', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('registry cards and topology keep the raw key when display_name repeats', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs resources:write (owner identity)')

    const displayName = unique('E2E Shared Label')
    const rawNames = [unique('e2e-dup-a'), unique('e2e-dup-b')]
    const created = []
    try {
      for (const name of rawNames) {
        const res = await page.request.post('/api/resources', {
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
        expect(res.status()).toBe(201)
        created.push((await res.json()).id)
      }

      await open(page, '/registry')
      const search = page.locator('input[type=search]')
      await search.fill(displayName)
      const cards = page.locator(SEL.resourceCard)
      await expect(cards).toHaveCount(2)
      for (const card of await cards.all()) {
        await expect(card.locator(SEL.resourceTitle)).toHaveText(displayName)
      }
      const keys = await cards.evaluateAll((nodes) => nodes.map((n) => n.getAttribute('data-resource-key')))
      expect(keys.sort()).toEqual([...rawNames].sort())
      const keyLines = await cards.locator('.resource-key').allTextContents()
      expect(keyLines.sort()).toEqual([...rawNames].sort())
      const bodies = await cards.allTextContents()
      expect(new Set(bodies).size).toBe(2)
      await search.fill('')

      // Topology nodes carry the same raw key as metadata while showing the
      // canonical display name as their accessible label.
      await open(page, '/topology')
      // The default "in use" scope only draws resources an existing task
      // touched; an earlier suite may have left such tasks behind, so select
      // the whole catalogue explicitly instead of relying on it being empty.
      const scopeTabs = page.locator('[data-group="scope"] button.tab')
      await expect(scopeTabs).toHaveCount(2)
      await scopeTabs.nth(1).click()
      await expect(scopeTabs.nth(1)).toHaveClass(/active/)
      for (const raw of rawNames) {
        await expect(page.locator(`.topo-node[data-raw-name="${raw}"]`)).toBeVisible({ timeout: 20000 })
      }
      await page.locator(`.topo-node[data-raw-name="${rawNames[0]}"]`).focus()
      await page.keyboard.press('Enter')
      await expect(page.locator('.topo-detail .tag-row .chip[data-raw-name]')).toHaveAttribute(
        'data-raw-name', rawNames[0],
      )
    } finally {
      for (const id of created) await apiCleanup(page, `/api/resources/${id}`)
    }
  })
})
