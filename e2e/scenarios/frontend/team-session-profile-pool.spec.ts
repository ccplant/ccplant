import { expect, test } from '@playwright/test'

test('team session profile lists pools available to its team @team-session-profile-pool', async ({ page }, testInfo) => {
  const principalID = 'profile-pool-ui-e2e'
  const teamID = 'acme/platform'
  const profileID = 'team-profile-e2e'
  let requestedTeamID: string | null = null
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin

  await page.context().addCookies([{ name: 'agentapi_token', value: 'profile-pool-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    const requestURL = new URL(route.request().url())
    const path = requestURL.pathname

    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: principalID, username: principalID, teams: [teamID], team_principals: [{ team_id: teamID, name: 'Platform Team' }] } })
      return
    }
    if (path.endsWith(`/session-profiles/${profileID}`)) {
      await route.fulfill({ json: { id: profileID, name: 'Team profile', scope: 'team', team_id: teamID, created_at: '2026-12-11T00:00:00Z', updated_at: '2026-12-11T00:00:00Z', config: {} } })
      return
    }
    if (path.endsWith('/available-session-pools')) {
      requestedTeamID = requestURL.searchParams.get('team_id')
      await route.fulfill({ json: { session_pools: requestedTeamID === teamID ? [{ name: 'team-linux', enabled: true }] : [] } })
      return
    }
    if (path.endsWith('/sandbox-policies')) {
      await route.fulfill({ json: { sandbox_policies: [] } })
      return
    }
    if (path.endsWith('/session-profiles')) {
      await route.fulfill({ json: { session_profiles: [] } })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto(`/session-profiles/${profileID}?section=pool`)

  await expect(page.getByRole('heading', { name: 'Team profile' })).toBeVisible()
  await expect(page.getByLabel('Session Runner Pool')).toContainText('team-linux')
  expect(requestedTeamID).toBe(teamID)
})
