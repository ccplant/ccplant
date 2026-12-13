import { expect, test } from '@playwright/test'

test('resource primitives and addon appearance share semantic tokens @design-system', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  const addonOrigin = 'https://design-system-addon.example.test'
  const addon = {
    name: 'design-system-fixture', display_name: 'Design system fixture',
    description: 'Shared resource row fixture', publisher: 'E2E', ui_origin: addonOrigin,
    entry_url: '/addons/design-system-fixture', access: 'authenticated', capabilities: ['schedules.read'],
  }

  const authCookie = { name: 'agentapi_token', value: process.env.E2E_AUTH_COOKIE || 'design-system-e2e-fixture', url: frontendOrigin }
  await page.context().addCookies([authCookie])
  await page.route('**/api/v1/addon-catalog*', route => {
    if (route.request().url().includes('validate-manifest')) return route.fulfill({ json: { valid: true, manifest_digest: 'approved' } })
    return route.fulfill({ json: { addons: [addon] } })
  })
  await page.route('**/api/v1/team-addons*', route => route.fulfill({ json: { addons: [] } }))
  await page.route('**/api/user/info', route => route.fulfill({ json: { proxy: { teams: [], team_principals: [], repositories: [] } } }))
  await page.route(`${addonOrigin}/`, route => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><html><body><output id="appearance">waiting</output><script>
      addEventListener('message', event => {
        if (event.origin !== ${JSON.stringify(frontendOrigin)} || event.source !== parent) return;
        const appearance = event.data && event.data.appearance;
        if (!appearance || appearance.version !== 1) return;
        for (const [name, value] of Object.entries(appearance.tokens)) document.documentElement.style.setProperty(name, value);
        document.documentElement.dataset.theme = appearance.color_scheme;
        document.querySelector('#appearance').textContent = [appearance.version, appearance.color_scheme, appearance.tokens['--cc-color-accent'] ? 'accent' : 'missing'].join(':');
      });
    </script></body></html>`,
  }))

  await page.goto('/addons')
  const list = page.locator('.cc-resource-list[aria-label="利用可能なaddon"]')
  await expect(list).toHaveClass(/cc-resource-list/)
  await expect(list.locator('.cc-resource-row')).toHaveCount(1)
  await expect(list.getByRole('link', { name: '開く' })).toHaveClass(/cc-action--primary/)
  await expect(list.locator('.cc-tag')).toHaveText('schedules.read')

  await expect(list.getByRole('link', { name: '開く' })).toHaveAttribute('href', addon.entry_url)
  await page.context().addCookies([authCookie])
  await page.goto(addon.entry_url)
  const appearance = page.frameLocator(`iframe[title="${addon.display_name}"]`).locator('#appearance')
  await expect(appearance).toHaveText(/^1:light:accent$/)
})
