import { test, expect } from '@playwright/test'
import { preparePage, open, canWrite, ensureSendableResource, SEL } from '../helpers.js'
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

  test('a streaming error frame is visible instead of the empty result card', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs tasks:write (owner identity)')
    const resource = await ensureSendableResource(page)
    if (!resource) test.skip(true, 'no discoverable resource to run against')

    try {
      await open(page, '/playground')
      await page.locator('#pg-resource').selectOption(resource.id)
      await page.locator('#pg-text').fill('stream error frame')
      await page.route('**/a2a', async (route) => {
        await route.fulfill({
          status: 200,
          contentType: 'text/event-stream',
          body: 'event: error\ndata: {"error":{"code":-32602,"message":"file_too_large","data":{"code":"file_too_large"}}}\n\n',
        })
      })

      await page.locator('.drawer-actions button.btn-primary[type=submit]').click()
      await expect(page.locator(SEL.errorLine)).toBeVisible({ timeout: 15000 })
      await expect(page.locator(SEL.errorLine)).toContainText('The file is too large')
      await expect(page.locator('.card.result[aria-live="polite"]')).not.toContainText('Nothing has run yet.')
    } finally {
      await page.unroute('**/a2a')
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

  test('uploading an attachment uses the shared file store or reports it disabled', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs tasks:write (owner identity)')

    const stub = await startModelStub()
    const id = `e2e-ui-upload-${Date.now()}`
    const content = 'uploaded attachment body'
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
            model_id: 'e2e-upload',
            timeout_ms: 10000,
          },
        },
      },
    })
    let uploadedId = ''
    try {
      await open(page, '/playground')
      const select = page.locator('#pg-resource')
      await expect(select).toBeVisible()
      await select.selectOption(id)
      await page.locator('#pg-text').fill('summarize the uploaded attachment')

      const picker = page.locator('.card.build .attachments')
      const fileInput = picker.locator('input[type=file]')
      await fileInput.setInputFiles({
        name: 'upload.txt',
        mimeType: 'text/plain',
        buffer: Buffer.from(content),
      })
      const item = picker.locator('.attachment-item')
      await expect(item).toHaveCount(1)

      const uploadResponse = page.waitForResponse(
        (response) => response.request().method() === 'POST' && response.url().endsWith('/api/files'),
        { timeout: 15000 },
      )
      await picker.locator('.attachment-actions button.btn-ghost').click()
      const upload = await uploadResponse
      const uploadBody = await upload.json().catch(() => ({}))
      if (upload.status() === 201 && uploadBody.id) {
        uploadedId = uploadBody.id
        // The inline item becomes a shared-file URI item before sending.
        await expect(item.locator('.chip')).toBeVisible()
        await expect(item).toContainText('upload.txt')
        await expect(item.locator('a')).toContainText(uploadedId)

        const run = page.locator('.drawer-actions button.btn-primary[type=submit]')
        await expect(run).toBeEnabled()
        await run.click()
        const resultText = page.locator('.card.result[aria-live="polite"] .result-text.mono')
        await expect(resultText).toBeVisible({ timeout: 30000 })
        await expect(resultText).toHaveText(stub.answer, { timeout: 30000 })

        expect(Array.isArray(stub.calls[0].prompt)).toBe(true)
        const sent = stub.calls[0].prompt.map((part) => part.text || '').join('\n')
        expect(sent).toContain(content)
      } else {
        // A disabled store surfaces its localised code and leaves the inline item.
        const error = picker.locator('.attachment-error')
        await expect(error).toBeVisible({ timeout: 15000 })
        await expect(error).not.toBeEmpty()
        await expect(item).toHaveCount(1)
        await expect(item.locator('.chip')).toHaveCount(0)
        await item.locator('button.attach-remove').click()
        await expect(item).toHaveCount(0)
      }
    } finally {
      if (uploadedId) await page.request.delete(`/api/files/${uploadedId}`).catch(() => {})
      await page.request.delete(`/api/resources/${id}`).catch(() => {})
      await stub.close()
    }
  })

  test('an attachment travels in chat mode and clears after sending', async ({ page }) => {
    test.skip(!(await canWrite(page)), 'needs tasks:write (owner identity)')

    const stub = await startModelStub()
    const id = `e2e-ui-chat-attachment-${Date.now()}`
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
            model_id: 'e2e-chat-attachment',
            timeout_ms: 10000,
          },
        },
      },
    })
    try {
      await open(page, '/playground')
      await page.locator('.toolbar .tabs').first().locator('button.tab').nth(1).click()
      const cast = page.locator('.card.cast')
      const participant = cast.locator('.chip-toggle').filter({ hasText: id })
      await expect(participant).toBeVisible()
      await participant.click()

      const picker = cast.locator('.attachments')
      await picker.locator('input[type=file]').setInputFiles({
        name: 'chat-notes.txt',
        mimeType: 'text/plain',
        buffer: Buffer.from('e2e chat attachment body'),
      })
      const item = picker.locator('.attachment-item')
      await expect(item).toHaveCount(1)

      await cast.locator('.composer textarea').fill('summarize the chat attachment')
      await cast.locator('.composer button.btn-primary').click()

      const bubbleText = page.locator('.card.transcript .bubble-text')
      await expect(bubbleText).toBeVisible({ timeout: 30000 })
      await expect(bubbleText).toHaveText(stub.answer, { timeout: 30000 })
      expect(Array.isArray(stub.calls[0].prompt)).toBe(true)
      const sent = stub.calls[0].prompt.map((part) => part.text || '').join('\n')
      expect(sent).toContain('e2e chat attachment body')
      // The picker resets after sending so the next turn does not resend it.
      await expect(item).toHaveCount(0)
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
