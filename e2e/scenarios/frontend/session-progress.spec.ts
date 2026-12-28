import { expect, test } from '@playwright/test'

test('creation progress and SSE ordering remain monotonic @session-progress-state-machine', async ({ page }, testInfo) => {
  const sessionId = 'sm22-browser-session'
  let streamAttempts = 0
  let releaseStart!: () => void
  const startGate = new Promise<void>(resolve => { releaseStart = resolve })

  // Middleware only requires cookie ownership; every authenticated API request
  // below is intercepted before the placeholder value can reach the server.
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'sm22-browser-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    if (!new URL(route.request().url()).pathname.endsWith('/sessions/status/stream')) {
      await route.fulfill({ json: {} })
      return
    }
    streamAttempts += 1
    if (streamAttempts === 1) {
      await route.fulfill({
        contentType: 'text/event-stream',
        body: 'event: agentapi_upstream_error\ndata: {"status":503,"retryable":true,"retryAfterMs":10}\n\n',
      })
      return
    }
    await route.fulfill({
      contentType: 'text/event-stream',
      body: [
        `data: {"session_id":"${sessionId}","status":"active","timestamp":"2026-11-30T00:00:02Z"}\n\n`,
        `data: {"session_id":"${sessionId}","status":"error","timestamp":"2026-11-30T00:00:01Z"}\n\n`,
      ].join(''),
    })
  })

  await page.route('**/api/user/info', route => route.fulfill({ json: { proxy: { teams: [], team_principals: [], repositories: [] } } }))
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({ json: { addons: [] } }))
  await page.route('**/api/v1/available-session-pools', route => route.fulfill({ json: { session_pools: [] } }))
  await page.route('**/api/v1/users/me/github-identities', route => route.fulfill({ json: { identities: [], principal_id: 'sm22' } }))
  await page.route('**/api/v1/start', async route => {
    await startGate
    await route.fulfill({ json: {
      session_id: sessionId,
      status: 'creating',
      started_at: '2026-11-30T00:00:00Z',
      updated_at: '2026-11-30T00:00:00Z',
      metadata: { description: 'SM-22 browser state machine' },
    } })
  })
  await page.route('**/api/v1/search*', route => route.fulfill({ json: { sessions: [{
    session_id: sessionId,
    status: 'creating',
    started_at: '2026-11-30T00:00:00Z',
    updated_at: '2026-11-30T00:00:00Z',
    metadata: { description: 'SM-22 browser state machine' },
  }] } }))
  await page.goto('/sessions/new')
  await page.getByPlaceholder('このセッションで何をしたいか説明してください...').fill('SM-22 browser state machine')
  await page.getByRole('button', { name: 'セッション開始' }).click()
  await expect(page.getByRole('heading', { name: 'セッション作成中' })).toBeVisible()
  releaseStart()
  await expect(page.getByRole('heading', { name: 'セッション作成完了' })).toBeVisible()

  await page.goto('/chats')
  const status = page.getByTestId(`agent-status-${sessionId}`)
  await expect.poll(() => streamAttempts, { timeout: 15_000 }).toBeGreaterThanOrEqual(2)
  await expect(status).toHaveAttribute('title', 'Agent: Available', { timeout: 15_000 })
  await expect(page.getByTestId(`session-row-${sessionId}`)).not.toContainText('起動失敗')
})
