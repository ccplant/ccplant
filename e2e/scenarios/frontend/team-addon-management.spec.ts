import { expect, test } from '@playwright/test'

test('team member registers a least-privilege addon @team-addon-management', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  let created: Record<string, unknown> | undefined
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({ json: { addons: [] } }))
  await page.route('**/api/v1/user/info', route => route.fulfill({ json: { principal_id: 'user-e2e', username: 'e2e', teams: ['acme/platform'] } }))
  await page.route('**/api/v1/team-addons**', async route => {
    if (route.request().method() === 'POST') {
      if (new URL(route.request().url()).pathname.endsWith('/team-addons/manifest')) {
        await route.fulfill({ json: { version: 1, permissions: {
          capabilities: ['schedules.read', 'schedules.create'],
          tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] },
        }, digest: 'a'.repeat(64) } })
        return
      }
      created = route.request().postDataJSON() as Record<string, unknown>
      await route.fulfill({ status: 201, json: {
        id: 'ta-0123456789abcdef0123456789abcdef', ...created,
        capabilities: ['schedules.read', 'schedules.create'],
        tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] }, enabled: true,
        created_by: 'user-e2e', created_at: new Date().toISOString(), updated_at: new Date().toISOString(),
      } })
      return
    }
    await route.fulfill({ json: { addons: created ? [{
      id: 'ta-0123456789abcdef0123456789abcdef', ...created,
      capabilities: ['schedules.read', 'schedules.create'],
      tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] },
      enabled: true, created_by: 'user-e2e', created_at: '', updated_at: '',
    }] : [] } })
  })

  await page.goto('/addons')
  await page.getByRole('button', { name: '登録', exact: true }).click()
  await page.getByLabel('表示名').fill('Repository review')
  await page.getByLabel('UI origin').fill('https://review.addons.example.net')
  await page.getByLabel('説明').fill('Team-owned review UI')
  page.once('dialog', dialog => dialog.accept())
  await page.getByRole('button', { name: '登録する' }).click()

  await expect.poll(() => created).toMatchObject({
    team_id: 'acme/platform', display_name: 'Repository review', ui_origin: 'https://review.addons.example.net',
    manifest_digest: 'a'.repeat(64),
  })
  await expect(page.getByText('acme/platform · https://review.addons.example.net')).toBeVisible()
  await expect(page.getByText('固定タグ environment=staging · 表示 environment, repository')).toBeVisible()
})
