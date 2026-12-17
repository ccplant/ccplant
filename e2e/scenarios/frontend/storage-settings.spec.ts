import { expect, test } from '@playwright/test'

test('settings and profiles can manage scoped Storage @storage-settings', async ({ page }, testInfo) => {
  const teamId = 'acme/platform'
  const profileId = 'storage-profile'
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  const shared = { id: 'shared', name: 'Team data', description: '', scope: 'team', team_id: teamId, kind: 'object_snapshot', state: 'ready', revision: 1, file_count: 0, updated_at: '2026-12-11T00:00:00Z' }
  const personal = { ...shared, id: 'personal', name: 'Personal data', scope: 'user', team_id: undefined }
  const storages = [shared, personal]
  let profile = {
    id: profileId, name: 'Storage profile', scope: 'team', team_id: teamId,
    config: {
      params: { storages: [{ storage_id: shared.id, mount_path: '/data' }] },
      session_state: { enabled: true, storage_id: shared.id, components: ['workspace'], agents: ['claude'] },
    },
  }
  let profileSaves = 0

  await page.context().addCookies([{ name: 'agentapi_token', value: 'storage-settings-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const url = new URL(request.url())
    const { pathname } = url
    const method = request.method()

    if (pathname.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: 'storage-ui-e2e', username: 'storage-ui-e2e', teams: [teamId], team_principals: [{ team_id: teamId, name: 'Platform Team' }] } })
      return
    }
    if (pathname.endsWith('/storages')) {
      if (method === 'POST') {
        const body = request.postDataJSON()
        expect(body).toMatchObject({ scope: 'team', team_id: teamId, kind: 'object_snapshot' })
        const created = { ...shared, ...body, id: 'new-storage' }
        storages.push(created)
        await route.fulfill({ json: created })
      } else {
        const scope = url.searchParams.get('scope')
        const owner = url.searchParams.get('team_id')
        const matching = storages.filter(item => item.scope === scope && (scope !== 'team' || item.team_id === owner))
        await route.fulfill({ json: { storages: matching, total: matching.length } })
      }
      return
    }
    if (pathname.endsWith('/storages/shared')) {
      expect(['PUT', 'PATCH']).toContain(method)
      Object.assign(shared, request.postDataJSON())
      await route.fulfill({ json: shared })
      return
    }
    if (pathname.endsWith(`/session-profiles/${profileId}`)) {
      if (method !== 'GET') {
        profileSaves++
        profile = { ...profile, ...request.postDataJSON() }
      }
      await route.fulfill({ json: profile })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/settings/personal/sessions')
  await page.getByRole('link', { name: 'Storage', exact: true }).click()
  await expect(page).toHaveURL('/settings/personal/storages')
  await expect(page.getByRole('heading', { name: 'Personal data' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Team data' })).toHaveCount(0)

  await page.goto(`/settings/team/${encodeURIComponent(teamId)}/storages`)
  await expect(page.getByRole('link', { name: 'Storage', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('heading', { name: 'Team data' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Personal data' })).toHaveCount(0)
  await page.getByRole('button', { name: '編集', exact: true }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('名前').fill('Shared dataset')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'Shared dataset' })).toBeVisible()

  await page.goto(`/session-profiles/${profileId}?section=storages`)
  const stateStorage = page.getByRole('combobox', { name: '保存先Storage', exact: true })
  const firstMount = page.getByRole('group', { name: 'Storage 1' })
  await expect(stateStorage).toContainText('Shared dataset')
  await expect(stateStorage).not.toContainText('Personal data')
  await firstMount.getByRole('button', { name: '選択中の Storage を編集' }).click()
  await dialog.getByLabel('名前').fill('Renamed from profile')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  await expect(stateStorage).toContainText('Renamed from profile')
  await expect(firstMount.getByRole('combobox', { name: 'Storage', exact: true })).toHaveValue('shared')
  expect(profileSaves).toBe(0)

  await page.getByRole('button', { name: '新しい Storage を作成', exact: true }).click()
  await dialog.getByLabel('名前').fill('Profile data')
  await dialog.getByLabel('説明').fill('Created in the profile')
  await dialog.getByRole('button', { name: '保存', exact: true }).click()
  const newMount = page.getByRole('group', { name: 'Storage 2' })
  await expect(newMount.getByRole('combobox', { name: 'Storage', exact: true })).toHaveValue('new-storage')
  await newMount.getByLabel('マウント先', { exact: true }).fill('/other')
  await stateStorage.selectOption('new-storage')
  expect(profileSaves).toBe(0)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect.poll(() => profileSaves).toBe(1)
  expect(profile.config.params.storages).toEqual(expect.arrayContaining([
    expect.objectContaining({ storage_id: 'shared', mount_path: '/data' }),
    expect.objectContaining({ storage_id: 'new-storage', mount_path: '/other' }),
  ]))
  expect(profile.config.session_state.storage_id).toBe('new-storage')
  expect(storages.find(item => item.id === 'new-storage')?.description).toBe('Created in the profile')
})
