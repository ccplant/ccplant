'use client'

import { useState, useEffect, useCallback, useRef } from 'react'
import { SessionProfile } from '../../types/session_profile'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'
import SessionProfileCard from './SessionProfileCard'
import { useTeamScope } from '../../contexts/TeamScopeContext'
import type { ProxyUserInfo } from '../../types/user'

type TeamProfileCredentialSource = 'session_user' | 'team' | 'none'

interface SessionProfileListViewProps {
  onProfileEdit: (profile: SessionProfile) => void
  onProfilesUpdate?: () => void
}

export default function SessionProfileListView({
  onProfileEdit,
  onProfilesUpdate,
}: SessionProfileListViewProps) {
  const { getScopeParams, isTeamScope } = useTeamScope()
  const [profiles, setProfiles] = useState<SessionProfile[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [deletingIds, setDeletingIds] = useState<Set<string>>(new Set())
  const [savingTeamProfileIds, setSavingTeamProfileIds] = useState<Set<string>>(new Set())
  const [transferProfile, setTransferProfile] = useState<SessionProfile | null>(null)
  const [transferTeamId, setTransferTeamId] = useState('')
  const [transferSecretDetachConfirmed, setTransferSecretDetachConfirmed] = useState(false)
  const [serverRequiresSecretDetachConfirmation, setServerRequiresSecretDetachConfirmation] = useState(false)
  const [transferringId, setTransferringId] = useState<string | null>(null)
  const [currentUser, setCurrentUser] = useState<ProxyUserInfo | null>(null)
  const [teamProfileCredentialSources, setTeamProfileCredentialSources] = useState<Record<string, TeamProfileCredentialSource>>({})
  const fetchIdRef = useRef(0)

  const fetchProfiles = useCallback(async () => {
    const fetchId = ++fetchIdRef.current
    try {
      setLoading(true)
      setError(null)

      const scopeParams = getScopeParams()

      const client = createAgentAPIProxyClientFromStorage()
      const [response, user] = await Promise.all([
        client.getSessionProfiles({
          ...scopeParams,
          include_available_team_profiles: !isTeamScope,
        }),
        client.getUserInfo(),
      ])

      if (fetchId !== fetchIdRef.current) return
      setProfiles(response.session_profiles || [])
      setCurrentUser(user)
      if (!isTeamScope) {
        const settings = await client.getSettings(user.principal_id)
        if (fetchId !== fetchIdRef.current) return
        setTeamProfileCredentialSources(settings.team_profile_credential_sources || {})
      }
    } catch (err) {
      if (fetchId !== fetchIdRef.current) return
      console.error('Failed to fetch session profiles:', err)
      setError(err instanceof Error ? err.message : 'セッションプロファイルの取得に失敗しました')
    } finally {
      if (fetchId === fetchIdRef.current) {
        setLoading(false)
      }
    }
  }, [getScopeParams, isTeamScope])

  // Refetch profiles when team scope changes
  useEffect(() => {
    fetchProfiles()
  }, [fetchProfiles])

  const handleDelete = async (profileId: string) => {
    setDeletingIds((prev) => new Set(prev).add(profileId))
    try {
      const client = createAgentAPIProxyClientFromStorage()
      await client.deleteSessionProfile(profileId)
      setProfiles((prev) => prev.filter((p) => p.id !== profileId))
      onProfilesUpdate?.()
    } catch (err) {
      console.error('Failed to delete session profile:', err)
      alert(err instanceof Error ? err.message : 'セッションプロファイルの削除に失敗しました')
    } finally {
      setDeletingIds((prev) => {
        const next = new Set(prev)
        next.delete(profileId)
        return next
      })
    }
  }

  const openTransfer = (profile: SessionProfile) => {
    setTransferProfile(profile)
    setTransferTeamId('')
    setTransferSecretDetachConfirmed(false)
    setServerRequiresSecretDetachConfirmation(false)
  }

  const handleTransfer = async () => {
    if (!transferProfile) return
    const targetScope: 'user' | 'team' = transferProfile.scope === 'team' ? 'user' : 'team'
    if (targetScope === 'team' && !transferTeamId) return
    const profileHasSecretReferences = targetScope === 'team' && Boolean(transferProfile.config?.secret_ids?.length)
    if ((profileHasSecretReferences || serverRequiresSecretDetachConfirmation) && !transferSecretDetachConfirmed) return
    const request = {
      resource_type: 'session_profile' as const,
      resource_id: transferProfile.id,
      target_scope: targetScope,
      ...(targetScope === 'team' ? { target_team_id: transferTeamId } : {}),
    }
    setTransferringId(transferProfile.id)
    try {
      const client = createAgentAPIProxyClientFromStorage()
      const dryRun = await client.transferResource({ ...request, dry_run: true })
      const requiresSecretDetachConfirmation = dryRun.warnings?.some((warning) => warning.includes('settings secret references')) ?? false
      if (requiresSecretDetachConfirmation && !transferSecretDetachConfirmed) {
        setServerRequiresSecretDetachConfirmation(true)
        return
      }
      await client.transferResource(request)
      setTransferProfile(null)
      await fetchProfiles()
      onProfilesUpdate?.()
    } catch (err) {
      console.error('Failed to copy session profile:', err)
      alert(err instanceof Error ? err.message : 'セッションプロファイルのコピーに失敗しました')
    } finally {
      setTransferringId(null)
    }
  }

  const handleTeamProfileToggle = async (profile: SessionProfile) => {
    setSavingTeamProfileIds((prev) => new Set(prev).add(profile.id))
    try {
      const client = createAgentAPIProxyClientFromStorage()
      const user = await client.getUserInfo()
      const settings = await client.getSettings(user.principal_id)
      const current = new Set(settings.enabled_team_session_profile_ids || [])
      const sources = { ...(settings.team_profile_credential_sources || {}) }
      if (profile.personal_enabled) {
        current.delete(profile.id)
        delete sources[profile.id]
      } else {
        current.add(profile.id)
        sources[profile.id] = 'session_user'
      }
      await client.saveSettings(user.principal_id, {
        enabled_team_session_profile_ids: Array.from(current),
        team_profile_credential_sources: sources,
      })
      setTeamProfileCredentialSources(sources)
      setProfiles((prev) => prev.map((item) => item.id === profile.id
        ? { ...item, personal_enabled: !profile.personal_enabled }
        : item))
      onProfilesUpdate?.()
    } catch (err) {
      console.error('Failed to update personal team profile selection:', err)
      alert(err instanceof Error ? err.message : 'チームプロファイルの個人利用設定に失敗しました')
    } finally {
      setSavingTeamProfileIds((prev) => {
        const next = new Set(prev)
        next.delete(profile.id)
        return next
      })
    }
  }

  const handleTeamProfileCredentialSource = async (profile: SessionProfile, source: TeamProfileCredentialSource) => {
    setSavingTeamProfileIds((prev) => new Set(prev).add(profile.id))
    try {
      const client = createAgentAPIProxyClientFromStorage()
      const user = await client.getUserInfo()
      const settings = await client.getSettings(user.principal_id)
      const sources = { ...(settings.team_profile_credential_sources || {}), [profile.id]: source }
      await client.saveSettings(user.principal_id, {
        enabled_team_session_profile_ids: settings.enabled_team_session_profile_ids || [],
        team_profile_credential_sources: sources,
      })
      setTeamProfileCredentialSources(sources)
      onProfilesUpdate?.()
    } catch (err) {
      console.error('Failed to update team profile credential source:', err)
      alert(err instanceof Error ? err.message : '認証情報の選択に失敗しました')
    } finally {
      setSavingTeamProfileIds((prev) => {
        const next = new Set(prev)
        next.delete(profile.id)
        return next
      })
    }
  }

  if (loading) {
    return (
      <div className="flex items-center justify-center py-16">
        <div className="flex items-center gap-3 text-gray-500 dark:text-gray-400">
          <svg className="w-5 h-5 animate-spin" fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15" />
          </svg>
          <span className="text-sm">セッションプロファイルを読み込み中...</span>
        </div>
      </div>
    )
  }

  if (error) {
    return (
      <div className="flex items-center justify-center py-16">
        <div className="text-center">
          <div className="w-12 h-12 mx-auto mb-4 rounded-full bg-red-100 dark:bg-red-900/30 flex items-center justify-center">
            <svg className="w-6 h-6 text-red-600 dark:text-red-400" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 8v4m0 4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z" />
            </svg>
          </div>
          <p className="text-sm text-red-600 dark:text-red-400 mb-3">{error}</p>
          <button
            onClick={fetchProfiles}
            className="text-sm text-blue-600 dark:text-blue-400 hover:underline"
          >
            再試行
          </button>
        </div>
      </div>
    )
  }

  if (profiles.length === 0) {
    return (
      <div className="flex items-center justify-center py-16">
        <div className="text-center">
          <div className="w-12 h-12 mx-auto mb-4 rounded-full bg-gray-100 dark:bg-gray-700 flex items-center justify-center">
            <svg className="w-6 h-6 text-gray-400 dark:text-gray-500" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M9 5H7a2 2 0 00-2 2v12a2 2 0 002 2h10a2 2 0 002-2V7a2 2 0 00-2-2h-2M9 5a2 2 0 002 2h2a2 2 0 002-2M9 5a2 2 0 012-2h2a2 2 0 012 2" />
            </svg>
          </div>
          <p className="text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
            セッションプロファイルがまだありません
          </p>
          <p className="text-xs text-gray-500 dark:text-gray-400">
            右上の「新しいプロファイル」ボタンから作成してください
          </p>
        </div>
      </div>
    )
  }

  const personalProfiles = isTeamScope ? profiles : profiles.filter((profile) => profile.scope !== 'team')
  const teamProfiles = isTeamScope ? [] : profiles.filter((profile) => profile.scope === 'team')
  const transferDetachesSecretReferences = Boolean(
    transferProfile
    && transferProfile.scope !== 'team'
    && (transferProfile.config?.secret_ids?.length || serverRequiresSecretDetachConfirmation),
  )

  return (
    <div className="space-y-8">
      {personalProfiles.length > 0 && (
        <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
          {personalProfiles.map((profile) => (
            <SessionProfileCard
              key={profile.id}
              profile={profile}
              onEdit={onProfileEdit}
              onDelete={handleDelete}
              onTransfer={openTransfer}
              isDeleting={deletingIds.has(profile.id)}
              isTransferring={transferringId === profile.id}
            />
          ))}
        </div>
      )}
      {teamProfiles.length > 0 && (
        <section>
          <div className="mb-3">
            <h2 className="text-base font-semibold text-gray-900 dark:text-white">個人スコープで使うチームプロファイル</h2>
            <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">有効にすると、個人セッションの選択肢と自動選択の候補に追加されます。</p>
          </div>
          <div className="divide-y divide-gray-200 overflow-hidden rounded-lg border border-gray-200 bg-white dark:divide-gray-700 dark:border-gray-700 dark:bg-gray-800">
            {teamProfiles.map((profile) => {
              const credentialSource = teamProfileCredentialSources[profile.id] || 'team'
              return (
              <div key={profile.id} className="flex flex-col gap-3 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0">
                  <span className="block truncate text-sm font-medium text-gray-900 dark:text-white">{profile.name}</span>
                  <span className="block truncate text-xs text-gray-500 dark:text-gray-400">{profile.team_id}{profile.description ? ` · ${profile.description}` : ''}</span>
                </div>
                <div className="flex flex-wrap items-center gap-3 sm:justify-end">
                  {profile.personal_enabled && (
                    <label className="flex items-center gap-2 text-xs text-gray-600 dark:text-gray-300">
                      <span>エージェント認証</span>
                      <select
                        aria-label={`${profile.name} のエージェント認証`}
                        value={credentialSource}
                        disabled={savingTeamProfileIds.has(profile.id)}
                        onChange={(event) => handleTeamProfileCredentialSource(profile, event.target.value as TeamProfileCredentialSource)}
                        className="rounded-md border border-gray-300 bg-white px-2 py-1.5 text-xs text-gray-900 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/30 disabled:opacity-50 dark:border-gray-600 dark:bg-gray-900 dark:text-white"
                      >
                        <option value="session_user">自分の認証（推奨）</option>
                        <option value="team">チーム共有認証</option>
                        <option value="none">認証を配布しない</option>
                      </select>
                    </label>
                  )}
                  <label className="flex cursor-pointer items-center gap-2 text-xs text-gray-600 dark:text-gray-300">
                    <span>{profile.personal_enabled ? '個人利用中' : '個人利用'}</span>
                    <input
                      type="checkbox"
                      aria-label={`${profile.name} を個人スコープで使う`}
                      checked={Boolean(profile.personal_enabled)}
                      disabled={savingTeamProfileIds.has(profile.id)}
                      onChange={() => handleTeamProfileToggle(profile)}
                      className="h-4 w-4 rounded border-gray-300 text-blue-600 focus:ring-blue-500 disabled:opacity-50"
                    />
                  </label>
                </div>
              </div>
            )})}
          </div>
        </section>
      )}
      {transferProfile && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4" role="dialog" aria-modal="true" aria-labelledby="transfer-profile-title">
          <div className="w-full max-w-md rounded-xl bg-white p-6 shadow-xl dark:bg-gray-800">
            <h2 id="transfer-profile-title" className="text-lg font-semibold text-gray-900 dark:text-white">セッションプロファイルをコピー</h2>
            <p className="mt-2 text-sm text-gray-600 dark:text-gray-300">
              「{transferProfile.name}」を{transferProfile.scope === 'team' ? '個人' : 'チーム'}スコープへ新しいプロファイルとしてコピーします。コピー元はそのまま残ります。
            </p>
            {transferProfile.scope === 'team' ? (
              <p className="mt-4 rounded-lg bg-amber-50 p-3 text-sm text-amber-800 dark:bg-amber-950/30 dark:text-amber-200">
                チームから個人へのコピーは管理者のみ実行できます。
              </p>
            ) : (
              <>
                <label className="mt-4 block text-sm font-medium text-gray-700 dark:text-gray-200">
                  コピー先チーム
                  <select value={transferTeamId} onChange={(event) => setTransferTeamId(event.target.value)} className="mt-2 w-full rounded-lg border border-gray-300 bg-white px-3 py-2 dark:border-gray-600 dark:bg-gray-900">
                    <option value="">チームを選択してください</option>
                    {(currentUser?.team_principals?.length
                      ? currentUser.team_principals.map((team) => ({ id: team.team_id, name: team.name || team.team_id }))
                      : (currentUser?.teams || []).map((team) => ({ id: team, name: team })))
                      .map((team) => <option key={team.id} value={team.id}>{team.name} ({team.id})</option>)}
                  </select>
                </label>
                {transferDetachesSecretReferences && (
                  <div className="mt-4 rounded-lg border border-amber-200 bg-amber-50 p-3 text-amber-900 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-100">
                    <p className="text-sm font-medium">個人 Secret の参照が解除されます</p>
                    <p className="mt-1 text-xs leading-5 text-amber-800 dark:text-amber-200">
                      Secret 本体は個人設定に残りますが、このプロファイルからは参照できなくなります。
                    </p>
                    <label className="mt-3 flex cursor-pointer items-start gap-2 text-sm">
                      <input
                        type="checkbox"
                        checked={transferSecretDetachConfirmed}
                        onChange={(event) => setTransferSecretDetachConfirmed(event.target.checked)}
                        className="mt-0.5 h-4 w-4 rounded border-amber-400 text-blue-600 focus:ring-blue-500"
                      />
                      <span>Secret の参照が解除されることを確認しました</span>
                    </label>
                  </div>
                )}
              </>
            )}
            <div className="mt-6 flex justify-end gap-2">
              <button type="button" onClick={() => setTransferProfile(null)} disabled={Boolean(transferringId)} className="rounded-lg px-4 py-2 text-sm text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-gray-700">キャンセル</button>
              <button type="button" onClick={handleTransfer} disabled={Boolean(transferringId) || (transferProfile.scope !== 'team' && !transferTeamId) || (transferProfile.scope === 'team' && !currentUser?.is_admin) || (transferDetachesSecretReferences && !transferSecretDetachConfirmed)} className="rounded-lg bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:opacity-50">
                {transferringId ? 'コピー中…' : 'コピーする'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
