import { expect, test } from '@playwright/test'

test('addon runs in a trusted capability shell @addon-trusted-shell', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])

  await page.route('**/api/v1/addon-catalog', route => route.fulfill({
    json: {
      addons: [{
        name: 'review', display_name: 'Review addon', description: 'E2E trusted shell fixture', publisher: 'E2E',
        ui_origin: 'https://addon.example.test', revision: 'fixture', entry_url: '/addons/review', capabilities: [],
      }],
    },
  }))
  await page.route('**/api/v1/addon-catalog/review/validate-manifest', route => route.fulfill({ json: { valid: true, revision: 'fixture', manifest_digest: 'approved' } }))
  await page.route('https://addon.example.test/', route => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><body><p id="status">waiting</p><script>
      addEventListener('message', event => {
        if (event.data?.type === 'ccplant.addon.ready') {
          parent.postMessage({version: 1, addon: 'review', request_id: 'e2e-request', action: 'instance.start', payload: {}}, '${frontendOrigin}')
        }
        if (event.data?.request_id === 'e2e-request' && event.data?.ok) {
          document.querySelector('#status').textContent = 'instance:' + event.data.result.instance_id
        }
      })
    </script></body>`,
  }))

  await page.goto('/addons/review')
  await expect(page.getByText(/分離実行中/)).toHaveCount(0)
  await expect(page.getByText(/このaddonは次の操作だけを要求できます/)).toHaveCount(0)

  const iframe = page.locator('iframe[title="Review addon"]')
  await expect(iframe).toHaveAttribute('sandbox', 'allow-scripts allow-same-origin')
  await expect(iframe).toHaveAttribute('referrerpolicy', 'no-referrer')
  await expect(iframe).toHaveAttribute('allow', '')
  await expect(page.frameLocator('iframe[title="Review addon"]').locator('#status')).toHaveText(/^instance:[0-9a-f-]+$/)
})

test('addon shell rejects a same-origin application @addon-trusted-shell', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({
    json: {
      addons: [{
        name: 'unsafe', display_name: 'Unsafe addon', ui_origin: frontendOrigin,
        revision: 'fixture', entry_url: '/addons/unsafe', access: 'authenticated', capabilities: [],
      }],
    },
  }))
  await page.goto('/addons/unsafe')
  await expect(page.getByRole('heading', { name: 'Addonを開けません' })).toBeVisible()
  await expect(page.getByText('Addonはccplantと別originで配信する必要があります')).toBeVisible()
  await expect(page.locator('iframe')).toHaveCount(0)
})

test('team addon broker pins resource creation to its registered team @addon-trusted-shell', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  const addonOrigin = 'https://team-addon.example.test'
  const addonName = 'ta-0123456789abcdef0123456789abcdef'
  const scheduleRequests: Array<Record<string, unknown>> = []
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({
    json: { addons: [{
      name: addonName, display_name: 'Team addon', ui_origin: addonOrigin, revision: 'fixture', entry_url: `/addons/${addonName}`,
      access: 'authenticated', scope: 'team', team_id: 'acme/platform', capabilities: ['schedules.create'],
      tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] },
    }] },
  }))
  await page.route(`**/api/v1/addon-catalog/${addonName}/validate-manifest`, route => route.fulfill({ json: { valid: true, revision: 'fixture', manifest_digest: 'approved' } }))
  await page.route('**/api/v1/schedules', async route => {
    const input = route.request().postDataJSON() as Record<string, unknown>
    scheduleRequests.push(input)
    await route.fulfill({ status: 201, json: { ...input, id: 'schedule-team', status: 'active', created_at: '', updated_at: '' } })
  })
  await page.route(`${addonOrigin}/`, route => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><body><p id="status">waiting</p><script>
      let instance
      addEventListener('message', event => {
        const message = event.data
        if (message?.type === 'ccplant.addon.ready') {
          document.querySelector('#status').textContent = message.scope + ':' + message.team_id
          parent.postMessage({version: 1, addon: '${addonName}', request_id: 'start', action: 'instance.start', payload: {}}, '${frontendOrigin}')
        } else if (message?.request_id === 'start' && message.ok) {
          instance = message.result.instance_id
          parent.postMessage({version: 1, addon: '${addonName}', request_id: 'escape', action: 'schedules.create', payload: {instance_id: instance, component: 'escape', resource: {name: 'Escape', cron_expr: '0 9 * * *', scope: 'user'}}}, '${frontendOrigin}')
        } else if (message?.request_id === 'escape' && !message.ok && message.error?.code === 'scope_boundary') {
          parent.postMessage({version: 1, addon: '${addonName}', request_id: 'create', action: 'schedules.create', payload: {instance_id: instance, component: 'review', resource: {name: 'Review', cron_expr: '0 9 * * *', labels: {environment: 'production', repository: 'acme/service'}}}}, '${frontendOrigin}')
        } else if (message?.request_id === 'create' && message.ok) {
          parent.postMessage({version: 1, addon: '${addonName}', request_id: 'hidden', action: 'schedules.create', payload: {instance_id: instance, component: 'hidden', resource: {name: 'Hidden', cron_expr: '0 9 * * *', labels: {confidential: 'blocked'}}}}, '${frontendOrigin}')
        } else if (message?.request_id === 'hidden' && !message.ok) {
          document.querySelector('#status').textContent = message.error.code
        }
      })
    </script></body>`,
  }))

  await page.goto(`/addons/${addonName}`)
  await expect(page.frameLocator('iframe[title="Team addon"]').locator('#status')).toHaveText('tag_denied')
  expect(scheduleRequests).toHaveLength(1)
  expect(scheduleRequests[0]).toMatchObject({ scope: 'team', team_id: 'acme/platform', labels: { environment: 'staging', repository: 'acme/service' } })
})

test('addon shell blocks a changed permission manifest until reapproval @addon-trusted-shell', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({
    json: { addons: [{
      name: 'changed', display_name: 'Changed addon', ui_origin: 'https://changed-addon.example.test',
      revision: 'fixture', entry_url: '/addons/changed', access: 'authenticated', capabilities: ['schedules.read'],
    }] },
  }))
  await page.route('**/api/v1/addon-catalog/changed/validate-manifest', route => route.fulfill({
    status: 409,
    json: { message: 'addon permissions changed and must be approved again' },
  }))

  await page.goto('/addons/changed')
  await expect(page.getByRole('heading', { name: 'Addonを開けません' })).toBeVisible()
  await expect(page.getByText(/approved again/)).toBeVisible()
  await expect(page.locator('iframe')).toHaveCount(0)
})
