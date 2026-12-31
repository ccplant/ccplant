import { expect, test } from '@playwright/test'

test('admin saves and restores history without applying settings @admin-settings-history', async ({ page, baseURL }) => {
  await page.context().addCookies([{ name: 'agentapi_token', value: 'admin-settings-fixture', url: baseURL! }])
  const original = { github: { oauth: { scope: 'read:user' } } }
  const revisions = [original]
  const writes: unknown[] = []
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const { pathname, searchParams } = new URL(request.url())
    if (pathname.endsWith('/user/info')) {
      return route.fulfill({ json: { principal_id: 'admin', username: 'admin', is_admin: true, teams: [], team_principals: [] } })
    }
    if (pathname.endsWith('/admin/system-settings/versions')) {
      const versions = revisions.map((_, i) => ({ version: i + 1, updated_at: '2026-01-01T00:00:00Z' })).reverse()
      return route.fulfill({ json: { versions } })
    }
    if (pathname.endsWith('/admin/system-settings')) {
      if (request.method() === 'PUT') {
        const body = request.postDataJSON()
        writes.push(body)
        revisions.push(body.sections)
      }
      const version = Number(searchParams.get('version') ?? revisions.length)
      return route.fulfill({ json: { schema_version: 1, version, sections: revisions[version - 1], secret_configured: {}, runtime_applied: false } })
    }
    return route.fulfill({ json: {} })
  })

  await page.goto('/admin/github')
  await expect(page.getByText(/保存すると履歴に新しい版が追加されます。稼働設定は変わりません。/)).toBeVisible()
  await page.getByPlaceholder('read:user read:org project').fill('read:org')
  await page.getByRole('button', { name: '履歴に保存' }).click()
  await expect(page.getByText('履歴に第2版を保存しました。稼働設定は変わりません。')).toBeVisible()
  expect(writes).toEqual([{ base_version: 1, sections: { github: { oauth: { scope: 'read:org' } } } }])

  await page.goto('/admin/history')
  await expect(page.getByText(/復元すると過去の内容.*稼働設定は変わりません。/)).toBeVisible()
  await expect(page.getByText('最新の保存版')).toBeVisible()
  let confirmation = ''
  page.once('dialog', async dialog => {
    confirmation = dialog.message()
    await dialog.accept()
  })
  await page.getByRole('button', { name: 'この内容を復元', disabled: false }).click()
  expect(confirmation).toContain('稼働設定は変わりません。')
  await expect(page.getByText('第1版の内容を第3版として保存しました。稼働設定は変わりません。')).toBeVisible()
  expect(writes[1]).toEqual({ base_version: 2, sections: original })
})
