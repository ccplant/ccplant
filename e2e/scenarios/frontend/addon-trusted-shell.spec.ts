import { expect, test } from '@playwright/test'

test('addon runs in a trusted capability shell @addon-trusted-shell', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])

  await page.route('**/api/v1/addon-catalog', route => route.fulfill({
    json: {
      addons: [{
        name: 'review', display_name: 'Review addon', description: 'E2E trusted shell fixture', publisher: 'E2E',
        ui_origin: 'https://addon.example.test', entry_url: '/addons/review', capabilities: [],
      }],
    },
  }))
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
  await expect(page.getByRole('heading', { name: 'Review addon' })).toBeVisible()
  await expect(page.getByText(/分離実行中/)).toBeVisible()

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
        entry_url: '/addons/unsafe', access: 'authenticated', capabilities: [],
      }],
    },
  }))

  await page.goto('/addons/unsafe')
  await expect(page.getByRole('heading', { name: 'Addonを開けません' })).toBeVisible()
  await expect(page.getByText('Addonはccplantと別originで配信する必要があります')).toBeVisible()
  await expect(page.locator('iframe')).toHaveCount(0)
})
