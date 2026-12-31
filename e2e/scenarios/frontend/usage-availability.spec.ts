import { expect, test } from '@playwright/test'

for (const mode of ['model', 'runtime', 'disabled']) {
  test(`usage availability: ${mode} @usage-availability`, async ({ page, baseURL }) => {
    const usage = { model: mode === 'model', runtime: mode === 'runtime' }
    const requests: string[] = []
    await page.context().addCookies([{ name: 'agentapi_token', value: 'usage-fixture', url: new URL(baseURL!).origin }])
    await page.route('**/api/**', async route => {
      const { pathname } = new URL(route.request().url())
      if (pathname.endsWith('/user/info')) {
        return route.fulfill({ json: { principal_id: 'alice', username: 'alice', teams: [], is_admin: true, usage } })
      }
      if (pathname.endsWith('/session-usage/dashboard')) {
        requests.push(pathname)
        return route.fulfill({ json: { summary: { sessions: 0, runtime_seconds: 0, running_seconds: 0, peak_concurrent: 0 }, trend: [], available_pools: [] } })
      }
      if (pathname.endsWith('/usage')) {
        requests.push(pathname)
        return route.fulfill({ json: { events: 0, input_tokens: 0, output_tokens: 0, cached_input_tokens: 0, cache_creation_tokens: 0, by_model: [] } })
      }
      return route.fulfill({ json: { addons: [], storages: [], sessions: [] } })
    })

    for (const admin of [false, true]) {
      requests.length = 0
      const path = admin ? '/admin/usage' : '/settings/personal/usage'
      await page.goto(path)
      const link = page.locator(`a[href="${path}"]`)
      if (mode === 'disabled') {
        await expect(page.getByText('利用統計は無効です。')).toBeVisible()
        await expect(link).toHaveCount(0)
        expect(requests).toEqual([])
        continue
      }
      await expect(link.first()).toBeVisible()
      if (admin) {
        await expect(page.getByText(usage.model ? 'モデル利用量' : '日別の起動数')).toBeVisible()
      } else {
        await expect(page.getByText(usage.model ? /モデル利用データはありません/ : /セッション稼働データはありません/)).toBeVisible()
        await expect(page.getByRole('link', { name: 'Parquet' })).toHaveCount(usage.model ? 1 : 0)
        await expect(page.getByRole('button', { name: usage.model ? 'Session runtime' : 'Model usage' })).toHaveCount(0)
      }
      const prefix = admin ? '/api/v1/admin' : '/api/v1'
      expect([...new Set(requests)]).toEqual([prefix + (usage.model ? '/usage' : '/session-usage/dashboard')])
    }
  })
}
