import { expect, test } from '@playwright/test'

test('opens encoded repository links and never substitutes demo chats on failure @repository-chats', async ({ page, baseURL }) => {
  const repository = 'orgs/example-repo'
  const legacyURL = '/chats/orgs%2Fexample-repo'
  const sessions = [repository, 'other/example-repo'].map((name, index) => ({
    session_id: `session-${index}`,
    status: 'active',
    started_at: '2026-01-01T00:00:00Z',
    tags: { repository: name },
    annotations: { description: `Session for ${name}` },
  }))
  let failSearch = false
  await page.context().addCookies([{ name: 'agentapi_token', value: 'repository-fixture', url: baseURL! }])
  await page.route('**/api/v1/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/v1/search') {
      if (failSearch) return route.fulfill({ status: 503, json: { error: 'Unavailable' } })
      return route.fulfill({ json: { sessions } })
    }
    if (path === '/api/v1/addon-catalog') return route.fulfill({ json: { addons: [] } })
    if (path === '/api/v1/sessions/status/stream') return route.fulfill({ status: 204 })
    return route.fulfill({ json: {} })
  })

  await page.goto(legacyURL)
  await expect(page).toHaveURL(url => url.pathname === '/chats' && url.searchParams.get('tag') === `repository:${repository}`)
  const rows = page.getByTestId(/^session-row-/)
  await expect(rows.getByRole('heading')).toHaveText([`Session for ${repository}`])

  failSearch = true
  await page.goto(legacyURL)
  await expect(page.getByText(/セッション一覧の取得に失敗しました/)).toBeVisible()
  await expect(rows).toHaveCount(0)
  await expect(page.getByText('Code Review Discussion')).toHaveCount(0)
})
