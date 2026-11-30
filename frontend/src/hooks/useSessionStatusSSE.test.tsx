import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { AgentAPIProxyClient, ProxySessionStatusEvent } from '../lib/agentapi-proxy-client'
import { useSessionStatusSSE } from './useSessionStatusSSE'

type Subscription = {
  event: (event: ProxySessionStatusEvent) => void
  error: () => void
  source: EventSource
}

function fakeClient(subscriptions: Subscription[]): AgentAPIProxyClient {
  return {
    subscribeToSessionsStatusEvents(event: Subscription['event'], error: Subscription['error']) {
      const source = { close: vi.fn(), onopen: null } as unknown as EventSource
      subscriptions.push({ event, error, source })
      return source
    },
  } as unknown as AgentAPIProxyClient
}

afterEach(() => vi.useRealTimers())

describe('useSessionStatusSSE ownership and ordering', () => {
  it('ignores an old connection after reconnect and rejects stale session timestamps', () => {
    vi.useFakeTimers()
    const subscriptions: Subscription[] = []
    const onStatusChange = vi.fn()
    const onConnectionChange = vi.fn()
    const client = fakeClient(subscriptions)
    const hook = renderHook(() => useSessionStatusSSE({ client, onStatusChange, onConnectionChange }))

    expect(subscriptions).toHaveLength(1)
    act(() => subscriptions[0].error())
    act(() => vi.advanceTimersByTime(1000))
    expect(subscriptions).toHaveLength(2)

    act(() => {
      subscriptions[0].event({ session_id: 's', status: 'error', timestamp: '2026-01-01T00:00:03Z' })
      subscriptions[0].source.onopen?.(new Event('open'))
      subscriptions[1].source.onopen?.(new Event('open'))
      subscriptions[1].event({ session_id: 's', status: 'active', timestamp: '2026-01-01T00:00:02Z' })
      subscriptions[1].event({ session_id: 's', status: 'error', timestamp: '2026-01-01T00:00:01Z' })
    })

    expect(onStatusChange).toHaveBeenCalledTimes(1)
    expect(onStatusChange.mock.calls[0][0].status).toBe('active')
    expect(onConnectionChange.mock.calls.filter(([connected]) => connected)).toHaveLength(1)
    hook.unmount()
  })

  it('ignores delayed terminal events after cleanup', () => {
    const subscriptions: Subscription[] = []
    const onStatusChange = vi.fn()
    const hook = renderHook(() => useSessionStatusSSE({ client: fakeClient(subscriptions), onStatusChange }))
    hook.unmount()
    act(() => subscriptions[0].event({ session_id: 's', status: 'error', timestamp: '2026-01-01T00:00:01Z' }))
    expect(onStatusChange).not.toHaveBeenCalled()
  })
})
