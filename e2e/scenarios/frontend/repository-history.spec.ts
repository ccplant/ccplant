import { expect, test } from '@playwright/test'

test('新規セッションで保存済みリポジトリを絞り込んで選択できる @repository-history', async ({ page, baseURL }) => {
  await page.context().addCookies([{ name: 'agentapi_token', value: 'history-fixture', url: new URL(baseURL!).origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {
    identities: [], session_pools: [], session_profiles: [], teams: [], addons: [],
  } }))
  await page.addInitScript(() => {
    localStorage.setItem('agentapi-full-global-settings', JSON.stringify({
      repositoryHistory: ['example/client', 'example/server'].map(repository => ({
        repository, lastUsed: new Date().toISOString(),
      })),
    }))
  })

  await page.goto('/sessions/new')
  await expect.poll(() => page.evaluate(() => document.documentElement.style.getPropertyValue('--main-color'))).toMatch(/^#[0-9a-f]{6}$/i)
  const input = page.getByLabel('対象リポジトリ', { exact: true })
  await input.click()
  const server = page.getByRole('button', { name: 'example/server' })
  await expect(server).toBeVisible()
  await input.fill('client')
  await expect(server).toHaveCount(0)
  await page.getByRole('button', { name: 'example/client' }).click()
  await expect(input).toHaveValue('example/client')
})
