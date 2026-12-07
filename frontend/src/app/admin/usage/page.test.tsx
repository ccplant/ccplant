/**
 * @vitest-environment happy-dom
 */
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import AdminUsagePage from './page'

const tokenResponse = {
  events: 12,
  input_tokens: 1_000,
  output_tokens: 200,
  cached_input_tokens: 300,
  cache_creation_tokens: 0,
  reasoning_tokens: 50,
  by_model: [
    { key: 'gpt-test', events: 12, input_tokens: 1_000, output_tokens: 200, cached_input_tokens: 300, cache_creation_tokens: 0, reasoning_tokens: 50 },
  ],
}
const runtimeResponse = {
  from: '2026-11-07T00:00:00Z', to: '2026-12-07T00:00:00Z', as_of: '2026-12-07T00:00:00Z', is_partial: false, timezone: 'UTC',
  summary: { runtime_seconds: 7200, running_seconds: 3600, suspended_seconds: 600, sessions: 12, peak_concurrent: 3 },
  trend: [{ start: '2026-12-06T00:00:00Z', sessions: 12, runtime_seconds: 7200, running_seconds: 3600, suspended_seconds: 600, peak_concurrent: 3 }],
}

const mockResponses = () => vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
  const url = String(input)
  return new Response(JSON.stringify(url.includes('/admin/session-usage/dashboard') ? runtimeResponse : tokenResponse), { status: 200 })
})

describe('AdminUsagePage', () => {
  afterEach(() => vi.restoreAllMocks())

  it('loads the system aggregate without requesting or rendering tenant dimensions', async () => {
    const fetchMock = mockResponses()
    render(<AdminUsagePage />)

    expect(await screen.findByText('gpt-test')).toBeInTheDocument()
    expect(screen.getAllByText('12')).toHaveLength(2)
    expect(screen.getByText(/チーム名・チーム ID・ユーザー・セッション・実行プール別/)).toBeInTheDocument()
    const requestedURL = String(fetchMock.mock.calls[0][0])
    expect(requestedURL).toContain('/api/v1/admin/session-usage/dashboard?from=')
    expect(requestedURL).not.toContain('team_id')
    expect(requestedURL).not.toContain('session_id')
  })

  it('reloads the aggregate when the range changes', async () => {
    const fetchMock = mockResponses()
    render(<AdminUsagePage />)
    await screen.findByText('gpt-test')

    fireEvent.change(screen.getByRole('combobox', { name: '集計期間' }), { target: { value: '7d' } })
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(4))
  })
})
