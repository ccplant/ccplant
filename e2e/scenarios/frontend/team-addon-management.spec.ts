import { expect, test } from '@playwright/test'

test('team member registers a least-privilege addon @team-addon-management', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  let created: Record<string, unknown> | undefined
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({ json: { addons: [] } }))
  await page.route('**/api/v1/user/info', route => route.fulfill({ json: { principal_id: 'user-e2e', username: 'e2e', teams: ['acme/platform'] } }))
  await page.route('**/api/v1/team-addons*', async route => {
    if (route.request().method() === 'POST') {
      created = route.request().postDataJSON() as Record<string, unknown>
      await route.fulfill({ status: 201, json: {
        id: 'ta-0123456789abcdef0123456789abcdef', ...created, enabled: true,
        created_by: 'user-e2e', created_at: new Date().toISOString(), updated_at: new Date().toISOString(),
      } })
      return
    }
    await route.fulfill({ json: { addons: created ? [{ id: 'ta-0123456789abcdef0123456789abcdef', ...created, enabled: true, created_by: 'user-e2e', created_at: '', updated_at: '' }] : [] } })
  })

  await page.goto('/addons')
  await page.getByRole('button', { name: '登録', exact: true }).click()
  await page.getByLabel('表示名').fill('Repository review')
  await page.getByLabel('UI origin').fill('https://review.addons.example.net')
  await page.getByLabel('説明').fill('Team-owned review UI')
  await page.getByLabel('schedules.read').check()
  await page.getByLabel('schedules.create').check()
  await page.getByLabel('固定タグ（1行に key=value）').fill('environment=staging')
  await page.getByLabel('表示可能なタグキー（カンマ区切り）').fill('environment, repository')
  await page.getByRole('button', { name: '登録する' }).click()

  await expect.poll(() => created).toMatchObject({
    team_id: 'acme/platform', display_name: 'Repository review', ui_origin: 'https://review.addons.example.net',
    capabilities: ['schedules.read', 'schedules.create'],
    tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] },
  })
  await expect(page.getByText('acme/platform · https://review.addons.example.net')).toBeVisible()
  await expect(page.getByText('固定タグ environment=staging · 表示 environment, repository')).toBeVisible()
})
