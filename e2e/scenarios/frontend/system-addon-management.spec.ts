import { expect, test } from '@playwright/test'

test('admin manages a system-wide addon @system-addon-management', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(testInfo.project.use.baseURL as string).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'system-addon-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/user/info', route => route.fulfill({ json: { username: 'admin', teams: [], is_admin: true } }))

  let addon: Record<string, unknown> | undefined
  const requests: Array<{ method: string; body?: Record<string, unknown> }> = []
  await page.route('**/api/v1/admin/system-addons**', async route => {
    const request = route.request()
    const method = request.method()
    if (method === 'POST' && new URL(request.url()).pathname.endsWith('/system-addons/manifest')) {
      return route.fulfill({ json: { version: 1, permissions: {
        capabilities: ['schedules.read'],
        tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] },
      }, digest: 'b'.repeat(64) } })
    }
    if (method === 'GET') return route.fulfill({ json: { addons: addon ? [addon] : [] } })
    if (method === 'DELETE') { requests.push({ method }); addon = undefined; return route.fulfill({ status: 204 }) }
    const body = request.postDataJSON() as Record<string, unknown>
    requests.push({ method, body })
    addon = { ...body, capabilities: ['schedules.read'], tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] }, created_by: 'admin', created_at: '', updated_at: '' }
    return route.fulfill({ status: method === 'POST' ? 201 : 200, json: addon })
  })

  await page.goto('/admin/addons')
  await expect(page.getByRole('heading', { name: 'Addons' })).toBeVisible()
  await page.getByRole('button', { name: 'Addonを登録' }).click()
  await page.getByLabel('名前').fill('repository-review')
  await page.getByLabel('表示名').fill('Repository review')
  await page.getByLabel('UI origin').fill('https://review.addons.example.net')
  await page.getByLabel('提供元').fill('Platform team')
  await page.getByLabel('公開範囲').selectOption('authenticated')
  page.once('dialog', dialog => dialog.accept())
  await page.getByRole('button', { name: '登録する' }).click()

  await expect(page.getByText('Repository review')).toBeVisible()
  expect(requests[0]).toEqual({ method: 'POST', body: expect.objectContaining({
    name: 'repository-review', ui_origin: 'https://review.addons.example.net', access: 'authenticated',
    manifest_digest: 'b'.repeat(64), enabled: true,
  }) })

  await page.getByRole('button', { name: 'Repository reviewを編集・再承認' }).click()
  await page.getByLabel('公開範囲').selectOption('admin')
  page.once('dialog', dialog => dialog.accept())
  await page.getByRole('button', { name: '変更を保存' }).click()
  await expect.poll(() => requests.length).toBe(2)
  expect(requests[1]).toEqual({ method: 'PUT', body: expect.objectContaining({ name: 'repository-review', access: 'admin' }) })

  page.once('dialog', dialog => dialog.accept())
  await page.getByRole('button', { name: 'Repository reviewを削除' }).click()
  await expect(page.getByText('Repository review')).not.toBeVisible()
  await expect.poll(() => requests.length).toBe(3)
  expect(requests[2]).toEqual({ method: 'DELETE' })
})
