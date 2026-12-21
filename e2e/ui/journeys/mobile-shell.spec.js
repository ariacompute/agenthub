import { test, expect } from '@playwright/test'
import { SEL, preparePage, forwardedHeaders, stubRuntimeHealth } from '../helpers.js'

// Structural selectors are frozen to English rather than data-testid, matching
// the rest of the journeys. Every assertion here is phrased around the phone
// viewport: no sideways scrolling, a reachable drawer, and a real tap target.
test.describe('journey: mobile shell', () => {
  test.describe('anonymous', () => {
    // Start logged out like login.spec.js so the phone login screen is real.
    test.use({ storageState: { cookies: [], origins: [] }, extraHTTPHeaders: forwardedHeaders })

    test.beforeEach(async ({ page }) => {
      await preparePage(page)
    })

    test('login and registration fit a phone viewport', async ({ page }) => {
      await page.goto('/login')
      await expect(page.locator(SEL.loginCard)).toBeVisible()
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)

      await page.locator(SEL.loginSwitch).click()
      await expect(page.locator(SEL.loginName)).toBeVisible()
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    })
  })

  test.describe('signed in', () => {
    test.beforeEach(async ({ page }) => {
      await preparePage(page)
    })

    test('the drawer opens, navigates and closes itself', async ({ page }) => {
      await page.goto('/registry')
      await expect(page.locator(SEL.shell)).toBeVisible({ timeout: 20000 })

      const toggle = page.locator(SEL.menuToggle)
      await expect(toggle).toBeVisible()
      await expect(page.locator(SEL.sidebar)).toBeHidden()
      await expect(toggle).toHaveAttribute('aria-expanded', 'false')

      await toggle.click()
      const drawer = page.locator(SEL.mobileDrawer)
      await expect(drawer).toBeVisible()
      await expect(drawer.getByRole('link', { name: 'Registry' })).toBeVisible()
      await expect(drawer.getByRole('link', { name: 'Docs' })).toBeVisible()
      await expect(toggle).toHaveAttribute('aria-expanded', 'true')

      await drawer.getByRole('link', { name: 'Docs' }).click()
      await expect(page).toHaveURL(/\/docs/)
      await expect(drawer).toBeHidden()
    })

    test('backdrop click and Escape both dismiss the drawer', async ({ page }) => {
      await page.goto('/registry')
      await expect(page.locator(SEL.shell)).toBeVisible({ timeout: 20000 })
      await page.locator(SEL.menuToggle).click()
      await expect(page.locator(SEL.mobileDrawer)).toBeVisible()

      await page.keyboard.press('Escape')
      await expect(page.locator(SEL.mobileDrawer)).toBeHidden()

      await page.locator(SEL.menuToggle).click()
      await expect(page.locator(SEL.mobileDrawer)).toBeVisible()
      // Pixel 7 is 412px wide; the drawer stops at 320px, so x=400 is backdrop.
      await page.mouse.click(400, 300)
      await expect(page.locator(SEL.mobileDrawer)).toBeHidden()
    })

    test('the drawer keeps the full runtime version label visible', async ({ page }) => {
      await stubRuntimeHealth(page)
      await page.goto('/registry')
      await expect(page.locator(SEL.shell)).toBeVisible({ timeout: 20000 })

      await page.locator(SEL.menuToggle).click()
      const label = page.locator(`${SEL.mobileDrawer} .mobile-nav-foot .sidebar-build`)
      await expect(label).toBeVisible()
      await expect(label).toHaveText('v1.26.0@4596377 · agent 1.20.0 · dsh 0.2.2-rc.2')

      const metrics = await label.evaluate((el) => {
        const style = getComputedStyle(el)
        return {
          display: style.display,
          whiteSpace: style.whiteSpace,
          width: el.getBoundingClientRect().width,
          scrollWidth: el.scrollWidth,
          clientWidth: el.clientWidth,
        }
      })
      expect(metrics.display).not.toBe('none')
      expect(metrics.width).toBeGreaterThan(0)
      expect(metrics.whiteSpace).not.toBe('nowrap')
      expect(metrics.scrollWidth).toBeLessThanOrEqual(metrics.clientWidth + 1)
    })

    test('the topbar and registry do not overflow the viewport', async ({ page }) => {
      await page.goto('/registry')
      await expect(page.locator(SEL.shell)).toBeVisible({ timeout: 20000 })
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)

      const box = await page.locator(SEL.menuToggle).boundingBox()
      expect(box).not.toBeNull()
      expect(box.width).toBeGreaterThanOrEqual(44)
      expect(box.height).toBeGreaterThanOrEqual(44)
    })
  })
})
