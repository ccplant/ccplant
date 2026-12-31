/** @vitest-environment happy-dom */
import { render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import AdminUsagePage from '../admin/usage/page'
import UsagePage from '../settings/personal/usage/page'
import { UsageFeaturesContext } from './UsageFeaturesContext'

vi.mock('../settings/SettingsScopeContext', () => ({
  useSettingsScope: () => ({ scopeKind: 'team', scopeId: 'acme/platform' }),
}))

afterEach(() => vi.restoreAllMocks())

it('opens runtime directly with the selected team when models are disabled', async () => {
  const request = vi.spyOn(globalThis, 'fetch').mockResolvedValue(Response.json({
    available_pools: [], summary: { sessions: 0, runtime_seconds: 0, running_seconds: 0 },
  }))
  render(<UsageFeaturesContext.Provider value={{ model: false, runtime: true }}>
    <UsagePage />
  </UsageFeaturesContext.Provider>)
  await screen.findByText(/セッション稼働データはありません/)
  expect(request).toHaveBeenCalledTimes(1)
  const url = new URL(String(request.mock.calls[0][0]), 'https://example.org')
  expect(url.pathname).toBe('/api/v1/session-usage/dashboard')
  expect(url.searchParams.get('team_id')).toBe('acme/platform')
  expect(screen.queryByText('Parquet')).toBeNull()
})

it('retains model totals and reports an unexpected admin dashboard 404', async () => {
  vi.spyOn(globalThis, 'fetch').mockImplementation(async input =>
    String(input).includes('/admin/session-usage/')
      ? new Response(null, { status: 404 })
      : Response.json({ by_model: [], input_tokens: 12, output_tokens: 0, cached_input_tokens: 0, cache_creation_tokens: 0 })
  )
  render(<AdminUsagePage />)
  await screen.findByText('合計 12 tokens')
  expect(screen.getByRole('alert')).toHaveTextContent('取得できませんでした')
})
