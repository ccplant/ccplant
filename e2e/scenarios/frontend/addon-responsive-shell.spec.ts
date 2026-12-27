import { expect, test } from '@playwright/test'

test('addon keeps ccplant navigation at desktop and mobile sizes @addon-responsive-shell', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  const addonOrigin = 'https://responsive-addon.example.test'
  const addon = {
    name: 'responsive-review',
    display_name: 'Responsive review addon',
    description: 'Responsive shell fixture',
    publisher: 'E2E',
    ui_origin: addonOrigin,
    revision: 'fixture', entry_url: '/addons/responsive-review',
    capabilities: [],
  }

  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-responsive-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/addon-catalog*', route => route.fulfill({ json: { addons: [addon] } }))
  await page.route('**/api/v1/addon-catalog/responsive-review/validate-manifest', route => route.fulfill({ json: { valid: true, revision: 'fixture', manifest_digest: 'approved' } }))
  await page.route('**/api/user/info', route => route.fulfill({ json: { proxy: { teams: [], team_principals: [], repositories: [] } } }))
  await page.route(`${addonOrigin}/`, route => route.fulfill({
    contentType: 'text/html',
    body: '<!doctype html><html><body><main id="addon-content">addon content</main></body></html>',
  }))

  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/addons/responsive-review')

  const heading = page.getByRole('heading', { name: addon.display_name })
  const sidebar = page.locator('aside')
  const frame = page.locator(`iframe[title="${addon.display_name}"]`)
  await expect(heading).toBeVisible()
  await expect(page.getByRole('button', { name: 'メニュー' })).toBeVisible()
  await expect(sidebar).toBeVisible()
  await expect(sidebar.getByRole('button', { name: new RegExp(addon.display_name) })).toBeVisible()
  await expect(page.frameLocator(`iframe[title="${addon.display_name}"]`).locator('#addon-content')).toHaveText('addon content')

  const desktopFrame = await frame.boundingBox()
  const desktopHeading = await heading.boundingBox()
  expect(desktopFrame).not.toBeNull()
  expect(desktopHeading).not.toBeNull()
  expect(desktopFrame!.x).toBeGreaterThanOrEqual(256)
  expect(desktopFrame!.y).toBeGreaterThan(desktopHeading!.y + desktopHeading!.height)
  expect(desktopFrame!.height).toBeLessThan(800)

  await page.setViewportSize({ width: 390, height: 844 })
  await expect(heading).toBeVisible()
  await expect(page.getByRole('button', { name: 'メニュー' })).toBeVisible()
  await expect.poll(() => sidebar.evaluate(el => el.getBoundingClientRect().right)).toBeLessThanOrEqual(0)
  await expect(page.locator('main > div').first().getByRole('button', { name: new RegExp(addon.display_name) })).toBeInViewport()
  await expect(frame).toBeVisible()

  const mobileFrame = await frame.boundingBox()
  const mobileHeading = await heading.boundingBox()
  expect(mobileFrame).not.toBeNull()
  expect(mobileHeading).not.toBeNull()
  expect(mobileFrame!.x).toBe(0)
  expect(mobileFrame!.width).toBe(390)
  expect(mobileFrame!.y).toBeGreaterThan(mobileHeading!.y + mobileHeading!.height)
  expect(mobileFrame!.height).toBeLessThan(844)
})
