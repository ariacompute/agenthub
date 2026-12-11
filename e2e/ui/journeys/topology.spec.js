import { test, expect } from '@playwright/test'
import { preparePage, open } from '../helpers.js'

test.describe('journey: topology', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('every kind gets a column, a node opens its detail and the legend explains the edges', async ({ page }) => {
    await open(page, '/topology')

    // One column per resource kind, in the order the console knows them. The
    // columns are drawn from KINDS, not from the catalogue, so they exist even
    // when one kind has nothing registered.
    const stage = page.locator('.topo-stage')
    await expect(stage).toBeVisible()
    await expect(page.locator('.topo-svg .topo-column-title')).toHaveCount(6)

    // The view loads the whole catalogue on mount: a node or the empty state is
    // what says the load finished.
    await expect(page.locator('.topo-node, .topo-empty').first()).toBeVisible({ timeout: 20000 })
    const nodes = page.locator('.topo-node')
    if (!(await nodes.count())) test.skip(true, 'the catalogue is empty: nothing to draw')

    // The selection is shared with the registry and the playground, so the node
    // and the detail card have to agree on it.
    await nodes.first().click()
    await expect(nodes.first()).toHaveClass(/selected/)
    await expect(page.locator('.topo-detail .tag-row')).toBeVisible()
    await expect(page.locator('.topo-detail .tag-row .chip').first()).not.toBeEmpty()

    // The legend explains flow, binding and a failed hop, whether or not any
    // task has run yet.
    await expect(stage.locator('.legend .legend-item')).toHaveCount(3)

    // The scope switch pulls the whole catalogue in without losing the selection.
    const scopeTabs = page.locator('[data-group="scope"] button.tab')
    await expect(scopeTabs).toHaveCount(2)
    await scopeTabs.nth(1).click()
    await expect(scopeTabs.nth(1)).toHaveClass(/active/)
    await expect(page.locator('.topo-node.selected')).toHaveCount(1)

    // The window switch is display only: it stops the ten-task cut.
    const windowTabs = page.locator('[data-group="window"] button.tab')
    await expect(windowTabs).toHaveCount(2)
    await windowTabs.nth(1).click()
    await expect(windowTabs.nth(1)).toHaveClass(/active/)
    await expect(page.locator('.topo-node.selected')).toHaveCount(1)

    // The spatial mode either mounts a canvas or says why it fell back to 2D.
    await page.locator('[data-group="mode"] button.tab').nth(1).click()
    await expect(page.locator('.topo-canvas, .topo-note').first()).toBeVisible()
  })
})
