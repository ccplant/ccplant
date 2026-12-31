import { expect, test } from '@playwright/test'

test('filters and sorts annotated chats and resumes status updates @session-list', async ({ page, baseURL }) => {
  const sessions = ['Alpha', 'Beta', 'Other'].map((name, index) => ({
    session_id: name,
    status: 'active',
    started_at: '2026-01-01T00:00:00Z',
    updated_at: `2026-01-0${index + 2}T00:00:00Z`,
    tags: { project: name === 'Other' ? 'excluded' : 'demo' },
    annotations: { description: `Annotated ${name}` },
  }))
  let connections = 0
  await page.context().addCookies([{ name: 'agentapi_token', value: 'list-fixture', url: baseURL! }])
  await page.route('**/api/v1/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/v1/search') return route.fulfill({ json: { sessions } })
    if (path === '/api/v1/addon-catalog') return route.fulfill({ json: { addons: [] } })
    if (path === '/api/v1/sessions/status/stream') {
      const event = { session_id: 'Alpha', status: 'stopped', timestamp: '2026-01-05T00:00:00Z' }
      return route.fulfill({
        contentType: 'text/event-stream',
        body: ++connections === 1 ? 'event: agentapi_upstream_error\ndata: {"status":503}\n\n' : `data: ${JSON.stringify(event)}\n\n`,
      })
    }
    return route.fulfill({ json: {} })
  })

  await page.goto('/chats?tag=project:demo')
  const titles = page.getByTestId(/^session-row-/).getByRole('heading')
  await expect(titles).toHaveText(['Annotated Beta', 'Annotated Alpha'])
  await page.getByTitle('降順', { exact: true }).click()
  await expect(titles).toHaveText(['Annotated Alpha', 'Annotated Beta'])
  await expect(page.getByTestId('agent-status-Alpha')).toHaveAttribute('title', 'Agent: Stopped', { timeout: 15000 })
})
