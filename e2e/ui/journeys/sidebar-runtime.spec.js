import { test, expect } from '@playwright/test'
import { SEL, preparePage, open, stubRuntimeHealth } from '../helpers.js'

test.describe('journey: runtime versions in the sidebar', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('companion versions are readable at the default sidebar width', async ({ page }) => {
    await stubRuntimeHealth(page)
    await open(page, '/registry')

    const components = page.locator(`${SEL.sidebar} .sidebar-build-components`)
    await expect(components).toBeVisible()
    await expect(components).toHaveText('agent 1.20.0 · dsh 0.2.2-rc.2')

    const metrics = await components.evaluate((el) => {
      const style = getComputedStyle(el)
      return {
        scrollWidth: el.scrollWidth,
        clientWidth: el.clientWidth,
        whiteSpace: style.whiteSpace,
        box: el.getBoundingClientRect().toJSON(),
        parent: el.parentElement.getBoundingClientRect().toJSON(),
      }
    })
    expect(metrics.whiteSpace).not.toBe('nowrap')
    expect(metrics.scrollWidth).toBeLessThanOrEqual(metrics.clientWidth + 1)
    expect(metrics.box.left).toBeGreaterThanOrEqual(metrics.parent.left - 1)
    expect(metrics.box.right).toBeLessThanOrEqual(metrics.parent.right + 1)
  })

  test('a stale runtime version cache is marked in the sidebar', async ({ page }) => {
    await stubRuntimeHealth(page, {
      runtimeVersions: {
        updatedAt: '2026-12-21T12:00:00Z',
        stale: true,
        mixed: false,
        targets: {},
      },
    })
    await open(page, '/registry')

    const components = page.locator(`${SEL.sidebar} .sidebar-build-components`)
    await expect(components).toBeVisible()
    await expect(components).toContainText('stale')
    await expect(components).toHaveClass(/is-stale/)
  })
})
