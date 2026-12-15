import { test, expect } from '@playwright/test'
import {
  SEL, preparePage, open, afterWrite, unique, apiCleanup, canWrite,
} from '../helpers.js'

test.describe('journey: register a resource', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('create, probe, export and delete a resource from the console', async ({ page }) => {
    await open(page, '/registry')
    test.skip(!(await canWrite(page)), 'needs resources:write (owner identity)')

    const name = unique('e2e-ui-resource')
    let id = null
    try {
      await page.locator(SEL.toolbarPrimary).click()
      await expect(page.locator(SEL.drawerForm)).toBeVisible()
      await page.locator('#f-name').fill(name)
      await page.locator('#f-endpoint').fill('https://example.test/e2e')
      await page.locator('#f-version').fill('1.0.0')

      const created = await afterWrite(page, 'POST', '/api/resources', () =>
        page.locator(SEL.drawerSubmit).click())
      expect(created.status()).toBe(201)
      id = (await created.json())?.id
      expect(id).toBeTruthy()

      await expect(page.locator(SEL.drawer)).toHaveCount(0)
      const card = page.locator(SEL.resourceCard).filter({ hasText: name })
      await expect(card).toBeVisible()
      await expect(card.locator(SEL.resourceTitle)).toContainText(name)

      // Probe is the first .btn-ghost in .card-actions.
      const probed = await afterWrite(page, 'POST', `/api/resources/${id}/probe`, () =>
        card.locator(SEL.cardActions).first().click())
      expect(probed.status()).toBe(200)
      await expect(card.locator(SEL.stateDot)).toBeVisible()

      // The console has no export button; assert the same session can export.
      const exported = await page.request.get('/api/export/mcp')
      expect(exported.ok()).toBeTruthy()
      expect(Array.isArray((await exported.json()).servers)).toBe(true)

      // Delete is the third .btn-ghost; RegistryView asks via window.confirm.
      const removed = await afterWrite(page, 'DELETE', `/api/resources/${id}`, () =>
        card.locator(SEL.cardActions).nth(2).click())
      expect(removed.status()).toBe(204)
      await expect(card).toHaveCount(0)
      id = null
    } finally {
      if (id) await apiCleanup(page, `/api/resources/${id}`)
    }
  })

  test('the catalogue filter narrows the visible cards', async ({ page }) => {
    await open(page, '/registry')
    const search = page.locator('input[type=search]')
    await expect(search).toBeVisible()
    const before = await page.locator(SEL.resourceCard).count()
    await search.fill('e2e-this-matches-nothing')
    const after = await page.locator(SEL.resourceCard).count()
    expect(after).toBeLessThanOrEqual(before)
    if (after === 0) await expect(page.locator(SEL.empty)).toBeVisible()
    await search.fill('')
  })

  test('the drawer marks and focuses missing required fields before saving', async ({ page }) => {
    await open(page, '/registry')
    test.skip(!(await canWrite(page)), 'needs resources:write (owner identity)')

    let writes = 0
    page.on('request', (request) => {
      if (request.method() === 'POST' && request.url().includes('/api/resources')) writes += 1
    })

    await page.locator(SEL.toolbarPrimary).click()
    const form = page.locator(SEL.drawerForm)
    await expect(form).toBeVisible()

    // The provider and direct-key controls are conditional on the model mode.
    await form.getByRole('button', { name: 'OpenAI-compatible router', exact: true }).click()
    await form.getByRole('button', { name: 'Enter API key', exact: true }).click()

    await form.locator(SEL.drawerSubmit).click()
    await expect(form).toBeVisible()
    expect(writes).toBe(0)

    // Name is first in declaration order, so it receives focus.
    await expect(page.locator('#f-name')).toBeFocused()
    await expect(page.locator('#f-name')).toHaveAttribute('aria-invalid', 'true')
    await expect(page.locator('#f-name')).toHaveAttribute('aria-describedby', 'field-error-name')
    await expect(page.locator('#field-error-name')).toHaveText('This field is required')
    await expect(page.locator('#field-error-model-endpoint')).toHaveText('This field is required')
    await expect(page.locator('#field-error-model-api-key')).toHaveText('This field is required')
    await expect(form.locator('.validation-summary[role=alert]'))
      .toHaveText('Please fill in the required fields.')

    // Correcting a field clears its prompt while the others stay visible.
    await page.locator('#f-name').fill('e2e-ui-required')
    await expect(page.locator('#field-error-name')).toHaveCount(0)
    await expect(page.locator('#f-name')).not.toHaveAttribute('aria-invalid', 'true')
    await expect(page.locator('#field-error-model-endpoint')).toBeVisible()

    await page.locator('#k-endpoint').fill('https://example.test/v1')
    await expect(page.locator('#field-error-model-endpoint')).toHaveCount(0)
    await expect(page.locator('#field-error-model-api-key')).toBeVisible()

    // Switching auth mode drops the direct-key requirement and its error.
    await form.getByRole('button', { name: 'API key environment variable', exact: true }).click()
    await expect(page.locator('#field-error-model-api-key')).toHaveCount(0)
    await expect(form.locator('.validation-summary')).toHaveCount(0)

    // Switching back and saving with no key refuses locally and focuses the key.
    await form.getByRole('button', { name: 'Enter API key', exact: true }).click()
    await form.locator(SEL.drawerSubmit).click()
    await expect(page.locator('#field-error-model-api-key')).toHaveText('This field is required')
    await expect(page.locator('#k-api-key')).toBeFocused()
    expect(writes).toBe(0)

    await page.locator('#k-api-key').fill('sk-e2e-required')
    await expect(page.locator('#field-error-model-api-key')).toHaveCount(0)
    await expect(form.locator('.validation-summary')).toHaveCount(0)
    expect(writes).toBe(0)
  })

  test('a direct API key is saved, preserved and cleared from the console', async ({ page }) => {
    await open(page, '/registry')
    test.skip(!(await canWrite(page)), 'needs resources:write (owner identity)')

    const name = unique('e2e-ui-direct-key')
    const secret = `sk-e2e-ui-${Date.now()}`
    let id = null
    try {
      await page.locator(SEL.toolbarPrimary).click()
      const form = page.locator(SEL.drawerForm)
      await expect(form).toBeVisible()
      await page.locator('#f-name').fill(name)
      await page.locator('#f-endpoint').fill('https://example.test/v1')
      await form.getByRole('button', { name: 'OpenAI-compatible router', exact: true }).click()
      await form.getByRole('button', { name: 'Enter API key', exact: true }).click()
      await page.locator('#k-api-key').fill(secret)

      const created = await afterWrite(page, 'POST', '/api/resources', () =>
        form.locator(SEL.drawerSubmit).click())
      if (created.status() === 503) {
        // No AGENTHUB_ENCRYPTION_KEY on the instance: the save is refused, the
        // drawer stays open and the typed secret is not discarded.
        await expect(form).toBeVisible()
        await expect(page.locator('#k-api-key')).toHaveValue(secret)
        await expect(page.locator(SEL.errorLine)).toBeVisible()
        test.skip(true, 'set AGENTHUB_ENCRYPTION_KEY on the server to run the direct-key UI flow')
      }
      expect(created.status()).toBe(201)
      const createdBody = await created.json()
      id = createdBody?.id
      expect(id).toBeTruthy()
      expect(createdBody?.kind_config?.model?.api_key_configured).toBe(true)
      expect(JSON.stringify(createdBody)).not.toContain(secret)
      await expect(page.locator(SEL.drawer)).toHaveCount(0)

      const card = page.locator(SEL.resourceCard).filter({ hasText: name })
      await expect(card).toBeVisible()

      // Editing shows an empty password input with a saved-state placeholder.
      await card.locator(SEL.cardActions).nth(1).click()
      await expect(form).toBeVisible()
      await expect(page.locator('#k-api-key')).toHaveValue('')
      await expect(page.locator('#k-api-key')).toHaveAttribute('placeholder', 'Saved; leave blank to keep')
      await expect(form.getByRole('button', { name: 'Clear saved key', exact: true })).toBeVisible()

      // Leaving the key blank preserves it.
      const preserved = await afterWrite(page, 'PUT', `/api/resources/${id}`, () =>
        form.locator(SEL.drawerSubmit).click())
      expect(preserved.status()).toBe(200)
      const preservedBody = await preserved.json()
      expect(preservedBody?.kind_config?.model?.api_key_configured).toBe(true)
      expect(JSON.stringify(preservedBody)).not.toContain(secret)
      await expect(page.locator(SEL.drawer)).toHaveCount(0)

      // Clearing marks the pending removal and saves it.
      await card.locator(SEL.cardActions).nth(1).click()
      await expect(form).toBeVisible()
      await form.getByRole('button', { name: 'Clear saved key', exact: true }).click()
      await expect(form.getByText('The saved key will be removed on save.')).toBeVisible()
      await expect(page.locator('#k-api-key')).toHaveAttribute('placeholder', 'Paste API key')

      const cleared = await afterWrite(page, 'PUT', `/api/resources/${id}`, () =>
        form.locator(SEL.drawerSubmit).click())
      expect(cleared.status()).toBe(200)
      const clearedBody = await cleared.json()
      expect(clearedBody?.kind_config?.model?.api_key_configured).toBeFalsy()
      expect(JSON.stringify(clearedBody)).not.toContain(secret)
      await expect(page.locator(SEL.drawer)).toHaveCount(0)

      // With no saved key, the next edit starts in environment-variable mode.
      await card.locator(SEL.cardActions).nth(1).click()
      await expect(form).toBeVisible()
      await expect(page.locator('#k-keyenv')).toBeVisible()
      await expect(page.locator('#k-api-key')).toHaveCount(0)
      await expect(form.getByRole('button', { name: 'Clear saved key', exact: true })).toHaveCount(0)
    } finally {
      if (id) await apiCleanup(page, `/api/resources/${id}`)
    }
  })
})
