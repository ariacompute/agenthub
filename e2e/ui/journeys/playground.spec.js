import { test, expect } from '@playwright/test'
import { preparePage, open, canWrite, ensureSendableResource } from '../helpers.js'
import { startModelStub } from '../../lib/model-stub.js'

test.describe('journey: playground trial run', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('run a task against a resource and read the result', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs tasks:write (owner identity)')

    // The select lists discoverable records only, and a .env.example deployment
    // starts with an empty catalogue, so make sure one can be run.
    const resource = await ensureSendableResource(page)
    if (!resource) test.skip(true, 'no discoverable resource to run against')

    try {
      await open(page, '/playground')
      const select = page.locator('#pg-resource')
      await expect(select).toBeVisible()
      await select.selectOption(resource.id)
      await page.locator('#pg-text').fill('e2e playground trial run')
      await expect(page.locator('#pg-text')).toHaveValue('e2e playground trial run')

      const run = page.locator('.drawer-actions button.btn-primary[type=submit]')
      await expect(run).toBeEnabled()
      await run.click()

      const result = page.locator('.card.result[aria-live="polite"]')
      await expect(result).toBeVisible({ timeout: 30000 })
      await expect(result.locator('.result-head .chip')).toBeVisible()
      await expect(result.locator('.result-text.mono')).toBeVisible()

      // When an adapter parks on an approval prompt, the resume form appears.
      const resume = result.locator('.resume')
      if (await resume.count()) {
        await resume.locator('textarea.mono').fill('approved')
        await afterResume(page, resume)
      }
    } finally {
      await resource.cleanup()
    }
  })

  test('an attachment travels with the run', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs tasks:write (owner identity)')

    const stub = await startModelStub()
    const id = `e2e-ui-attachment-${Date.now()}`
    await page.request.post('/api/resources', {
      data: {
        id,
        kind: 'model',
        name: id,
        version: '1.0.0',
        health: 'healthy',
        status: 'approved',
        visibility: 'public',
        namespace: 'default',
        kind_config: {
          model: {
            provider_mode: 'openai_compatible',
            endpoint: stub.endpoint,
            model_id: 'e2e-attachment',
            timeout_ms: 10000,
          },
        },
      },
    })
    try {
      await open(page, '/playground')
      const select = page.locator('#pg-resource')
      await expect(select).toBeVisible()
      await select.selectOption(id)
      await page.locator('#pg-text').fill('summarize the attachment')

      const picker = page.locator('.card.build .attachments')
      const fileInput = picker.locator('input[type=file]')
      await fileInput.setInputFiles({
        name: 'notes.txt',
        mimeType: 'text/plain',
        buffer: Buffer.from('e2e attachment body'),
      })
      const item = picker.locator('.attachment-item')
      await expect(item).toHaveCount(1)
      await expect(item).toContainText('notes.txt')

      // Removing an attachment leaves the picker empty; pick it again to send.
      await item.locator('button.attach-remove').click()
      await expect(item).toHaveCount(0)
      await fileInput.setInputFiles({
        name: 'notes.txt',
        mimeType: 'text/plain',
        buffer: Buffer.from('e2e attachment body'),
      })
      await expect(picker.locator('.attachment-item')).toHaveCount(1)

      const run = page.locator('.drawer-actions button.btn-primary[type=submit]')
      await expect(run).toBeEnabled()
      await run.click()

      const resultText = page.locator('.card.result[aria-live="polite"] .result-text.mono')
      await expect(resultText).toBeVisible({ timeout: 30000 })
      await expect(resultText).toHaveText(stub.answer, { timeout: 30000 })

      // The model received the multipart content array with the attachment body.
      expect(Array.isArray(stub.calls[0].prompt)).toBe(true)
      const sent = stub.calls[0].prompt.map((part) => part.text || '').join('\n')
      expect(sent).toContain('e2e attachment body')
    } finally {
      await page.request.delete(`/api/resources/${id}`).catch(() => {})
      await stub.close()
    }
  })

  test('a reasoning model shows only its final reply', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs tasks:write (owner identity)')

    const stub = await startModelStub()
    const id = `e2e-ui-reasoner-${Date.now()}`
    await page.request.post('/api/resources', {
      data: {
        id,
        kind: 'model',
        name: id,
        version: '1.0.0',
        health: 'healthy',
        status: 'approved',
        visibility: 'public',
        namespace: 'default',
        kind_config: {
          model: {
            provider_mode: 'openai_compatible',
            endpoint: stub.endpoint,
            model_id: 'e2e-reasoner',
            timeout_ms: 10000,
          },
        },
      },
    })
    try {
      await open(page, '/playground')
      const select = page.locator('#pg-resource')
      await expect(select).toBeVisible()
      await select.selectOption(id)
      await page.locator('#pg-text').fill('hello')

      const run = page.locator('.drawer-actions button.btn-primary[type=submit]')
      await expect(run).toBeEnabled()
      await run.click()

      const resultText = page.locator('.card.result[aria-live="polite"] .result-text.mono')
      await expect(resultText).toBeVisible({ timeout: 30000 })
      await expect(resultText).toHaveText(stub.answer, { timeout: 30000 })
      await expect(resultText).not.toContainText(stub.reasoning)

      // The streamed chunks share one artifactId, so the console must fold them
      // into a single model.stream artifact instead of listing one entry per
      // chunk. The run also carries a model.completion metadata artifact.
      const streamArtifacts = page.locator('.card.result .artifacts details')
        .filter({ hasText: 'model.stream' })
      await expect(streamArtifacts).toHaveCount(1)
      await expect(streamArtifacts.locator('pre')).toHaveText(stub.answer)
    } finally {
      await page.request.delete(`/api/resources/${id}`).catch(() => {})
      await stub.close()
    }
  })
})

async function afterResume(page, resume) {
  const pending = page.waitForResponse(
    (response) => response.request().method() === 'POST' && response.url().includes('/a2a'),
    { timeout: 20000 },
  )
  await resume.locator('button.btn').click()
  const response = await pending
  expect(response.status()).toBe(200)
}
