import { expect, test, type Page } from '@playwright/test'

async function mockSession(page: Page, baseURL: string, id: string) {
  await page.context().addCookies([{ name: 'agentapi_token', value: id, url: baseURL }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${id}/sse*`, route => route.fulfill({
    contentType: 'text/event-stream', body: ': connected\n\n',
  }))
}

test('AIR file reports stay hidden when conversation history loads @acp-air-file-changes', async ({ page, baseURL }) => {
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
    await expect(page.getByText('Update source files', { exact: true })).toBeVisible()
    await expect(page.getByText('Check the changes', { exact: true })).toBeVisible()
    await expect(page.getByText('ファイル変更レポート')).toHaveCount(0)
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

test('AIR rewind requires confirmation, shows a refusal, and refreshes the conversation @acp-air-rewind', async ({ page, baseURL }) => {
  const id = 'air-rewind-fixture'
  const sessionId = 'agent-session'
  const retained = 'Keep this prompt'
  const discarded = 'Discard this prompt'
  await mockSession(page, baseURL!, id)
  await page.route(`**/api/v1/${id}/session`, route => route.fulfill({
    json: { sessionId, status: 'ready', supportsRewind: true },
  }))
  const update = (text: string) => ({ jsonrpc: '2.0', method: 'session/update', params: {
    sessionId, update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text } },
  } })
  let rewound = false
  let calls = 0
  await page.route(`**/api/v1/${id}/messages*`, route => route.fulfill({
    json: {
      messages: rewound ? [update(retained)] : [update(retained), update(discarded)],
      userPrompts: rewound ? [{ index: 0, preview: retained }] : [
        { index: 0, preview: retained },
        { index: 1, preview: discarded, rewindCursorId: 'before:two' },
      ],
      lastEventId: rewound ? 5 : 3,
      lastSuccessfulRewindCursorId: rewound ? 'before:two' : undefined,
    },
  }))
  await page.route(`**/api/v1/${id}/rpc`, route => {
    const rpc = route.request().postDataJSON()
    expect(rpc.method).toBe('_session/rewind')
    expect(rpc.params).toEqual({ sessionId, cursorId: 'before:two', confirmed: true })
    calls++
    rewound = calls === 3
    return route.fulfill({
      json: { jsonrpc: '2.0', id: rpc.id, result: rewound ? { rewound } : { rewound, reason: calls === 1 ? 'backgroundWork' : 'workspaceConflict' } },
    })
  })

  await page.goto(`/sessions/${id}`, { waitUntil: 'domcontentloaded' })
  const discardedMessage = page.getByText(discarded, { exact: true })
  await expect(discardedMessage).toBeVisible({ timeout: 25_000 })
  await page.getByRole('button', { name: 'その他の操作' }).click()
  await page.getByRole('button', { name: 'セッション情報', exact: true }).click()
  await page.getByRole('button', { name: '巻き戻し地点を読み込む' }).click()
  await page.getByRole('combobox', { name: '巻き戻し地点' }).selectOption('before:two')
  const rewind = page.getByRole('button', { name: '会話を巻き戻す' })
  page.once('dialog', async dialog => {
    expect(dialog.message()).toContain(discarded)
    expect(dialog.message()).toContain('元に戻せません')
    expect(dialog.message()).toContain('ワークスペースをその直前のチェックポイントに戻します')
    await dialog.dismiss()
  })
  await rewind.click()
  expect(calls).toBe(0)
  await expect(discardedMessage).toBeVisible()

  page.once('dialog', dialog => dialog.accept())
  await rewind.click()
  await expect(page.getByText('バックグラウンドタスクやサブエージェントが完了してから再試行してください。')).toBeVisible()
  await expect(discardedMessage).toBeVisible()

  page.once('dialog', dialog => dialog.accept())
  await rewind.click()
  await expect(page.getByText('ワークスペースに競合する変更があるため、巻き戻しを中止しました。')).toBeVisible()
  await expect(discardedMessage).toBeVisible()

  page.once('dialog', dialog => dialog.accept())
  await rewind.click()
  await expect(page.getByText(retained, { exact: true })).toBeVisible()
  await expect(discardedMessage).toHaveCount(0)
  await expect(page.getByText('会話を巻き戻しました。ワークスペースをチェックポイントに戻しました。')).toBeVisible()
  expect(calls).toBe(3)
})
