import { expect, test } from '@playwright/test'

test('selects keys across searches and restores saved selections @profile-secret-keys', async ({ page }, testInfo) => {
  const owner = 'key-test-user'
  const profile = { id: 'key-test', name: 'Key test', scope: 'user', created_at: '', updated_at: '' }
  const keys = Array.from({ length: 100 }, (_, i) => 'KEY_' + i)
  let config: Record<string, unknown> = {}
  await page.context().addCookies([{ name: 'agentapi_token', value: 'fixture', url: new URL(String(testInfo.project.use.baseURL)).origin }])
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: owner, username: owner, teams: [], team_principals: [] } })
    } else if (path.endsWith('/settings/' + owner + '/secrets')) {
      await route.fulfill({ json: { secrets: [{ id: 'bundle', name: 'Bundle', keys, version: 1 }] } })
    } else if (path.endsWith('/session-profiles/' + profile.id)) {
      if (request.method() === 'PUT') config = request.postDataJSON().config
      await route.fulfill({ json: { ...profile, config } })
    } else {
      await route.fulfill({ json: {} })
    }
  })

  const url = '/session-profiles/' + profile.id + '?section=secrets'
  await page.goto(url)
  const summary = page.getByText('キーを選択（100件）')
  await expect(summary).toBeVisible()
  const key = (name: string) => page.getByLabel(name, { exact: true })
  await expect(key('KEY_99')).toBeHidden()
  const search = page.getByLabel('キー名で検索')
  await search.fill('key_99')
  await expect(key('KEY_98')).toHaveCount(0)
  await key('KEY_99').check()
  await search.fill('key_42')
  await key('KEY_42').check()
  await search.clear()
  await expect(page.getByText('2 / 100 選択')).toBeVisible()
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect.poll(() => config.secret_keys).toEqual({ bundle: ['KEY_99', 'KEY_42'] })
  expect(config.secret_ids).toEqual(['bundle'])

  await page.goto(url)
  await summary.click()
  await expect(key('KEY_99')).toBeChecked()
  await expect(key('KEY_42')).toBeChecked()
  await expect(key('KEY_98')).not.toBeChecked()
})
