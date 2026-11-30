export type CreationPhase = 'idle' | 'creating' | 'completed' | 'failed'
export type StreamPhase = 'disconnected' | 'connecting' | 'connected'
export type RuntimePhase = 'unknown' | 'stable' | 'running' | 'error'

export interface SessionProgressState {
  owner: string | null
  generation: number
  creation: CreationPhase
  stream: StreamPhase
  runtime: RuntimePhase
  lastEventAt: number | null
  error?: string
}

export type SessionProgressEvent =
  | { type: 'start'; owner: string }
  | { type: 'creationSucceeded'; owner: string; generation: number }
  | { type: 'creationFailed'; owner: string; generation: number; error: string }
  | { type: 'streamConnecting'; owner: string; generation: number }
  | { type: 'streamConnected'; owner: string; generation: number }
  | { type: 'streamDisconnected'; owner: string; generation: number }
  | { type: 'runtimeStatus'; owner: string; generation: number; status: RuntimePhase; timestamp: string }

export const initialSessionProgressState: SessionProgressState = {
  owner: null,
  generation: 0,
  creation: 'idle',
  stream: 'disconnected',
  runtime: 'unknown',
  lastEventAt: null,
}

export function isSnapshotCurrent(snapshotTimestamp: string | undefined, latestEventAt: number): boolean {
  if (!snapshotTimestamp) return false
  const snapshotAt = Date.parse(snapshotTimestamp)
  return Number.isFinite(snapshotAt) && snapshotAt >= latestEventAt
}

function owned(state: SessionProgressState, event: { owner: string; generation: number }): boolean {
  return state.owner === event.owner && state.generation === event.generation
}

export function transitionSessionProgress(
  state: SessionProgressState,
  event: SessionProgressEvent,
): SessionProgressState {
  if (event.type === 'start') {
    return {
      owner: event.owner,
      generation: state.generation + 1,
      creation: 'creating',
      stream: 'connecting',
      runtime: 'unknown',
      lastEventAt: null,
    }
  }
  if (!owned(state, event)) return state

  switch (event.type) {
    case 'creationSucceeded':
      if (state.creation !== 'creating') return state
      return { ...state, creation: 'completed', error: undefined }
    case 'creationFailed':
      if (state.creation !== 'creating') return state
      return { ...state, creation: 'failed', runtime: 'error', error: event.error }
    case 'streamConnecting':
      return state.stream === 'disconnected' ? { ...state, stream: 'connecting' } : state
    case 'streamConnected':
      return state.stream === 'connecting' ? { ...state, stream: 'connected' } : state
    case 'streamDisconnected':
      return state.stream === 'disconnected' ? state : { ...state, stream: 'disconnected' }
    case 'runtimeStatus': {
      const timestamp = Date.parse(event.timestamp)
      if (!Number.isFinite(timestamp)) return state
      if (state.lastEventAt !== null && timestamp <= state.lastEventAt) return state
      if (state.runtime === 'error' && event.status !== 'error') return state
      return { ...state, runtime: event.status, lastEventAt: timestamp }
    }
  }
}
