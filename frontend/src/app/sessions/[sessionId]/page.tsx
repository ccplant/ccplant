'use client'

import { use, useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import AgentAPIChat from '../../components/AgentAPIChat'
import SessionChatHeading from '../../components/SessionChatHeading'
import SessionShareChat from '../../components/SessionShareChat'
import { AgentAPIProxyError, createAgentAPIProxyClientFromStorage } from '../../../lib/agentapi-proxy-client'
import type { SessionAccess } from '../../../types/share'

interface SessionPageProps {
  params: Promise<{
    sessionId: string
  }>
}

export default function SessionPage({ params }: SessionPageProps) {
  // Use React 18's use() hook to unwrap the Promise
  const resolvedParams = use(params)

  return <OpenedSession key={resolvedParams.sessionId} sessionId={resolvedParams.sessionId} />
}

function OpenedSession({ sessionId }: { sessionId: string }) {
  const [agentAPI] = useState(() => createAgentAPIProxyClientFromStorage())
  const [mode, setMode] = useState<SessionAccess>()
  const [error, setError] = useState('')
  useEffect(() => {
    let disposed = false
    agentAPI.getSessionAccess(sessionId).then(({ mode }) => {
      if (!disposed) setMode(mode || 'direct')
    }).catch(err => {
      if (disposed) return
      // Preserve the normal chat's missing-session and template handling.
      if (err instanceof AgentAPIProxyError && err.status === 404) setMode('direct')
      else setError(err instanceof Error ? err.message : 'セッションを開けませんでした。')
    })
    return () => { disposed = true }
  }, [agentAPI, sessionId])

  return (
    <ChatShell>
      {!mode && (
        <div className="flex h-full flex-col bg-white dark:bg-gray-900">
          <div className="flex shrink-0 items-center space-x-1 border-b border-gray-200 px-3 py-1.5 sm:space-x-2 sm:px-4 sm:py-2 dark:border-gray-700">
            <SessionChatHeading sessionId={sessionId} />
          </div>
          <div className="flex flex-1 items-center justify-center p-4 text-sm text-gray-600 dark:text-gray-400">
            {error ? <p role="alert">{error}</p> : <p role="status">セッションを読み込み中…</p>}
          </div>
        </div>
      )}
      {mode === 'direct' && <AgentAPIChat sessionId={sessionId} />}
      {(mode === 'read_only' || mode === 'read_write') && (
        <SessionShareChat sessionId={sessionId} agentAPI={agentAPI} initialMode={mode} />
      )}
    </ChatShell>
  )
}

function ChatShell({ children }: { children: ReactNode }) {
  return (
    <div className="h-dvh bg-gray-50" style={{ position: 'relative', overflow: 'hidden' }}>
      <div className="w-full h-full flex flex-col px-0 sm:px-6 max-w-[1800px] mx-auto" style={{ minHeight: 0 }}>
        {children}
      </div>
    </div>
  )
}
