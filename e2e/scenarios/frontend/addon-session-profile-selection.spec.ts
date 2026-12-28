import { expect, test } from '@playwright/test'

test('addon broker exposes selection-safe team profiles and applies the selected profile @addon-session-profile-selection', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  const addonOrigin = 'https://profile-addon.example.test'
  const addonName = 'ta-11111111111111111111111111111111'
  const webhookRequests: Array<Record<string, unknown>> = []
  const pageErrors: string[] = []
  let profileRequestURL = ''
  page.on('pageerror', error => pageErrors.push(error.message))

  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-profile-e2e-fixture', url: frontendOrigin }])
  await page.route(/\/api\/v1\/addon-catalog(?:\?.*)?$/, route => route.fulfill({
    json: { addons: [{
      name: addonName,
      display_name: 'Profile review addon',
      ui_origin: addonOrigin,
      revision: 'fixture', entry_url: `/addons/${addonName}`,
      access: 'authenticated',
      scope: 'team',
      team_id: 'acme/platform',
      capabilities: ['session-profiles.read', 'webhooks.create'],
      tag_policy: { visible_keys: ['repository'] },
    }] },
  }))
  await page.route(`**/api/v1/addon-catalog/${addonName}/validate-manifest`, route => route.fulfill({ json: { valid: true, revision: 'fixture', manifest_digest: 'approved' } }))
  await page.route(/\/api\/v1\/session-profiles(?:\?.*)?$/, route => {
    profileRequestURL = route.request().url()
    return route.fulfill({ json: { session_profiles: [
      {
        id: 'profile-safe', name: 'Code review', description: 'Review runtime', scope: 'team', team_id: 'acme/platform', is_default: true,
        config: { environment: { TOKEN: 'must-not-cross' }, secret_ids: ['secret-id'], system_prompt: 'private prompt' },
        created_at: '2026-12-12T00:00:00Z', updated_at: '2026-12-12T00:00:00Z',
      },
      { id: 'profile-other', name: 'Other team', scope: 'team', team_id: 'acme/other', created_at: '', updated_at: '' },
    ] } })
  })
  await page.route(/\/api\/v1\/webhooks(?:\?.*)?$/, async route => {
    const input = route.request().postDataJSON() as Record<string, unknown>
    webhookRequests.push(input)
    await route.fulfill({ status: 201, json: { ...input, id: 'webhook-review', status: 'active', has_secret: true, created_at: '', updated_at: '' } })
  })
  await page.route(`${addonOrigin}/`, route => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><body><pre id="result">waiting</pre><script>
      const send = (request_id, action, payload = {}) => parent.postMessage({version: 1, addon: '${addonName}', request_id, action, payload}, '${frontendOrigin}')
      let instance
      addEventListener('message', event => {
        const message = event.data
        if (message?.type === 'ccplant.addon.ready') {
          document.querySelector('#result').textContent = 'ready'
          send('profiles', 'profiles.list')
        }
        else if (message?.request_id === 'profiles' && message.ok) {
          document.querySelector('#result').textContent = JSON.stringify(message.result)
          send('start', 'instance.start')
        } else if (message?.request_id === 'profiles') {
          document.querySelector('#result').textContent = 'profile-error:' + message.error?.code + ':' + message.error?.message
        } else if (message?.request_id === 'start' && message.ok) {
          instance = message.result.instance_id
          send('create', 'webhooks.create', {instance_id: instance, component: 'github-code-review', resource: {
            name: 'acme/service code review', type: 'github', labels: {repository: 'acme/service'},
            github: {allowed_events: ['pull_request'], allowed_repositories: ['acme/service']},
            triggers: [{name: 'PR created', conditions: {github: {events: ['pull_request'], actions: ['opened'], repositories: ['acme/service']}}, session_config: {session_profile_id: 'profile-safe', params: {message: '/review-pr', oneshot: true}}}],
          }})
        } else if (message?.request_id === 'create') document.querySelector('#result').dataset.created = String(message.ok)
      })
    </script></body>`,
  }))

  await page.goto(`/addons/${addonName}`)
  const result = page.frameLocator('iframe[title="Profile review addon"]').locator('#result')
  await page.waitForTimeout(500)
  expect(pageErrors).toEqual([])
  await expect(result).toHaveAttribute('data-created', 'true')
  const disclosed = await result.textContent()
  expect(JSON.parse(disclosed || '{}')).toEqual({ session_profiles: [{
    id: 'profile-safe', name: 'Code review', description: 'Review runtime', scope: 'team', team_id: 'acme/platform', is_default: true,
  }] })
  expect(disclosed).not.toContain('must-not-cross')
  expect(disclosed).not.toContain('secret-id')
  expect(disclosed).not.toContain('private prompt')
  const profileQuery = new URL(profileRequestURL).searchParams
  expect(profileQuery.get('scope')).toBe('team')
  expect(profileQuery.get('team_id')).toBe('acme/platform')
  expect(webhookRequests).toHaveLength(1)
  expect(pageErrors).toEqual([])
  expect(webhookRequests[0]).toMatchObject({
    scope: 'team', team_id: 'acme/platform', labels: { repository: 'acme/service' },
    triggers: [{ session_config: { session_profile_id: 'profile-safe', params: { message: '/review-pr', oneshot: true } } }],
  })
})
