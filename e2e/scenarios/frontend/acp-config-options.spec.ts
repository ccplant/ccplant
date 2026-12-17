import { expect, test } from '@playwright/test'

test('ACP config options send tagged booleans and show recommendations across reload @acp-config-options', async ({ page, baseURL }) => {
  const sessionId = 'acp-config-options-fixture'
  const acpSessionId = 'agent-session'
  const notifications = [{ jsonrpc: '2.0', method: 'session/update', params: {
    sessionId: acpSessionId,
    update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Configuration ready' } },
  } }]
  let enabled = true
  let model = 'daily'
  let rejectChange = false
  const configOptions = () => [
    {
      id: 'feature', type: 'boolean', name: 'Feature switch',
      currentValue: enabled, default: true,
      _meta: { jetbrains: { air: { recommendedValue: false } } },
    },
    {
      id: 'model', category: 'model', type: 'select',
      currentValue: model, default: 'daily',
      options: [{ value: 'daily', name: 'Daily' }, { value: 'fast', name: 'Fast' }],
      _meta: { jetbrains: { air: { recommendedValue: 'fast' } } },
    },
    {
      id: 'effort', category: 'effort', type: 'select', currentValue: 'low',
      options: [{ value: 'low', name: 'Low' }],
      _meta: { jetbrains: { air: { recommendedValue: 'unknown' } } },
    },
  ]

  await page.context().addCookies([{ name: 'agentapi_token', value: sessionId, url: baseURL! }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${sessionId}/session`, route => route.fulfill({
    json: { sessionId: acpSessionId, status: 'running', configOptions: configOptions() },
  }))
  await page.route(`**/api/v1/${sessionId}/messages*`, route => route.fulfill({
    json: { messages: notifications, lastEventId: notifications.length },
  }))
  await page.route(`**/api/v1/${sessionId}/sse*`, route => route.fulfill({
    contentType: 'text/event-stream', body: ': connected\n\n',
  }))
  await page.route(`**/api/v1/${sessionId}/rpc`, async route => {
    const { id, method, params } = route.request().postDataJSON()
    expect(method).toBe('session/set_config_option')
    if (rejectChange) {
      return route.fulfill({ json: { jsonrpc: '2.0', id, error: { code: -32602, message: 'Option rejected' } } })
    }
    if (params.configId === 'feature') {
      expect(params).toEqual({ sessionId: acpSessionId, configId: 'feature', type: 'boolean', value: false })
      enabled = params.value
    } else {
      expect(params).toEqual({ sessionId: acpSessionId, configId: 'model', value: 'fast' })
      model = params.value
    }
    return route.fulfill({ json: { jsonrpc: '2.0', id, result: { configOptions: configOptions() } } })
  })

  const openSettings = async () => {
    await page.getByRole('button', { name: 'その他の操作' }).click()
    await page.getByRole('button', { name: 'セッション情報', exact: true }).click()
  }
  const feature = page.getByRole('combobox', { name: 'Feature switch' })
  const models = page.getByRole('combobox', { name: 'Switch Model' })
  await page.goto(`/sessions/${sessionId}`)
  await openSettings()
  await expect(feature).toHaveValue('true')
  await expect(feature.getByRole('option', { name: 'オン · 既定' })).toHaveCount(1)
  await expect(models).toHaveValue('daily')
  await expect(page.getByRole('combobox', { name: 'Effort' }).getByRole('option')).toHaveText('Low')

  await feature.selectOption({ label: 'オフ · 推奨' })
  await expect.poll(() => enabled).toBe(false)
  await expect(feature).toHaveValue('false')
  await models.selectOption({ label: 'Fast · 推奨' })
  await page.getByRole('button', { name: 'Apply', exact: true }).first().click()
  await expect.poll(() => model).toBe('fast')

  await page.reload()
  await openSettings()
  await expect(feature).toHaveValue('false')
  await expect(models).toHaveValue('fast')
  rejectChange = true
  await feature.selectOption('true')
  await expect(page.getByRole('alert').filter({ hasText: 'Option rejected' })).toBeVisible()
  await expect(feature).toHaveValue('false')
})
