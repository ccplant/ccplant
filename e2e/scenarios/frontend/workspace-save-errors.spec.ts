import { expect, test } from '@playwright/test'

test('workspace dialog distinguishes unsupported and failed saves @workspace-save-errors', async ({ page, baseURL }) => {
  await page.context().addCookies([{ name: 'agentapi_token', value: 'workspace-fixture', url: baseURL! }])
  const session = { session_id: 'fixture-workspace', status: 'active', started_at: new Date().toISOString() }
  let response: { status: number, json: Record<string, string> } = { status: 422, json: { message: 'template_unsupported' } }
  await page.route('**/api/user/info', route => route.fulfill({ json: { proxy: { teams: [], repositories: [] } } }))
  await page.route('**/api/v1/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/addon-catalog')) return route.fulfill({ json: { addons: [] } })
    if (path.endsWith('/search')) return route.fulfill({ json: { sessions: [session] } })
    if (path.endsWith('/sessions/fixture-workspace/workspace') && route.request().method() === 'POST') {
      return route.fulfill(response)
    }
    return route.fulfill({ json: {} })
  })
  await page.goto('/chats')
  await page.getByRole('button', { name: '関連リンク' }).click()
  await page.getByRole('button', { name: 'ワークスペースとして保存' }).click()
  const dialog = page.getByRole('dialog', { name: 'ワークスペースとして保存' })
  const name = dialog.getByLabel('ワークスペース名')
  await name.fill('keep this name')
  const save = dialog.getByRole('button', { name: '保存する' })
  await save.click()
  await expect(dialog.getByRole('alert')).toContainText('対応していません')
  response = { status: 503, json: { message: 'failed to preserve template snapshot' } }
  await save.click()
  await expect(dialog.getByRole('alert')).toContainText('再試行')
  await expect(name).toHaveValue('keep this name')
  response = { status: 201, json: { id: 'tpl_saved', status: 'ready' } }
  await save.click()
  await expect(dialog).toBeHidden()
  await expect(page.getByRole('button', { name: '関連リンク' })).toBeVisible()
})
