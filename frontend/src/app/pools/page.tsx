'use client'

import { Suspense, useEffect } from 'react'
import { useRouter, useSearchParams } from 'next/navigation'
import { useTeamScope } from '@/contexts/TeamScopeContext'
import { createAgentAPIProxyClientFromStorage } from '@/lib/agentapi-proxy-client'
import { settingsHref } from '../settings/navConfig'

function PoolsPageContent() {
  const requestedTeam = useSearchParams().get('team')
  const router = useRouter()
  const { selectedTeam, selectTeam, isLoading } = useTeamScope()
  const team = requestedTeam || selectedTeam
  const invalidTeam = team === '.' || team === '..'

  useEffect(() => {
    if (isLoading || invalidTeam) return
    if (!team) {
      router.replace(settingsHref('personal', 'pools'))
      return
    }

    let cancelled = false
    async function openTeamPools(teamId: string) {
      // 初回アクセス時の availableTeams は未取得でも空配列になる。
      if (requestedTeam) {
        try {
          const info = await createAgentAPIProxyClientFromStorage().getUserInfo()
          if (!cancelled && info.teams?.includes(teamId)) selectTeam(teamId)
        } catch {
          // 選択は変更せず、アクセス可否とエラー表示は設定画面に委ねる。
        }
      }
      if (!cancelled) router.replace(settingsHref('team', 'pools', teamId))
    }
    void openTeamPools(team)
    return () => { cancelled = true }
  }, [isLoading, invalidTeam, team, requestedTeam, router, selectTeam])

  if (invalidTeam) return <p role="alert">チームの指定が無効です。</p>
  return <p role="status" className="p-6">プール設定を開いています…</p>
}

export default function PoolsPage() {
  return (
    <Suspense fallback={null}>
      <PoolsPageContent />
    </Suspense>
  )
}
