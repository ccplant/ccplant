import { expect, test } from '@playwright/test'

test('only failed deletions can be finalized after confirmation @session-force-delete', async ({ page, baseURL }) => {
  await page.context().addCookies([{ name: 'agentapi_token', value: 'delete-fixture', url: baseURL! }])
  const sessions = ['delete_failed', 'running'].map(status => ({
    session_id: 'fixture-' + status, status, started_at: new Date().toISOString(), metadata: { description: status },
  }))
  const deletes: string[] = []
  await page.route('**/api/user/info', route => route.fulfill({ json: { proxy: { teams: [], repositories: [] } } }))
  await page.route('**/api/v1/**', route => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/addon-catalog')) return route.fulfill({ json: { addons: [] } })
    if (route.request().method() === 'DELETE') {
      deletes.push(url.pathname + url.search)
      return route.fulfill({ status: 204 })
    }
    if (url.pathname.endsWith('/search')) {
      return route.fulfill({ json: { sessions: sessions.slice(deletes.length) } })
    }
    return route.fulfill({ json: {} })
  })
  await page.goto('/chats')
  const force = page.getByRole('button', { name: '強制削除' })
  const active = page.getByTestId('agent-status-fixture-running')
  await expect(active).toBeVisible({ timeout: 20000 })
  await expect(force).toHaveCount(1)
  await expect(page.getByText('削除失敗', { exact: true })).toBeVisible()
  page.once('dialog', dialog => dialog.dismiss())
  await force.click()
  expect(deletes).toEqual([])
  let warning = ''
  page.once('dialog', dialog => {
    warning = dialog.message()
    return dialog.accept()
  })
  await force.click()
  expect(warning).toContain('外部の実行環境')
  await expect(force).toHaveCount(0)
  await expect(active).toBeVisible()
  expect(deletes).toEqual(['/api/v1/sessions/fixture-delete_failed?finalize_failed=true'])
})
