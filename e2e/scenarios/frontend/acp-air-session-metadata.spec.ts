import { expect, test, type Page } from '@playwright/test'

async function mockSession(page: Page, baseURL: string, id: string) {
  await page.context().addCookies([{ name: 'agentapi_token', value: id, url: baseURL }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${id}/sse*`, route => route.fulfill({
    contentType: 'text/event-stream', body: ': connected\n\n',
  }))
}

test('AIR file report remains associated with the conversation after reload @acp-air-file-changes', async ({ page, baseURL }) => {
  const id = 'air-file-changes-fixture'
  await mockSession(page, baseURL!, id)
  const sessionId = 'agent-session'
  await page.route(`**/api/v1/${id}/session`, route => route.fulfill({
    json: { sessionId, status: 'ready' },
  }))
  const update = (update: object) => ({ jsonrpc: '2.0', method: 'session/update', params: { sessionId, update } })
  const messages = [
    update({ sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'Update source files' } }),
    update({
      sessionUpdate: 'session_info_update',
      fileChanges: { version: 1, requestId: 'turn-1', status: 'reported', paths: ['src/one.go', 'src/two.go'], declaredComplete: false },
    }),
    update({ sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'Check the changes' } }),
    update({
      sessionUpdate: 'session_info_update',
      fileChanges: { version: 1, requestId: 'turn-2', status: 'unavailable', paths: [], reason: 'timeout' },
    }),
  ]
  await page.route(`**/api/v1/${id}/messages*`, route => route.fulfill({
    json: { messages, lastEventId: messages.length },
  }))
  const verify = async () => {
    const report = page.locator('details').filter({ hasText: 'ファイル変更レポート (2)' })
    await report.locator('summary').click()
    await expect(report.getByRole('listitem')).toHaveText(['src/one.go', 'src/two.go'])
    await expect(report).toContainText('一部の変更が含まれていない場合があります')
    const unavailable = page.locator('details').filter({ hasText: 'ファイル変更レポート (0)' })
    await unavailable.locator('summary').click()
    await expect(unavailable).toContainText('変更レポートを取得できませんでした')
  }

  await page.goto(`/sessions/${id}`)
  await verify()
  await page.reload()
  await verify()
})

test('AIR known models label available config choices and refresh on reload @acp-air-model-catalog', async ({ page, baseURL }) => {
  const id = 'air-model-catalog-fixture'
  await mockSession(page, baseURL!, id)
  let catalogName = 'Daily Model'
  let current = 'daily'
  const configOptions = () => [{
    id: 'model', type: 'select', category: 'model', currentValue: current,
    options: [
      { value: 'daily', _meta: { jetbrains: { air: { version: 1, reasoningEfforts: { values: ['low', 'high'] } } } } },
      { value: 'custom-unknown' },
    ],
  }]
  await page.route(`**/api/v1/${id}/session`, route => route.fulfill({
    json: {
      sessionId: 'agent-session', status: 'ready', model: current, configOptions: configOptions(),
      knownModels: [{ id: 'daily', name: catalogName }, { id: 'unavailable', name: 'Unavailable Model' }],
    },
  }))
  await page.route(`**/api/v1/${id}/messages*`, route => route.fulfill({
    json: { messages: [], lastEventId: 0 },
  }))
  await page.route(`**/api/v1/${id}/rpc`, route => {
    const { id, method, params } = route.request().postDataJSON()
    expect(method).toBe('session/set_config_option')
    expect(params).toEqual({ sessionId: 'agent-session', configId: 'model', value: 'custom-unknown' })
    current = params.value
    return route.fulfill({ json: { jsonrpc: '2.0', id, result: { configOptions: configOptions() } } })
  })

  const openSettings = async () => {
    await page.getByRole('button', { name: 'その他の操作' }).click()
    await page.getByRole('button', { name: 'セッション情報', exact: true }).click()
  }
  const models = page.getByRole('combobox', { name: 'Switch Model' })
  await page.goto(`/sessions/${id}`)
  await openSettings()
  await expect(models.getByRole('option')).toHaveText(['Daily Model', 'custom-unknown'])
  await expect(models).toHaveValue('daily')
  await expect(page.getByText('推論レベル: low, high')).toBeVisible()
  await models.selectOption({ label: 'custom-unknown' })
  await page.getByRole('button', { name: 'Apply', exact: true }).click()
  await expect.poll(() => current).toBe('custom-unknown')

  catalogName = 'Updated Daily Model'
  await page.reload()
  await openSettings()
  await expect(models.getByRole('option')).toHaveText(['Updated Daily Model', 'custom-unknown'])
  await expect(models).toHaveValue('custom-unknown')
})
