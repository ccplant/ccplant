import { expect, test } from '@playwright/test'

test('admin audit logs paginate by cursor and load Bash arguments on demand @admin-audit-events', async ({ page }, testInfo) => {
  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'admin-audit-e2e-fixture', url: origin }])
  const cursors: Array<string | null> = []
  let detailRequests = 0
  const recorded_at = '2026-12-21T10:00:00Z'
  await page.route('**/api/v1/**', async route => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: 'admin-e2e', username: 'admin-e2e', is_admin: true, teams: [], team_principals: [] } })
    } else if (url.pathname.endsWith('/admin/audit-events')) {
      expect(url.searchParams.get('limit')).toBe('25')
      const cursor = url.searchParams.get('cursor')
      cursors.push(cursor)
      await route.fulfill({ json: cursor === null ? {
        events: [{ id: 'api-1', kind: 'api', recorded_at, api: { method: 'GET', route: '/health', ip: '203.0.113.3', status: 200 } }],
        next_cursor: 'opaque-next',
      } : {
        events: [{ id: 'bash-1', kind: 'executor', recorded_at, session_id: 'session-1', executor: { directory: '/workspace' } }],
      } })
    } else if (url.pathname.endsWith('/admin/audit-events/executor/session-1/bash-1')) {
      detailRequests++
      await route.fulfill({ json: { id: 'bash-1', kind: 'executor', executor: { directory: '/workspace', args: ['bash', '-c', 'echo audit-detail'] } } })
    } else {
      await route.fulfill({ json: {} })
    }
  })

  await page.goto('/admin/audit-events')
  await expect(page.getByRole('link', { name: '監査ログ' })).toBeVisible()
  await expect(page.getByText('203.0.113.3')).toBeVisible()
  await page.getByRole('button', { name: '次へ' }).click()
  await expect(page.getByText('/workspace')).toBeVisible()
  await expect(page.getByText('203.0.113.3')).toHaveCount(0)
  await expect(page.getByRole('button', { name: '次へ' })).toBeDisabled()
  expect(detailRequests).toBe(0)
  await page.getByRole('button', { name: '実行詳細' }).click()
  await expect(page.getByLabel('実行引数')).toContainText('echo audit-detail')
  expect(detailRequests).toBe(1)
  await page.getByRole('button', { name: '前へ' }).click()
  await expect(page.getByText('203.0.113.3')).toBeVisible()
  expect(cursors).toEqual([null, 'opaque-next', null])
})

test('audit retention detects a concurrent change and hides restricted fields @admin-audit-events', async ({ page }, testInfo) => {
  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'audit-policy-fixture', url: origin }])
  let policy = { days: 30, version: '1' }
  let writes = 0
  await page.route('**/api/v1/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: 'fixture', username: 'fixture', is_admin: true, teams: [], team_principals: [] } })
    } else if (path.endsWith('/audit-events/retention')) {
      if (route.request().method() === 'PUT') {
        writes++
        const input = route.request().postDataJSON()
        expect(input).toEqual({ days: 90, version: policy.version })
        if (writes === 1) {
          policy = { days: 60, version: '2' }
          await route.fulfill({ status: 409, json: {} })
          return
        }
        policy = { days: 90, version: '3' }
      }
      await route.fulfill({ json: policy })
    } else if (path.endsWith('/audit-events')) {
      await route.fulfill({ json: { events: [{ id: 'one', kind: 'executor', recorded_at: '2026-12-21T10:00:00Z', session_id: 'fixture', executor: {} }] } })
    } else if (path.endsWith('/executor/fixture/one')) {
      await route.fulfill({ json: { id: 'one', executor: {} } })
    } else {
      await route.fulfill({ json: {} })
    }
  })
  await page.goto('/admin/audit-events')
  await page.getByRole('button', { name: '実行詳細' }).click()
  await expect(page.getByText(/機微情報の参照権限/)).toBeVisible()
  await expect(page.getByLabel('実行引数')).toHaveCount(0)
  const days = page.getByLabel('監査ログの保持日数')
  const save = page.getByRole('button', { name: '保持期間を保存' })
  await expect(days).toHaveValue('30')
  await days.fill('90')
  await save.click()
  await expect(days).toHaveValue('60')
  await expect(page.getByText(/別の管理者/)).toBeVisible()
  await days.fill('90')
  await save.click()
  await expect(page.getByText('保持期間を保存しました。')).toBeVisible()
  expect(writes).toBe(2)
})
