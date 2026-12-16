import { expect, test } from '@playwright/test'

test('Service Worker は API と SSE を仲介せず静的資産と offline fallback だけを処理する @service-worker-routing', async ({ context, page }) => {
  test.setTimeout(180_000)
  await page.goto('/favicon.ico')
  await context.addCookies([{
    name: 'agentapi_token',
    value: 'e2e-service-worker-routing',
    url: new URL(page.url()).origin,
  }])
  await page.goto('/sw-push.js')

  await page.evaluate(async () => {
    const registrations = await navigator.serviceWorker.getRegistrations()
    await Promise.all(registrations.map(registration => registration.unregister()))
  })
  await page.reload()

  await page.evaluate(async () => {
    const registration = await navigator.serviceWorker.register('/sw-push.js', { scope: '/' })
    const worker = registration.installing ?? registration.waiting ?? registration.active
    if (worker && worker.state !== 'activated') {
      await new Promise<void>((resolve, reject) => {
        const timeout = window.setTimeout(() => reject(new Error('legacy Service Worker activation timed out')), 15_000)
        worker.addEventListener('statechange', () => {
          if (worker.state === 'activated') {
            window.clearTimeout(timeout)
            resolve()
          }
        })
      })
    }
  })
  await page.reload()
  await expect.poll(() => page.evaluate(() => navigator.serviceWorker.controller?.scriptURL.endsWith('/sw-push.js') ?? false)).toBe(true)

  await page.evaluate(async () => {
    await Promise.all(['apis', 'others', 'cross-origin'].map(async cacheName => {
      const cache = await caches.open(cacheName)
      await cache.put(`/legacy-${cacheName}`, new Response('legacy'))
    }))

    const controllerChanged = new Promise<void>((resolve, reject) => {
      // The production worker precaches all hashed build assets during install.
      // Preview edges can take tens of seconds to serve that first cold batch.
      const timeout = window.setTimeout(() => reject(new Error('PWA Service Worker activation timed out')), 90_000)
      navigator.serviceWorker.addEventListener('controllerchange', () => {
        window.clearTimeout(timeout)
        resolve()
      }, { once: true })
    })
    await navigator.serviceWorker.register('/sw.js', { scope: '/' })
    await controllerChanged
  })

  await expect.poll(() => page.evaluate(() => navigator.serviceWorker.controller?.scriptURL.endsWith('/sw.js') ?? false)).toBe(true)
  await expect.poll(() => page.evaluate(async () => {
    const keys = await caches.keys()
    return ['apis', 'others', 'cross-origin'].every(cacheName => !keys.includes(cacheName))
  })).toBe(true)

  const apiMarker = `sw-api-${Date.now()}`
  const apiResponsePromise = page.waitForResponse(response => response.url().includes(apiMarker))
  await page.evaluate(marker => fetch(`/api/config?e2e=${marker}`, {
    headers: { Accept: 'text/event-stream' },
  }).then(response => response.text()), apiMarker)
  const apiResponse = await apiResponsePromise
  expect(apiResponse.fromServiceWorker()).toBe(false)

  const streamMarker = `sw-sse-${Date.now()}`
  const streamResponsePromise = page.waitForResponse(response => response.url().includes(streamMarker))
  await page.evaluate(async marker => {
    const controller = new AbortController()
    const response = await fetch(`/api/v1/sessions/status/stream?e2e=${marker}`, {
      headers: { Accept: 'text/event-stream' },
      signal: controller.signal,
    })
    controller.abort()
    return response.status
  }, streamMarker)
  const streamResponse = await streamResponsePromise
  expect(streamResponse.fromServiceWorker()).toBe(false)

  const staticMarker = `sw-static-${Date.now()}`
  const staticResponsePromise = page.waitForResponse(response => response.url().includes(staticMarker))
  await page.evaluate(marker => fetch(`/favicon.ico?e2e=${marker}`).then(response => response.arrayBuffer()), staticMarker)
  const staticResponse = await staticResponsePromise
  expect(staticResponse.fromServiceWorker()).toBe(true)

  const loginResponsePromise = page.waitForResponse(response => new URL(response.url()).pathname === '/login')
  await page.goto('/login')
  expect((await loginResponsePromise).fromServiceWorker()).toBe(false)

  await context.setOffline(true)
  try {
    await page.goto(`/settings?offline-e2e=${Date.now()}`)
    await expect(page.getByRole('heading', { name: "You're offline" })).toBeVisible()
  } finally {
    await context.setOffline(false)
  }
})
