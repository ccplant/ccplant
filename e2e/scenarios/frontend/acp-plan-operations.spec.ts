import { expect, test } from '@playwright/test'

test('ACP plan operations replace and remove individual plans @acp-plan-operations', async ({ page }, testInfo) => {
  const sessionId = 'acp-plan-fixture'
  const notification = (update: object) => ({
    jsonrpc: '2.0',
    method: 'session/update',
    params: { sessionId, update },
  })
  const original = notification({
    sessionUpdate: 'plan_update',
    plan: { type: 'items', planId: 'primary', entries: [
      { content: 'Initial checklist entry', status: 'pending', priority: 'medium' },
    ] },
  })
  const independent = notification({
    sessionUpdate: 'plan_update',
    plan: { type: 'markdown', planId: 'secondary', content: '## Independent plan' },
  })
  const legacy = notification({
    sessionUpdate: 'plan',
    entries: [{ content: 'Legacy checklist entry', status: 'completed', priority: 'medium' }],
  })
  const replace = notification({
    sessionUpdate: 'plan_update',
    plan: { type: 'markdown', planId: 'primary', content: '## Revised primary plan' },
  })
  const remove = notification({ sessionUpdate: 'plan_removed', planId: 'secondary' })
  const unknown = notification({ sessionUpdate: 'plan_removed', planId: 'missing' })

  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'acp-plan-fixture', url: origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${sessionId}/session`, route => route.fulfill({
    json: { sessionId, status: 'running', negotiatedCapabilities: { protocolVersion: 1 } },
  }))

  let replay = false
  await page.route(`**/api/v1/${sessionId}/messages*`, route => route.fulfill({
    json: replay
      ? { messages: [original, independent, legacy, replace, remove, unknown], lastEventId: 6 }
      : { messages: [original, independent, legacy], lastEventId: 3 },
  }))

  let releaseEvents!: () => void
  const eventsReady = new Promise<void>(resolve => { releaseEvents = resolve })
  let opened = false
  await page.route(`**/api/v1/${sessionId}/sse*`, async route => {
    if (!opened) {
      opened = true
      await route.fulfill({ contentType: 'text/event-stream', body: ': connected\n\n' })
      return
    }
    await eventsReady
    const body = replay ? '' : [replace, remove, unknown]
      .map((event, index) => `id: ${index + 4}\ndata: ${JSON.stringify(event)}\n\n`)
      .join('')
    await route.fulfill({ contentType: 'text/event-stream', body })
  })

  await page.goto(`/sessions/${sessionId}`)
  await expect(page.getByText('Initial checklist entry')).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Independent plan' })).toBeVisible()
  await expect(page.getByRole('checkbox', { checked: true })).toBeVisible()
  releaseEvents()
  await expect(page.getByRole('heading', { name: 'Revised primary plan' })).toBeVisible()
  await expect(page.getByText('Initial checklist entry')).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Independent plan' })).toHaveCount(0)
  await expect(page.getByText('Legacy checklist entry')).toBeVisible()

  replay = true
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Revised primary plan' })).toBeVisible()
  await expect(page.getByText('Initial checklist entry')).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Independent plan' })).toHaveCount(0)
  await expect(page.getByText('Legacy checklist entry')).toBeVisible()
})
