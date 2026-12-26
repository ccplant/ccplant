import { expect, test } from '@playwright/test'

test('an ACP request made away from chat can be reopened and answered @acp-pending-permission', async ({ page }, testInfo) => {
  const sessionId = 'acp-pending-permission-fixture'
  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  const permission = {
    jsonrpc: '2.0',
    id: 42,
    method: 'session/request_permission',
    params: {
      sessionId,
      toolCall: { toolCallId: 'tool-42', title: '公開先を確認して操作を許可' },
      options: [{ optionId: 'allow-once', name: '今回だけ許可' }],
    },
  }
  let pending = [permission]
  const replies: unknown[] = []

  await page.setViewportSize({ width: 390, height: 760 })
  await page.context().addCookies([{ name: 'agentapi_token', value: sessionId, url: origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${sessionId}/session`, route => route.fulfill({
    json: { sessionId, status: 'running', negotiatedCapabilities: { protocolVersion: 1 } },
  }))
  await page.route(`**/api/v1/${sessionId}/messages*`, route => route.fulfill({ json: { messages: [], lastEventId: 0 } }))
  await page.route(`**/api/v1/${sessionId}/sse*`, route => route.fulfill({
    contentType: 'text/event-stream',
    body: `event: acp_permission\ndata: ${JSON.stringify({
      jsonrpc: '2.0', method: '_ccplant/permission_state', params: pending,
    })}\n\n`,
  }))
  await page.route(`**/api/v1/${sessionId}/rpc`, route => {
    replies.push(route.request().postDataJSON())
    if (replies.length === 1) return route.fulfill({ status: 503, json: { message: 'Retry' } })
    pending = []
    return route.fulfill({ json: { ok: true } })
  })

  await page.goto(`/sessions/${sessionId}`)
  const card = page.getByRole('region', { name: 'エージェントからの承認依頼' })
  const toggle = card.getByRole('button', { name: 'エージェントからの承認依頼' })
  const choice = card.getByRole('radio', { name: '今回だけ許可' })
  await expect(card.getByText(permission.params.toolCall.title)).toBeVisible({ timeout: 15_000 })
  await toggle.click()
  await expect(choice).toBeHidden()
  await toggle.click()
  await expect(choice).toBeVisible()
  await page.reload()
  await expect(choice).toBeVisible({ timeout: 15_000 })
  await choice.check()
  const submit = card.getByRole('button', { name: '回答を送信' })
  await submit.click()
  await expect(card.getByRole('alert')).toBeVisible()
  await expect(choice).toBeChecked()
  await submit.click()
  await expect(card).toHaveCount(0)
  expect(replies).toHaveLength(2)
  expect(replies[1]).toEqual({
    jsonrpc: '2.0', id: 42, result: { outcome: { outcome: 'selected', optionId: 'allow-once' } },
  })
  const restoredStream = page.waitForResponse(response => response.url().includes(`/${sessionId}/sse`))
  await page.reload()
  await restoredStream
  await expect(page.locator('textarea').first()).toBeVisible()
  await expect(card).toHaveCount(0)
})
