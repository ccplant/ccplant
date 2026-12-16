import { expect, test } from '@playwright/test'

test('resource primitives and addon appearance share semantic tokens @design-system', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  const addonOrigin = 'https://addon.example.test'
  const addon = {
    name: 'design-system-fixture', display_name: 'Design system fixture',
    description: 'Shared resource row fixture', publisher: 'E2E', ui_origin: addonOrigin,
    entry_url: '/addons/design-system-fixture', access: 'authenticated', capabilities: ['schedules.read'],
  }

  const authCookie = { name: 'agentapi_token', value: process.env.E2E_AUTH_COOKIE || 'design-system-e2e-fixture', url: frontendOrigin }
  await page.context().addCookies([authCookie])
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({ json: { addons: [addon] } }))
  await page.route('**/api/v1/addon-catalog/design-system-fixture/validate-manifest', route => route.fulfill({ json: { valid: true, manifest_digest: 'approved' } }))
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

test('workspace and storage screens use the shared resource language @design-system', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  const authCookie = { name: 'agentapi_token', value: process.env.E2E_AUTH_COOKIE || 'design-system-e2e-fixture', url: frontendOrigin }
  await page.context().addCookies([authCookie])
  await page.route('**/api/user/info', route => route.fulfill({ json: { proxy: { teams: [], team_principals: [], repositories: [] } } }))
  await page.route('**/api/v1/team-addons*', route => route.fulfill({ json: { addons: [] } }))
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({ json: { addons: [] } }))
  await page.route('**/api/v1/workspaces*', route => route.fulfill({ json: { workspaces: [{
    id: 'workspace-e2e', source_session_id: 'session-e2e', snapshot_id: 'snapshot-e2e', name: 'Release workspace',
    description: 'Preview fixture', owner_user_id: 'e2e', scope: 'user', status: 'ready',
    created_at: '2026-12-01T00:00:00Z', use_count: 2, tags: { purpose: 'release' },
  }] } }))
  await page.route('**/api/v1/storages*', route => route.fulfill({ json: { storages: [{
    id: 'storage-e2e', name: 'Shared artifacts', description: 'Preview fixture', kind: 'object_snapshot',
    state: 'ready', revision: 4, file_count: 12, updated_at: '2026-12-01T00:00:00Z', scope: 'user',
  }] } }))
  await page.route('**/api/v1/schedules*', route => route.fulfill({ json: { schedules: [] } }))
  await page.route('**/api/v1/webhooks*', route => route.fulfill({ json: { webhooks: [] } }))

  await page.setViewportSize({ width: 390, height: 844 })
  await page.emulateMedia({ colorScheme: 'dark' })
  await page.goto('/workspaces')
  const workspaces = page.locator('.cc-resource-list[aria-label="保存済みワークスペース"]')
  await expect(workspaces.locator('.cc-resource-row')).toHaveCount(1)
  await expect(workspaces.locator('.cc-status')).toHaveText('利用可能')
  await expect(workspaces.getByRole('button', { name: '使用する' })).toHaveClass(/cc-action--primary/)
  await expect(page.getByRole('button', { name: '更新', exact: true })).toHaveCount(0)

  const mobileLanguage = await page.locator('.cc-page').evaluate((root) => {
    const list = root.querySelector<HTMLElement>('.cc-resource-list')!
    const row = root.querySelector<HTMLElement>('.cc-resource-row')!
    const content = root.querySelector<HTMLElement>('.cc-resource-row__content')!
    const actions = root.querySelector<HTMLElement>('.cc-resource-row__actions')!
    const primary = root.querySelector<HTMLElement>('.cc-action--primary')!
    const contentBox = content.getBoundingClientRect()
    const actionsBox = actions.getBoundingClientRect()
    return {
      canvas: getComputedStyle(root).backgroundColor,
      surface: getComputedStyle(list).backgroundColor,
      radius: getComputedStyle(list).borderRadius,
      rowColumns: getComputedStyle(row).gridTemplateColumns.split(' ').length,
      actionsFollowContent: actionsBox.top >= contentBox.bottom,
      primaryHeight: primary.getBoundingClientRect().height,
    }
  })
  expect(mobileLanguage).toEqual({
    canvas: 'rgb(17, 24, 39)',
    surface: 'rgb(31, 41, 55)',
    radius: '10px',
    rowColumns: 1,
    actionsFollowContent: true,
    primaryHeight: 44,
  })

  await page.goto('/storages')
  const storages = page.locator('.cc-resource-list[aria-label="Storage一覧"]')
  await expect(storages.locator('.cc-resource-row')).toHaveCount(1)
  await expect(storages.locator('.cc-status')).toHaveText('利用可能')
  await expect(page.getByRole('button', { name: '新しい Storage' })).toHaveClass(/cc-action--primary/)

  await page.setViewportSize({ width: 1280, height: 900 })
  for (const resource of [
    { path: '/storages', create: '新しい Storage' },
    { path: '/chats', create: '新しいセッション' },
    { path: '/schedules', create: '新しいスケジュール' },
    { path: '/webhooks', create: '新しいWebhook' },
    { path: '/slackbots', create: '新しいSlackbot' },
    { path: '/session-profiles', create: '新しいプロファイル' },
    { path: '/sandbox-policies', create: '新しいポリシー' },
  ]) {
    await page.goto(resource.path)
    const sidebar = page.locator('.cc-resource-sidebar')
    const actionBar = page.locator('.cc-resource-page-actions')
    await expect(sidebar).toBeVisible()
    await expect(page.getByRole('button', { name: '更新', exact: true })).toHaveCount(0)
    await expect(actionBar.getByText(resource.create, { exact: true })).toHaveClass(/cc-action--primary/)
    const shell = await page.locator('.cc-resource-layout').evaluate((layout) => {
      const sidebar = layout.querySelector<HTMLElement>('.cc-resource-sidebar')!
      const main = layout.querySelector<HTMLElement>('.cc-resource-main')!
      const actions = [...layout.querySelectorAll<HTMLElement>('.cc-resource-page-actions > *')]
      return {
        sidebarWidth: sidebar.getBoundingClientRect().width,
        sidebarShrink: getComputedStyle(sidebar).flexShrink,
        mainStartsAfterSidebar: main.getBoundingClientRect().left === sidebar.getBoundingClientRect().right,
        actionOrder: actions.map(action => action.textContent?.trim()),
      }
    })
    expect(shell).toEqual({
      sidebarWidth: 320,
      sidebarShrink: '0',
      mainStartsAfterSidebar: true,
      actionOrder: [resource.create],
    })
  }

  await page.setViewportSize({ width: 390, height: 844 })
  for (const resource of [
    { path: '/storages', create: '新しい Storage' },
    { path: '/chats', create: '新しいセッション' },
    { path: '/schedules', create: '新しいスケジュール' },
    { path: '/webhooks', create: '新しいWebhook' },
    { path: '/slackbots', create: '新しいSlackbot' },
    { path: '/session-profiles', create: '新しいプロファイル' },
    { path: '/sandbox-policies', create: '新しいポリシー' },
  ]) {
    await page.goto(resource.path)
    const actionBar = page.locator('.cc-resource-page-actions')
    const createAction = actionBar.getByText(resource.create, { exact: true })
    await expect(createAction).toBeVisible()
    const mainTopPadding = await page.locator('.cc-resource-main').evaluate(main => getComputedStyle(main).paddingTop)
    expect(mainTopPadding).toBe(resource.path === '/chats' ? '8px' : '16px')
    const placement = await actionBar.evaluate((bar) => {
      const action = bar.querySelector<HTMLElement>('.cc-action--primary')!
      const barBox = bar.getBoundingClientRect()
      const actionBox = action.getBoundingClientRect()
      return {
        position: getComputedStyle(bar).position,
        rightGap: Math.round(innerWidth - barBox.right),
        bottomGap: Math.round(innerHeight - barBox.bottom),
        actionWidth: actionBox.width,
        actionHeight: actionBox.height,
        actionRadius: getComputedStyle(action).borderRadius,
        actionFontSize: getComputedStyle(action).fontSize,
        iconVisible: action.querySelector('svg')?.getBoundingClientRect().width === 16 || action.querySelector('svg')?.getBoundingClientRect().width === 18,
      }
    })
    expect(placement).toEqual({
      position: 'fixed',
      rightGap: 16,
      bottomGap: 16,
      actionWidth: 48,
      actionHeight: 48,
      actionRadius: '999px',
      actionFontSize: '0px',
      iconVisible: true,
    })
  }

  for (const path of ['/workspaces', '/integrations']) {
    await page.goto(path)
    await expect(page.getByRole('button', { name: '更新', exact: true })).toHaveCount(0)
  }

  await page.goto('/schedules')
  await page.locator('.sticky button').first().click()
  await expect(page.locator('.cc-resource-sidebar[data-open="true"]')).toBeVisible()
  await expect(page.locator('.cc-resource-sidebar__backdrop')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.locator('.cc-resource-sidebar[data-open="true"]')).toHaveCount(0)
  await expect(page.locator('.cc-resource-page-actions')).toBeVisible()
  await expect(page.locator('button.fixed.bottom-6.right-6')).toHaveCount(0)
})
