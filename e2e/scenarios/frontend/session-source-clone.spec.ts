import { expect, test } from '@playwright/test'

test('active session can be cloned without replacing the source @session-source-clone-ui', async ({ page }, testInfo) => {
  const sourceSessionId = 'source-session-ui-e2e'
  let startBody: Record<string, unknown> | undefined

  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'source-clone-ui-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    const requestUrl = new URL(route.request().url())
    if (requestUrl.pathname.endsWith('/sessions/status/stream')) {
      await route.fulfill({ contentType: 'text/event-stream', body: '' })
      return
    }
    if (requestUrl.pathname.endsWith('/addon-catalog')) {
      await route.fulfill({ json: { addons: [] } })
      return
    }
    if (requestUrl.pathname.endsWith('/search')) {
      await route.fulfill({ json: { sessions: [{
        session_id: sourceSessionId,
        status: 'active',
        started_at: '2026-12-02T00:00:00Z',
        updated_at: '2026-12-02T00:00:00Z',
        metadata: { description: '複製元セッション' },
      }] } })
      return
    }
    if (requestUrl.pathname.endsWith('/available-session-pools')) {
      await route.fulfill({ json: { session_pools: [] } })
      return
    }
    if (requestUrl.pathname.endsWith('/users/me/github-identities')) {
      await route.fulfill({ json: { identities: [], principal_id: 'source-clone-ui' } })
      return
    }
    if (requestUrl.pathname.endsWith('/start')) {
      startBody = route.request().postDataJSON() as Record<string, unknown>
      await route.fulfill({ json: {
        session_id: 'cloned-session-ui-e2e',
        status: 'creating',
        started_at: '2026-12-02T00:01:00Z',
        updated_at: '2026-12-02T00:01:00Z',
      } })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/chats')
  const sourceRow = page.getByTestId(`session-row-${sourceSessionId}`)
  await sourceRow.getByRole('button', { name: '関連リンク' }).click()
  await sourceRow.getByRole('link', { name: 'このセッションから新しく開始' }).click()

  await expect(page).toHaveURL(new RegExp(`/sessions/new\\?src_session_id=${sourceSessionId}$`))
  await expect(page.getByRole('status')).toContainText('元のセッションは終了せず、そのまま残ります。')
  await page.getByPlaceholder('このセッションで何をしたいか説明してください...').fill('前回の続きから作業してください')
  await page.getByRole('button', { name: 'セッション開始' }).click()
  await expect(page.getByRole('heading', { name: 'セッション作成完了' })).toBeVisible()

  expect(startBody).toMatchObject({
    src_session_id: sourceSessionId,
    params: { message: '前回の続きから作業してください' },
  })
})
