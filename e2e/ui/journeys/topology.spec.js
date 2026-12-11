import { test, expect } from '@playwright/test'
import { preparePage, open, afterWrite } from '../helpers.js'

test.describe('journey: topology', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('draws the catalogue, opens a node and survives the 2D <-> 3D round trip', async ({ page }) => {
    await open(page, '/topology')

    const stage = page.locator('.topo-stage')
    await expect(stage).toBeVisible()

    // The screen reads the whole catalogue on mount; an empty catalogue is the
    // only case where there is genuinely nothing to draw.
    const listing = await page.request.get('/api/resources')
    const catalogue = (await listing.json())?.resources ?? []
    if (!catalogue.length) test.skip(true, 'the catalogue is empty: nothing to draw')

    await expect(page.locator('.topo-node, .topo-empty').first()).toBeVisible({ timeout: 20000 })

    // "in use" is the default and is empty until a task names a resource. The
    // whole catalogue is always drawable, so the rest of the journey does not
    // depend on what ran on this instance before.
    const scopeTabs = page.locator('[data-group="scope"] button.tab')
    await expect(scopeTabs).toHaveCount(2)
    if (!(await page.locator('.topo-node').count())) {
      await scopeTabs.nth(1).click()
      await expect(scopeTabs.nth(1)).toHaveClass(/active/)
      await expect(page.locator('.topo-node').first()).toBeVisible({ timeout: 20000 })
    }

    // Six columns come from KINDS, not from the catalogue, and their counts are
    // a partition of the nodes: a node that fell out of a lane would show here.
    await expect(page.locator('.topo-svg .topo-column-title')).toHaveCount(6)
    const nodes = page.locator('.topo-node')
    const drawn = await nodes.count()
    expect(drawn).toBeGreaterThan(0)
    const columnCounts = (await page.locator('.topo-column-count').allTextContents()).map(Number)
    expect(columnCounts.reduce((sum, count) => sum + count, 0)).toBe(drawn)

    // Every node is a keyboard-reachable button labelled with its name, and the
    // selection is shared with the registry and the playground.
    const label = await nodes.first().getAttribute('aria-label')
    await nodes.first().focus()
    await page.keyboard.press('Enter')
    await expect(nodes.first()).toHaveClass(/selected/)
    const detail = page.locator('.topo-detail')
    await expect(detail).toBeVisible()
    await expect(detail.locator('.tag-row .chip strong')).toHaveText(label)
    // kind, health, usage, endpoint, capabilities, updatedAt
    await expect(detail.locator('.topo-facts > div')).toHaveCount(6)

    // The legend explains flow, binding and a failed hop whether or not a task
    // has run yet.
    await expect(stage.locator('.legend .legend-item')).toHaveCount(3)

    // Refresh re-reads the catalogue and the task window instead of redrawing
    // whatever the last poll happened to hold.
    const reread = await afterWrite(page, 'GET', '/api/tasks', () =>
      page.locator('.toolbar button.btn-ghost').click())
    expect(reread.status()).toBe(200)

    // The window switch is display only: it stops the ten-task cut but keeps the
    // selection.
    const windowTabs = page.locator('[data-group="window"] button.tab')
    await expect(windowTabs).toHaveCount(2)
    await windowTabs.nth(1).click()
    await expect(windowTabs.nth(1)).toHaveClass(/active/)
    await expect(page.locator('.topo-node.selected')).toHaveCount(1)

    // The spatial mode either mounts a canvas or says why it fell back to 2D.
    const modeTabs = page.locator('[data-group="mode"] button.tab')
    await modeTabs.nth(1).click()
    const canvas = page.locator('.topo-canvas')
    await expect(page.locator('.topo-canvas, .topo-note').first()).toBeVisible()
    if (await canvas.count()) {
      // Arrow keys rotate, a drag rotates, and reset returns to the default
      // camera; none of them may lose the selection.
      await canvas.focus()
      for (const key of ['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown']) {
        await page.keyboard.press(key)
      }
      const box = await canvas.boundingBox()
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
      await page.mouse.down()
      await page.mouse.move(box.x + box.width / 2 + 40, box.y + box.height / 2 + 18, { steps: 4 })
      await page.mouse.up()
      await expect(page.locator('.topo-canvas-bar .muted')).toBeVisible()
      await page.locator('.topo-canvas-bar button.btn').click()
      // The SVG is gone in 3D; the keyboard list is what still shows the
      // selection, and the detail card must agree with it.
      await expect(page.locator('.topo-list .node.selected')).toHaveCount(1)
      await expect(detail).toBeVisible()
    }

    // Back to 2D: the scene is disposed, the SVG returns and the selection is
    // still the same one.
    await modeTabs.nth(0).click()
    await expect(page.locator('.topo-svg')).toBeVisible()
    await expect(page.locator('.topo-node.selected')).toHaveCount(1)
  })
})
