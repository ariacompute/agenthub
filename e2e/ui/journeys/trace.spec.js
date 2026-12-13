import { test, expect } from '@playwright/test'
import { preparePage, open, seedTask, ensureSendableResource } from '../helpers.js'

test.describe('journey: task trace', () => {
  test.beforeEach(async ({ page }) => {
    await preparePage(page)
  })

  test('select a task, inspect its timeline and filter by state', async ({ page }) => {
    // A .env.example deployment has AGENTHUB_SEED_DEMO off, so the fixture
    // provides an offline model to run the task against.
    const resource = await ensureSendableResource(page)
    if (!resource) test.skip(true, 'no resource available to create a task')

    try {
      // Seed before the screen mounts: TaskTraceView reads the list on mount,
      // so the new row is already there without a reload.
      const taskId = await seedTask(page, resource.id)
      if (!taskId) test.skip(true, 'could not create a task to trace')

      await open(page, '/trace')
      const rows = page.locator('.task-list button.task-row')
      await expect(rows.first()).toBeVisible({ timeout: 20000 })

      await rows.first().click()
      // TaskTraceView renders the selection straight into the timeline pane:
      // there is no .detail wrapper, so the selected row and its nodes are the
      // visible result of the click. Spans are fetched for the selected task.
      await expect(page.locator('.task-row.selected')).toBeVisible()
      await expect(page.locator('.timeline')).toBeVisible()
      await expect(page.locator('.timeline .tl-node').first()).toBeVisible()

      const filter = page.locator('.toolbar select')
      await expect(filter).toBeVisible()
      await filter.selectOption('completed')
      await expect(filter).toHaveValue('completed')
    } finally {
      await resource.cleanup()
    }
  })
})
