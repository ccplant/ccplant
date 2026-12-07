import { expect, test } from '@playwright/test'

test('admin usage shows only the platform aggregate @admin-usage', async ({ page }, testInfo) => {
  let runtimeRequestURL = ''
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'admin-usage-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    const requestURL = new URL(route.request().url())
    if (requestURL.pathname.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: 'admin-e2e', username: 'admin-e2e', is_admin: true, teams: [], team_principals: [] } })
      return
    }
    if (requestURL.pathname.endsWith('/admin/usage')) {
      await route.fulfill({ json: {
        events: 24,
        input_tokens: 8000,
        output_tokens: 2000,
        cached_input_tokens: 1000,
        cache_creation_tokens: 0,
        reasoning_tokens: 300,
        by_model: [{ key: 'e2e-model', events: 24, input_tokens: 8000, output_tokens: 2000, cached_input_tokens: 1000, cache_creation_tokens: 0, reasoning_tokens: 300 }],
      } })
      return
    }
    if (requestURL.pathname.endsWith('/admin/session-usage/dashboard')) {
      runtimeRequestURL = requestURL.toString()
      await route.fulfill({ json: {
        from: '2026-11-07T00:00:00Z', to: '2026-12-07T00:00:00Z', as_of: '2026-12-07T00:00:00Z', is_partial: false, timezone: 'UTC',
        summary: { runtime_seconds: 7200, running_seconds: 3600, suspended_seconds: 600, sessions: 24, peak_concurrent: 3 },
        trend: [{ start: '2026-12-06T00:00:00Z', sessions: 24, runtime_seconds: 7200, running_seconds: 3600, suspended_seconds: 600, peak_concurrent: 3 }],
      } })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/admin/usage')
  await expect(page.getByRole('heading', { name: 'Usage 統計' })).toBeVisible()
  await expect(page.getByText('e2e-model')).toBeVisible()
  await expect(page.getByText('チーム名・チーム ID・ユーザー・セッション・実行プール別の情報を返しません。')).toBeVisible()
  expect(runtimeRequestURL).toContain('/api/v1/admin/session-usage/dashboard?from=')
  expect(runtimeRequestURL).not.toContain('team_id')
  expect(runtimeRequestURL).not.toContain('session_id')

  await expect(page.getByText(/チーム別/)).toHaveCount(0)
  await expect(page.getByText(/Team:/)).toHaveCount(0)
})
