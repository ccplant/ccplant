import { expect, test } from '@playwright/test'

test('opens the chat screen while session access is still loading @session-opening', async ({ page, baseURL }) => {
  const id = 'session-opening-fixture'
  const path = `/sessions/${id}`
  let releaseAccess!: () => void
  const accessPending = new Promise<void>(resolve => { releaseAccess = resolve })

  await page.context().addCookies([{ name: 'agentapi_token', value: id, url: baseURL! }])
  await page.route('**/api/v1/**', async route => {
    const endpoint = new URL(route.request().url()).pathname.replace('/api/v1', '')
    if (endpoint === path + '/access') {
      await accessPending
      return route.fulfill({ json: { mode: 'direct' } })
    }
    if (endpoint === '/addon-catalog') return route.fulfill({ json: { addons: [] } })
    if (endpoint === '/search') return route.fulfill({ json: { sessions: [{
      session_id: id,
      status: 'active',
      started_at: '2026-12-02T00:00:00Z',
      updated_at: '2026-12-02T00:00:00Z',
      metadata: { description: 'Session opening fixture' },
    }] } })
    if (endpoint.endsWith('/stream')) return route.fulfill({ contentType: 'text/event-stream', body: '' })
    return route.fulfill({ json: {} })
  })

  try {
    await page.goto('/chats')
    await page.getByTestId(`session-row-${id}`).getByRole('button', { name: 'チャット' }).click()
    await expect(page).toHaveURL(new URL(path, baseURL).href)
    await expect(page.getByRole('heading', { name: /Chat\s*#sessio/ })).toBeVisible()
    await expect(page.getByRole('link', { name: 'Conversations' })).toBeVisible()
    await expect(page.getByText('セッションを読み込み中…')).toBeVisible()
  } finally {
    releaseAccess()
  }

  await expect(page.getByRole('button', { name: 'セッションを共有' })).toBeVisible()
  await expect(page.getByText('セッションを読み込み中…')).toHaveCount(0)
})
