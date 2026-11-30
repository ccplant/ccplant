import { describe, expect, it } from 'vitest'
import { initialSessionProgressState, isSnapshotCurrent, transitionSessionProgress } from './sessionProgressMachine'

const started = () => transitionSessionProgress(initialSessionProgressState, { type: 'start', owner: 'session-a' })

describe('session progress state machine', () => {
  it('does not let an older list snapshot overwrite a newer SSE terminal result', () => {
    const latest = Date.parse('2026-01-01T00:00:02Z')
    expect(isSnapshotCurrent('2026-01-01T00:00:01Z', latest)).toBe(false)
    expect(isSnapshotCurrent('2026-01-01T00:00:02Z', latest)).toBe(true)
  })
  it('accepts only the current owner and generation', () => {
    const state = started()
    expect(transitionSessionProgress(state, { type: 'creationSucceeded', owner: 'session-b', generation: 1 })).toBe(state)
    expect(transitionSessionProgress(state, { type: 'creationSucceeded', owner: 'session-a', generation: 0 })).toBe(state)
  })

  it('fences delayed terminal and stream events after a reconnect generation is replaced', () => {
    const first = started()
    const second = transitionSessionProgress(first, { type: 'start', owner: 'session-b' })
    const lateSuccess = transitionSessionProgress(second, { type: 'creationSucceeded', owner: 'session-a', generation: 1 })
    const lateOpen = transitionSessionProgress(lateSuccess, { type: 'streamConnected', owner: 'session-a', generation: 1 })
    const lateFailure = transitionSessionProgress(lateOpen, { type: 'creationFailed', owner: 'session-a', generation: 1, error: 'late' })
    expect(lateFailure).toBe(second)
  })

  it('keeps creation completion terminal when a late failure races it', () => {
    const state = started()
    const completed = transitionSessionProgress(state, { type: 'creationSucceeded', owner: 'session-a', generation: 1 })
    expect(transitionSessionProgress(completed, { type: 'creationFailed', owner: 'session-a', generation: 1, error: 'late' })).toBe(completed)
  })

  it('keeps creation failure terminal when a late success races it', () => {
    const state = started()
    const failed = transitionSessionProgress(state, { type: 'creationFailed', owner: 'session-a', generation: 1, error: 'failed' })
    expect(transitionSessionProgress(failed, { type: 'creationSucceeded', owner: 'session-a', generation: 1 })).toBe(failed)
  })

  it('requires reconnecting before a disconnected stream becomes connected', () => {
    const connected = transitionSessionProgress(started(), { type: 'streamConnected', owner: 'session-a', generation: 1 })
    const disconnected = transitionSessionProgress(connected, { type: 'streamDisconnected', owner: 'session-a', generation: 1 })
    expect(transitionSessionProgress(disconnected, { type: 'streamConnected', owner: 'session-a', generation: 1 })).toBe(disconnected)
    const reconnecting = transitionSessionProgress(disconnected, { type: 'streamConnecting', owner: 'session-a', generation: 1 })
    expect(transitionSessionProgress(reconnecting, { type: 'streamConnected', owner: 'session-a', generation: 1 }).stream).toBe('connected')
  })

  it('rejects stale and equal-time runtime events', () => {
    const state = started()
    const running = transitionSessionProgress(state, { type: 'runtimeStatus', owner: 'session-a', generation: 1, status: 'running', timestamp: '2026-01-01T00:00:02Z' })
    expect(transitionSessionProgress(running, { type: 'runtimeStatus', owner: 'session-a', generation: 1, status: 'stable', timestamp: '2026-01-01T00:00:01Z' })).toBe(running)
  })

  it('does not revive a terminal runtime error', () => {
    const state = started()
    const failed = transitionSessionProgress(state, { type: 'runtimeStatus', owner: 'session-a', generation: 1, status: 'error', timestamp: '2026-01-01T00:00:01Z' })
    expect(transitionSessionProgress(failed, { type: 'runtimeStatus', owner: 'session-a', generation: 1, status: 'stable', timestamp: '2026-01-01T00:00:02Z' })).toBe(failed)
  })
})
